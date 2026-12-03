// Package store manages per-source root filesystems ("stores"): installing,
// upgrading and removing packages, maintainer scripts and generations.
package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/db"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/runtime"
	"github.com/IgorCielniak/lpm/internal/solver"
	"github.com/IgorCielniak/lpm/internal/trace"
	"github.com/IgorCielniak/lpm/internal/version"
)

// Installed is the record of one package in a store.
type Installed struct {
	Pkg       *pkg.Package      `json:"pkg"`
	Explicit  bool              `json:"explicit"`
	Base      bool              `json:"base,omitempty"`
	Time      time.Time         `json:"time"`
	Files     []string          `json:"files"`
	Dirs      []string          `json:"dirs"`
	Conffiles map[string]string `json:"conffiles,omitempty"`
	Scripts   []backend.Script  `json:"scripts,omitempty"`
	// TakenFrom records files this package took over from another one
	// (path → previous owner); when this package lets such a file go, the
	// previous owner gets its own version back.
	TakenFrom map[string]string `json:"taken_from,omitempty"`
}

// Journal records an in-progress transaction for crash recovery.
type Journal struct {
	Started time.Time `json:"started"`
	Install []string  `json:"install"`
	Remove  []string  `json:"remove"`
}

// State is persisted in <store>/state.json.
type State struct {
	Source       string                `json:"source"`
	Backend      string                `json:"backend"`
	Flavor       string                `json:"flavor"`
	Generation   int                   `json:"generation"`
	Bootstrapped bool                  `json:"bootstrapped"`
	Packages     map[string]*Installed `json:"packages"`
	Pending      *Journal              `json:"pending,omitempty"`
}

// Store is an open store.
type Store struct {
	Src           *config.Source
	B             backend.Backend
	Env           *backend.Env
	Dir           string
	Root          string
	State         *State
	Scheme        version.Scheme
	Termux        bool
	detailsLoaded bool // Files, Dirs and Scripts of every package are in memory
	detailsDirty  bool
	// Holds pins packages (name -> version) through upgrades.
	Holds map[string]string
	// AllowDowngrade lets a plan replace a package with an older version.
	AllowDowngrade bool
	warnedScripts  bool
	released       map[string]string // this transaction: path → owner before a takeover
}

// Open loads (or initialises) the store for src.
func Open(env *backend.Env, src *config.Source) (*Store, error) {
	b, err := backend.Get(src.Backend)
	if err != nil {
		return nil, err
	}
	dir := env.Paths.StoreDir(src.Name)
	s := &Store{Src: src, B: b, Env: env, Dir: dir, Root: filepath.Join(dir, "root"),
		Scheme: version.ForBackend(src.Backend), Termux: env.Paths.Termux}
	st := &State{Source: src.Name, Backend: src.Backend, Flavor: src.Flavor, Packages: map[string]*Installed{}}
	if err := db.Load(filepath.Join(dir, "state.json"), st); err != nil {
		return nil, err
	}
	if st.Packages == nil {
		st.Packages = map[string]*Installed{}
	}
	s.State = st
	// a state written by older lpm versions carries the file lists inline:
	// keep them and move them to details.gob on the next save
	for _, i := range st.Packages {
		if i.Files != nil || i.Dirs != nil || i.Scripts != nil {
			s.detailsLoaded, s.detailsDirty = true, true
			break
		}
	}
	return s, nil
}

// OpenFull opens a store with file lists and scripts loaded.
func OpenFull(env *backend.Env, src *config.Source) (*Store, error) {
	s, err := Open(env, src)
	if err != nil {
		return nil, err
	}
	return s, s.LoadDetails()
}

// Exists reports whether a store has any installed packages.
func Exists(p config.Paths, src string) bool {
	_, err := os.Stat(filepath.Join(p.StoreDir(src), "state.json"))
	return err == nil
}

// Save persists the light state.json, the installed.tsv summary and (when
// loaded) the file lists and scripts in details.gob.
func (s *Store) Save() error {
	if s.detailsLoaded {
		if err := s.saveDetails(); err != nil {
			return err
		}
	}
	if err := db.SaveCompact(filepath.Join(s.Dir, "state.json"), s.lightState()); err != nil {
		return err
	}
	return s.saveInstalledTSV()
}

func (s *Store) snapshot() error {
	return db.SaveCompact(filepath.Join(s.Dir, "generations", strconv.Itoa(s.State.Generation)+".json"), s.lightState())
}

// InstalledMap returns name -> package for the solver.
func (s *Store) InstalledMap() map[string]*pkg.Package {
	m := map[string]*pkg.Package{}
	for n, i := range s.State.Packages {
		m[n] = i.Pkg
	}
	return m
}

// Names returns installed package names, sorted.
func (s *Store) Names() []string {
	var n []string
	for k := range s.State.Packages {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// ---------------------------------------------------------------- planning

// Plan is a computed transaction.
type Plan struct {
	Install  []*pkg.Package // new or changed packages, in install order
	Keep     []*pkg.Package // already satisfied
	Remove   []string
	Explicit map[string]bool
	Base     map[string]bool
	Reason   map[string]string
}

// Empty reports whether the plan does nothing.
func (p *Plan) Empty() bool { return len(p.Install) == 0 && len(p.Remove) == 0 }

// PlanInstall resolves reqs (plus the base set on first use) against ix.
func (s *Store) PlanInstall(ix *pkg.Index, reqs []version.Constraint, upgrade bool) (*Plan, error) {
	plan := &Plan{Explicit: map[string]bool{}, Base: map[string]bool{}}
	all := append([]version.Constraint{}, reqs...)
	for _, r := range reqs {
		plan.Explicit[r.Name] = true
	}
	if !s.State.Bootstrapped {
		for _, n := range s.B.BaseSet(s.Src) {
			if ix.Newest(n) != nil && !plan.Base[n] {
				all = append(all, version.Constraint{Name: n})
				plan.Base[n] = true
			}
		}
		if s.Src.Backend == "deb" && s.Src.Flavor != "termux" {
			for _, p := range ix.Essentials() {
				if !plan.Base[p.Name] {
					all = append(all, version.Constraint{Name: p.Name})
					plan.Base[p.Name] = true
				}
			}
		}
	}
	// Resolve the whole store, not just the request: installed packages keep
	// their versions where possible (PreferInstalled) but the solver sees
	// their dependencies and conflicts, so a new package cannot silently
	// break an installed one. In upgrade mode newer versions win.
	for n, i := range s.State.Packages {
		if v, held := s.Holds[n]; held && v == i.Pkg.Version {
			all = append(all, version.Constraint{Name: n, Op: version.EQ, Version: v})
		} else if (i.Explicit || i.Base) && !plan.Explicit[n] {
			all = append(all, version.Constraint{Name: n})
		}
	}
	defer trace.Span("resolve")()
	res, err := solver.Resolve(ix, s.Scheme, all, solver.Options{
		Installed: s.InstalledMap(), PreferInstalled: !upgrade,
	})
	if err != nil {
		return nil, err
	}
	plan.Reason = res.Reason
	var downgrades []string
	for _, p := range res.Packages {
		cur := s.State.Packages[p.Name]
		if cur != nil && cur.Pkg.Version == p.Version {
			plan.Keep = append(plan.Keep, p)
			continue
		}
		// a repository that suddenly offers older versions is stale or
		// tampered with (Arch and Void databases are unsigned): refuse
		if cur != nil && !cur.IsBuilt() && s.Scheme.Compare(p.Version, cur.Pkg.Version) < 0 && !s.AllowDowngrade {
			downgrades = append(downgrades, fmt.Sprintf("%s %s → %s", p.Name, cur.Pkg.Version, p.Version))
		}
		plan.Install = append(plan.Install, p)
	}
	if len(downgrades) > 0 {
		sort.Strings(downgrades)
		return nil, fmt.Errorf("refusing to downgrade %s (the repository may be stale or a mirror out of date; pass --allow-downgrade to accept)",
			strings.Join(downgrades, ", "))
	}
	// Requested names that resolved to a provider (virtual names): mark the
	// provider explicit instead.
	for _, r := range reqs {
		if res.Reason[r.Name] == "" && containsPkg(res.Packages, r.Name) {
			continue
		}
		for _, p := range res.Packages {
			for _, pr := range p.Provides {
				if pr.Name == r.Name && res.Reason[p.Name] == "" {
					plan.Explicit[p.Name] = true
				}
			}
		}
	}
	return plan, nil
}

func containsPkg(l []*pkg.Package, name string) bool {
	for _, p := range l {
		if p.Name == name {
			return true
		}
	}
	return false
}

// PlanRemove computes a removal; cascade also removes dependents.
func (s *Store) PlanRemove(names []string, cascade, autoremove bool) (*Plan, error) {
	plan := &Plan{}
	rm := map[string]bool{}
	for _, n := range names {
		if s.State.Packages[n] == nil {
			return nil, fmt.Errorf("%s is not installed in %s", n, s.Src.Name)
		}
		rm[n] = true
	}
	inst := s.InstalledMap()
	for {
		broken := solver.ReverseDeps(s.Scheme, inst, rm)
		if len(broken) == 0 {
			break
		}
		if !cascade {
			var msgs []string
			for n, by := range broken {
				sort.Strings(by)
				msgs = append(msgs, fmt.Sprintf("%s is required by %s", n, strings.Join(dedupe(by), ", ")))
			}
			sort.Strings(msgs)
			return nil, fmt.Errorf("%s (use --cascade)", strings.Join(msgs, "; "))
		}
		grew := false
		for _, by := range broken {
			for _, n := range by {
				if !rm[n] {
					rm[n] = true
					grew = true
				}
			}
		}
		if !grew {
			break
		}
	}
	if autoremove {
		var roots []string
		for n, i := range s.State.Packages {
			if (i.Explicit || i.Base) && !rm[n] {
				roots = append(roots, n)
			}
		}
		keep := solver.Reachable(s.Scheme, inst, roots)
		for n := range s.State.Packages {
			if !keep[n] {
				rm[n] = true
			}
		}
	}
	for n := range rm {
		plan.Remove = append(plan.Remove, n)
	}
	sort.Strings(plan.Remove)
	return plan, nil
}

func dedupe(l []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range l {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// ---------------------------------------------------------------- applying

// ApplyOpts tune a transaction.
type ApplyOpts struct {
	Repair       bool // re-extracting the same versions: no remove/upgrade scripts
	NoScripts    bool
	DownloadOnly bool
	Parallel     int
	Progress     bool
	Op           string // transaction kind reported to listeners ("" = install/upgrade)
}

// Download fetches all packages in the plan.
func (s *Store) Download(ctx context.Context, pkgs []*pkg.Package, o ApplyOpts) (map[string]string, error) {
	files := map[string]string{}
	var jobs []fetch.Job
	var total int64
	for _, p := range pkgs {
		dest := backend.CacheFile(s.Env.Paths, s.Src.Name, p)
		files[p.Name] = dest
		jobs = append(jobs, fetch.Job{URLs: backend.PackageURLs(s.Src, p), Dest: dest,
			Opts: fetch.Opts{Checksum: p.Checksum, Size: p.Size, Label: p.Name}})
		total += p.Size
	}
	if len(jobs) == 0 {
		return files, nil
	}
	if o.Progress {
		pr := fetch.NewProgress(fmt.Sprintf("Downloading %d packages", len(jobs)), total, os.Stderr)
		s.Env.Fetch.Progress = pr
		defer func() { pr.Finish(); s.Env.Fetch.Progress = nil }()
	}
	endDL := trace.Span("download")
	if err := s.Env.Fetch.FetchAll(ctx, jobs, o.Parallel); err != nil {
		return files, err
	}
	endDL()
	defer trace.Span("verify")()
	return files, s.verifyPackages(ctx, pkgs, files, o.Parallel)
}

// verifyPackages checks package signatures (strict sources only). A package
// that fails is deleted from the cache so it is downloaded again next time.
func (s *Store) verifyPackages(ctx context.Context, pkgs []*pkg.Package, files map[string]string, parallel int) error {
	v, ok := s.B.(backend.PackageVerifier)
	if !ok || s.Src.Verify != "strict" || len(pkgs) == 0 {
		return nil
	}
	if parallel < 1 {
		parallel = 1
	}
	sem := make(chan struct{}, parallel)
	errs := make([]error, len(pkgs))
	var wg sync.WaitGroup
	for i, p := range pkgs {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, p *pkg.Package) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := v.VerifyPackage(ctx, s.Env, s.Src, p, files[p.Name]); err != nil {
				os.Remove(files[p.Name])
				errs[i] = fmt.Errorf("%s: %w", p.NV(), err)
			}
		}(i, p)
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Apply executes a plan.
func (s *Store) Apply(ctx context.Context, plan *Plan, o ApplyOpts) error {
	if plan.Empty() {
		return nil
	}
	files, err := s.Download(ctx, plan.Install, o)
	if err != nil {
		return err
	}
	if o.DownloadOnly {
		return nil
	}
	return s.applyFiles(plan, files, o)
}

func (s *Store) applyFiles(plan *Plan, files map[string]string, o ApplyOpts) error {
	op := o.Op
	if op == "" {
		op = "install"
		if o.Repair {
			op = "repair"
		}
	}
	return s.transaction(op, plan, func() error { return s.applyFilesTx(plan, files, o) })
}

func (s *Store) applyFilesTx(plan *Plan, files map[string]string, o ApplyOpts) error {
	if err := s.LoadDetails(); err != nil {
		return err
	}
	j := &Journal{Started: time.Now(), Remove: plan.Remove}
	for _, p := range plan.Install {
		j.Install = append(j.Install, p.Name)
	}
	s.State.Pending = j
	s.released = nil
	if err := s.Save(); err != nil {
		return err
	}
	if !s.State.Bootstrapped {
		if err := s.prepareRoot(); err != nil {
			return err
		}
	}
	// Removals first (pre-remove scripts run while files still exist).
	for _, n := range plan.Remove {
		if err := s.removeOne(n, o); err != nil {
			return err
		}
	}
	// 1. unpack every package into its own staging tree, in parallel
	// (decompression dominates install time); the store is not touched yet
	endStage := trace.Span("extract (parallel staging)")
	staged, err := s.stageAll(plan.Install, files)
	if err != nil {
		return err
	}
	defer os.RemoveAll(filepath.Join(s.Dir, "staging"))
	endStage()
	// 2. old versions' pre-remove scripts for upgrades, in one sandbox run
	if !o.NoScripts && !o.Repair {
		var batch []scriptRun
		for _, p := range plan.Install {
			if old := s.State.Packages[p.Name]; old != nil {
				batch = append(batch, s.scriptsFor(old.Pkg.Name, old.Scripts, "pre-remove", upgradeArgs(s.Src.Backend, "pre-remove", old.Pkg.Version, p.Version))...)
			}
		}
		s.runBatch(batch)
	}
	// 3. move them into the root in dependency order
	owners := s.owners()
	var post []postItem
	endExtract := trace.Span("place into root")
	for i, p := range plan.Install {
		old := s.State.Packages[p.Name]
		saved := s.saveConffiles(old)
		st := staged[i]
		x := &archive.Extractor{Root: s.Root}
		for _, e := range st.ex.Entries {
			if err := x.Place(st.dir, e); err != nil {
				s.Save()
				return fmt.Errorf("installing %s: %s: %w", p.NV(), e.Path, err)
			}
		}
		ex := st.ex
		ex.Entries = x.Entries
		ex.Skipped = append(ex.Skipped, x.Skipped...)
		os.RemoveAll(st.dir)
		inst := &Installed{Pkg: p, Time: time.Now(), Scripts: ex.Scripts,
			Explicit: plan.Explicit[p.Name] || (old != nil && old.Explicit),
			Base:     plan.Base[p.Name] || (old != nil && old.Base)}
		newSet := map[string]bool{}
		seenDir := map[string]bool{}
		for _, e := range ex.Entries {
			if e.Kind == archive.KDir {
				if !seenDir[e.Path] {
					seenDir[e.Path] = true
					inst.Dirs = append(inst.Dirs, e.Path)
				}
			} else {
				inst.Files = append(inst.Files, e.Path)
				newSet[e.Path] = true
				if o := owners[e.Path]; o != "" && o != p.Name {
					s.Env.Logf("%s: taking over %s from %s", p.Name, e.Path, o)
					if oi := s.State.Packages[o]; oi != nil {
						oi.Files = without(oi.Files, e.Path)
					}
					if inst.TakenFrom == nil {
						inst.TakenFrom = map[string]string{}
					}
					inst.TakenFrom[e.Path] = o
				} else if old != nil && old.TakenFrom[e.Path] != "" {
					if inst.TakenFrom == nil {
						inst.TakenFrom = map[string]string{}
					}
					inst.TakenFrom[e.Path] = old.TakenFrom[e.Path] // still ours
				}
				owners[e.Path] = p.Name
			}
		}
		if old != nil {
			for _, f := range old.Files {
				if !newSet[f] && owners[f] == p.Name {
					s.removePath(f)
					delete(owners, f)
					s.release(f, old.TakenFrom[f])
				}
			}
			s.pruneDirs(old.Dirs, p.Name, inst.Dirs)
		}
		// hash the package's pristine conffiles before restoring user edits,
		// so later upgrades still recognise the user's version as modified
		inst.Conffiles = s.hashConffiles(ex.Conffiles)
		s.restoreConffiles(saved, ex.Conffiles)
		if old == nil {
			s.restoreSaved(ex.Conffiles)
		}
		s.State.Packages[p.Name] = inst
		phase := "post-install"
		if old != nil && !o.Repair {
			phase = "post-upgrade"
		}
		oldVer := ""
		if old != nil {
			oldVer = old.Pkg.Version
		}
		post = append(post, postItem{inst, phase, oldVer})
	}
	endExtract()
	s.giveBack()
	defer trace.Span("post-install (db, scripts, triggers)")()
	s.writeHostFiles()
	s.seedAccounts()
	s.ensureShell()
	s.sysusers()
	s.writeNativeDB(plan.Explicit)
	// all post-install scripts and triggers in ONE sandbox run (a bwrap
	// start per script used to dominate this phase)
	var batch []scriptRun
	batch = append(batch, s.triggerRuns(true)...) // ldconfig first: scripts may run new binaries
	if !o.NoScripts {
		for _, it := range post {
			nv := it.inst.Pkg.Version
			runs := s.scriptsFor(it.inst.Pkg.Name, it.inst.Scripts, it.phase, upgradeArgs(s.Src.Backend, it.phase, it.oldVer, nv))
			if len(runs) == 0 && it.phase == "post-upgrade" {
				// formats without a separate upgrade script are told via arguments
				runs = s.scriptsFor(it.inst.Pkg.Name, it.inst.Scripts, "post-install", upgradeArgs(s.Src.Backend, "post-install", it.oldVer, nv))
			}
			batch = append(batch, runs...)
		}
	}
	if s.Src.Backend == "pacman" {
		changes := make([]hookChange, 0, len(post))
		for _, it := range post {
			op := "Install"
			if it.oldVer != "" {
				op = "Upgrade"
			}
			changes = append(changes, hookChange{it.inst.Pkg.Name, op, it.inst.Files})
		}
		batch = append(batch, s.alpmHookRuns(changes)...)
	}
	batch = append(batch, s.triggerRuns(false)...)
	s.runBatch(batch)
	s.ensureLocalesBatch()
	s.State.Pending = nil
	s.State.Bootstrapped = true
	s.State.Generation++
	if err := s.Save(); err != nil {
		return err
	}
	return s.snapshot()
}

type postItem struct {
	inst   *Installed
	phase  string
	oldVer string
}

func without(l []string, x string) []string {
	out := l[:0]
	for _, y := range l {
		if y != x {
			out = append(out, y)
		}
	}
	return out
}

func (s *Store) owners() map[string]string {
	m := map[string]string{}
	for n, i := range s.State.Packages {
		for _, f := range i.Files {
			m[f] = n
		}
	}
	return m
}

// prepareRoot creates the directory skeleton (incl. usr-merge links).
func (s *Store) prepareRoot() error {
	if err := os.MkdirAll(s.Root, 0o755); err != nil {
		return err
	}
	links := map[string]string{}
	switch s.Src.Flavor {
	case "debian", "ubuntu":
		links = map[string]string{"bin": "usr/bin", "sbin": "usr/sbin", "lib": "usr/lib", "lib64": "usr/lib64"}
	case "fedora": // Fedora 42+ also merged sbin into bin
		links = map[string]string{"bin": "usr/bin", "sbin": "usr/bin", "lib": "usr/lib", "lib64": "usr/lib64", "usr/sbin": "bin"}
	case "arch", "archarm", "void", "void-musl":
		links = map[string]string{"bin": "usr/bin", "sbin": "usr/bin", "lib": "usr/lib", "lib64": "usr/lib",
			"usr/sbin": "bin", "usr/lib64": "lib"}
	}
	for l, t := range links {
		p := filepath.Join(s.Root, l)
		if _, err := os.Lstat(p); err == nil {
			continue
		}
		os.MkdirAll(filepath.Join(s.Root, filepath.Dir(l), t), 0o755)
		if err := os.Symlink(t, p); err != nil {
			return err
		}
	}
	for _, d := range []string{"etc", "tmp", "var/tmp", "root", "dev", "proc", "sys", "run", "home",
		"usr/local/bin", "usr/local/sbin", "usr/local/lib", "usr/local/share", "usr/local/include"} {
		os.MkdirAll(filepath.Join(s.Root, d), 0o755)
	}
	os.Chmod(filepath.Join(s.Root, "tmp"), 0o1777)
	if s.Src.Backend == "deb" {
		os.MkdirAll(filepath.Join(s.Root, "var/lib/dpkg/info"), 0o755)
		os.MkdirAll(filepath.Join(s.Root, "var/lib/dpkg/updates"), 0o755)
		touch(filepath.Join(s.Root, "var/lib/dpkg/status"))
		touch(filepath.Join(s.Root, "var/lib/dpkg/available"))
	}
	return nil
}

func touch(p string) {
	if _, err := os.Stat(p); err != nil {
		os.WriteFile(p, nil, 0o644)
	}
}

// writeHostFiles copies resolver config into the store (used when not bound).
func (s *Store) writeHostFiles() {
	for _, f := range []string{"etc/resolv.conf", "etc/hosts"} {
		dst := filepath.Join(s.Root, f)
		if fi, err := os.Lstat(dst); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			continue
		}
		src := "/" + f
		if s.Termux && f == "etc/resolv.conf" {
			src = filepath.Join(s.Env.Paths.TermuxPrefix, f)
		}
		if b, err := os.ReadFile(src); err == nil {
			os.Remove(dst)
			os.WriteFile(dst, b, 0o644)
		} else if f == "etc/resolv.conf" {
			os.Remove(dst)
			os.WriteFile(dst, []byte("nameserver 1.1.1.1\nnameserver 8.8.8.8\n"), 0o644)
		}
	}
}

// seedAccounts makes sure root exists in the store's passwd/group files
// (scripts chown files to root:root before the distro's own setup ran).
func (s *Store) seedAccounts() {
	seed := map[string][]string{
		"etc/passwd": {"usr/share/base-passwd/passwd.master", "root:x:0:0:root:/root:/bin/sh\nnobody:x:65534:65534:nobody:/nonexistent:/usr/sbin/nologin\n"},
		"etc/group":  {"usr/share/base-passwd/group.master", "root:x:0:\nnogroup:x:65534:\n"},
	}
	for f, src := range seed {
		dst := filepath.Join(s.Root, f)
		if b, err := os.ReadFile(dst); err == nil && strings.Contains(string(b), "root:") {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(s.Root, src[0])); err == nil {
			os.WriteFile(dst, b, 0o644)
			continue
		}
		os.WriteFile(dst, []byte(src[1]), 0o644)
	}
	if _, err := os.Stat(filepath.Join(s.Root, "etc/shadow")); err != nil {
		os.WriteFile(filepath.Join(s.Root, "etc/shadow"), []byte("root:*:19000:0:99999:7:::\n"), 0o640)
	}
}

// ---------------------------------------------------------------- conffiles

func hashFile(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil))
}

func (s *Store) hashConffiles(l []string) map[string]string {
	if len(l) == 0 {
		return nil
	}
	m := map[string]string{}
	for _, c := range l {
		if p, err := archive.Resolve(s.Root, c); err == nil {
			m[c] = hashFile(p)
		}
	}
	return m
}

// saveConffiles keeps user-modified config files of old in memory.
func (s *Store) saveConffiles(old *Installed) map[string][]byte {
	if old == nil {
		return nil
	}
	saved := map[string][]byte{}
	for c, h := range old.Conffiles {
		p, err := archive.Resolve(s.Root, c)
		if err != nil {
			continue
		}
		if cur := hashFile(p); cur != "" && cur != h {
			if b, err := os.ReadFile(p); err == nil {
				saved[c] = b
			}
		}
	}
	return saved
}

func (s *Store) restoreConffiles(saved map[string][]byte, newConf []string) {
	for c, b := range saved {
		p, err := archive.Resolve(s.Root, c)
		if err != nil {
			continue
		}
		if _, err := os.Stat(p); err == nil {
			os.Rename(p, p+".lpmnew")
			s.Env.Warnf("%s: kept your modified %s; new version saved as %s.lpmnew", s.Src.Name, "/"+c, "/"+c)
		}
		os.WriteFile(p, b, 0o644)
	}
}

// ---------------------------------------------------------------- removal

// Remove applies a removal plan.
func (s *Store) Remove(plan *Plan, o ApplyOpts) error {
	if plan.Empty() {
		return nil
	}
	op := o.Op
	if op == "" {
		op = "remove"
	}
	return s.transaction(op, plan, func() error { return s.removeTx(plan, o) })
}

func (s *Store) removeTx(plan *Plan, o ApplyOpts) error {
	if err := s.LoadDetails(); err != nil {
		return err
	}
	s.State.Pending = &Journal{Started: time.Now(), Remove: plan.Remove}
	s.released = nil
	if err := s.Save(); err != nil {
		return err
	}
	var changes []hookChange
	for _, n := range plan.Remove {
		if inst := s.State.Packages[n]; inst != nil && s.Src.Backend == "pacman" {
			changes = append(changes, hookChange{n, "Remove", inst.Files})
		}
		if err := s.removeOne(n, o); err != nil {
			return err
		}
	}
	s.giveBack()
	s.runBatch(s.alpmHookRuns(changes))
	s.writeNativeDB(nil)
	s.State.Pending = nil
	s.State.Generation++
	if err := s.Save(); err != nil {
		return err
	}
	return s.snapshot()
}

func (s *Store) removeOne(name string, o ApplyOpts) error {
	inst := s.State.Packages[name]
	if inst == nil {
		return nil
	}
	if !o.NoScripts {
		s.runScripts(inst.Scripts, "pre-remove", nil)
	}
	owners := s.owners()
	for _, f := range inst.Files {
		if owners[f] != name {
			continue
		}
		s.release(f, inst.TakenFrom[f])
		if h, ok := inst.Conffiles[f]; ok {
			if p, err := archive.Resolve(s.Root, f); err == nil {
				if cur := hashFile(p); cur != "" && cur != h {
					os.Rename(p, p+".lpmsave")
					continue
				}
			}
		}
		s.removePath(f)
	}
	s.pruneDirs(inst.Dirs, name, nil)
	if !o.NoScripts {
		s.runScripts(inst.Scripts, "post-remove", nil)
	}
	delete(s.State.Packages, name)
	return nil
}

// pruneDirs removes now-empty directories from dirs that no other package
// (and not keep) claims, deepest first.
func (s *Store) pruneDirs(dirs []string, self string, keep []string) {
	claimed := map[string]bool{}
	for _, d := range keep {
		claimed[d] = true
	}
	for n, i := range s.State.Packages {
		if n == self {
			continue
		}
		for _, d := range i.Dirs {
			claimed[d] = true
		}
	}
	ds := append([]string{}, dirs...)
	sort.Slice(ds, func(i, j int) bool { return len(ds[i]) > len(ds[j]) })
	for _, d := range ds {
		if claimed[d] {
			continue
		}
		if p, err := archive.Resolve(s.Root, d); err == nil {
			if fi, err := os.Lstat(p); err == nil && fi.IsDir() {
				os.Remove(p) // only succeeds when empty
			}
		}
	}
}

// restoreSaved brings back config files saved as .lpmsave when the package
// was removed (dpkg keeps conffiles across remove/reinstall).
func (s *Store) restoreSaved(conf []string) {
	for _, c := range conf {
		p, err := archive.Resolve(s.Root, c)
		if err != nil {
			continue
		}
		if _, err := os.Stat(p + ".lpmsave"); err != nil {
			continue
		}
		os.Rename(p, p+".lpmnew")
		os.Rename(p+".lpmsave", p)
		s.Env.Warnf("%s: restored your saved /%s; the packaged version is /%s.lpmnew", s.Src.Name, c, c)
	}
}

func (s *Store) removePath(rel string) {
	p, err := archive.Resolve(s.Root, rel)
	if err != nil {
		return
	}
	if fi, err := os.Lstat(p); err == nil && !fi.IsDir() {
		os.Remove(p)
	}
}

// ---------------------------------------------------------------- scripts

// runScripts runs the scripts of the given phase; returns whether any ran.
// upgradeArgs returns the arguments each format passes to maintainer
// scripts during an upgrade (nil when the stored arguments apply).
func upgradeArgs(backendName, phase, oldVer, newVer string) []string {
	if oldVer == "" {
		return nil
	}
	switch backendName {
	case "deb":
		switch phase {
		case "pre-remove":
			return []string{"upgrade", newVer}
		case "post-install":
			return []string{"configure", oldVer}
		}
	case "rpm":
		switch phase {
		case "pre-remove":
			return []string{"1"} // one instance remains after the old one goes
		case "post-install":
			return []string{"2"} // two instances during an upgrade
		}
	case "pacman", "apk":
		if phase == "pre-upgrade" || phase == "post-upgrade" {
			return []string{newVer, oldVer}
		}
	case "gentoo": // REPLACED_BY_VERSION, REPLACING_VERSIONS
		switch phase {
		case "pre-remove":
			return []string{newVer}
		case "post-install":
			return []string{oldVer}
		}
	}
	return nil
}

// runScripts runs the scripts of phase. args, when non-nil, replaces the
// arguments stored with each script (upgrades); xbps scripts get their
// "update" flag set instead.
func (s *Store) runScripts(scripts []backend.Script, phase string, args []string) bool {
	extra := []string(nil)
	ran := false
	for _, sc := range scripts {
		if sc.Phase != phase {
			continue
		}
		ran = true
		if s.Src.Flavor == "termux" && !s.Termux {
			continue // Termux scripts only work on Android
		}
		kind := runtime.ChooseForScripts()
		if kind == "" {
			if !s.warnedScripts {
				s.Env.Warnf("no bwrap/proot available: skipping maintainer scripts")
				s.warnedScripts = true
			}
			return ran
		}
		body := sc.Body
		if !strings.HasPrefix(body, "#!") {
			body = "#!/bin/sh\n" + body
		}
		if interp := strings.Fields(strings.SplitN(body[2:], "\n", 2)[0]); len(interp) > 0 {
			if p, err := archive.ResolveAll(s.Root, strings.TrimPrefix(interp[0], "/")); err != nil || !fileExists(p) {
				s.Env.Logf("%s: interpreter %s missing, skipping %s script", s.Src.Name, interp[0], phase)
				continue
			}
		}
		dir := filepath.Join(s.Root, "var/lib/lpm/scripts")
		os.MkdirAll(dir, 0o755)
		name := fmt.Sprintf("%s.%d", phase, time.Now().UnixNano())
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			continue
		}
		scArgs := sc.Args
		if args != nil {
			scArgs = args
		} else if s.Src.Backend == "xbps" && len(sc.Args) >= 4 && (phase == "post-upgrade" || phase == "pre-remove") {
			scArgs = append([]string{}, sc.Args...)
			scArgs[3] = "yes"
		}
		argv := append([]string{"/var/lib/lpm/scripts/" + name}, scArgs...)
		argv = append(argv, extra...)
		var out strings.Builder
		pw := newPipeWriter(&out)
		null := devNull()
		code, err := runtime.Run(kind, runtime.Spec{Root: s.Root, Argv: argv, AsRoot: true, Isolate: true,
			Termux: s.Termux, Stdout: pw.f, Stderr: pw.f, Stdin: null, Timeout: ScriptTimeout})
		pw.close()
		if null != nil {
			null.Close()
		}
		os.Remove(filepath.Join(dir, name))
		if err != nil || code != 0 {
			msg := strings.TrimSpace(out.String())
			if len(msg) > 600 {
				msg = "…" + msg[len(msg)-600:]
			}
			s.Env.Logf("%s: %s script exited %d: %v %s", s.Src.Name, phase, code, err, msg)
		}
	}
	return ran
}

// ScriptTimeout bounds each maintainer script and trigger.
var ScriptTimeout = 10 * time.Minute

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func devNull() *os.File {
	f, _ := os.Open(os.DevNull)
	return f
}

type pipeWriter struct {
	f    *os.File
	r    *os.File
	done chan struct{}
}

func newPipeWriter(sb *strings.Builder) *pipeWriter {
	r, w, err := os.Pipe()
	if err != nil {
		return &pipeWriter{f: devNull()}
	}
	pw := &pipeWriter{f: w, r: r, done: make(chan struct{})}
	go func() {
		io.Copy(sb, r)
		close(pw.done)
	}()
	return pw
}

func (p *pipeWriter) close() {
	p.f.Close()
	if p.done != nil {
		<-p.done
		p.r.Close()
	}
}

// ensureLocales generates C.UTF-8 and the host's locale in glibc stores that
// ship locale sources but no compiled locales (Gentoo binpkgs).
func (s *Store) ensureLocales(run func(argv ...string)) {
	if !fileExists(filepath.Join(s.Root, "usr/bin/localedef")) || !fileExists(filepath.Join(s.Root, "usr/share/i18n/locales")) {
		return
	}
	want := map[string][2]string{"C.utf8": {"C", "UTF-8"}}
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		v := os.Getenv(k)
		if base, cs, ok := strings.Cut(v, "."); ok && base != "C" && strings.EqualFold(strings.ReplaceAll(cs, "-", ""), "utf8") {
			want[base+".utf8"] = [2]string{base, "UTF-8"}
		}
	}
	// localedef needs gzip for compressed charmaps; stores may lack it, so
	// lpm decompresses the charmap itself
	charmap := "/var/tmp/lpm-charmap-UTF-8"
	host := filepath.Join(s.Root, strings.TrimPrefix(charmap, "/"))
	for dir, src := range want {
		if fileExists(filepath.Join(s.Root, "usr/lib/locale", dir, "LC_CTYPE")) || !fileExists(filepath.Join(s.Root, "usr/share/i18n/locales", src[0])) {
			continue
		}
		cm := src[1]
		if !fileExists(host) {
			if gz, err := os.Open(filepath.Join(s.Root, "usr/share/i18n/charmaps", src[1]+".gz")); err == nil {
				if r, err := archive.Decompress(gz); err == nil {
					os.MkdirAll(filepath.Dir(host), 0o755)
					if out, err := os.Create(host); err == nil {
						io.Copy(out, r)
						out.Close()
					}
					r.Close()
				}
				gz.Close()
			}
		}
		if fileExists(host) {
			cm = charmap
		}
		os.MkdirAll(filepath.Join(s.Root, "usr/lib/locale"), 0o755)
		run("/usr/bin/localedef", "--no-archive", "-c", "-i", src[0], "-f", cm, src[0]+"."+src[1])
	}
}

// alternatives lists where a system tool may live across distributions
// (merged /usr, merged sbin).
func alternatives(p string) []string {
	base := filepath.Base(p)
	return []string{p, "/usr/sbin/" + base, "/usr/bin/" + base, "/sbin/" + base, "/bin/" + base}
}

// triggers performs common post-transaction housekeeping.
func (s *Store) triggers() {
	s.runBatch(s.triggerRuns(false))
	s.ensureLocalesBatch()
}

// ---------------------------------------------------------------- queries

// Owner returns the package owning a path inside the store.
func (s *Store) Owner(rel string) string {
	s.LoadDetails()
	rel = strings.TrimPrefix(filepath.Clean("/"+rel), "/")
	for n, i := range s.State.Packages {
		for _, f := range i.Files {
			if f == rel {
				return n
			}
		}
	}
	return ""
}

// Generations lists saved generation numbers.
func (s *Store) Generations() []int {
	ents, _ := os.ReadDir(filepath.Join(s.Dir, "generations"))
	var out []int
	for _, e := range ents {
		if n, err := strconv.Atoi(strings.TrimSuffix(e.Name(), ".json")); err == nil {
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

// LoadGeneration reads a saved generation.
func (s *Store) LoadGeneration(n int) (*State, error) {
	st := &State{}
	p := filepath.Join(s.Dir, "generations", strconv.Itoa(n)+".json")
	if _, err := os.Stat(p); err != nil {
		return nil, fmt.Errorf("generation %d not found", n)
	}
	if err := db.Load(p, st); err != nil {
		return nil, err
	}
	return st, nil
}

// PlanRollback computes the plan to return to generation n. Packages are
// re-extracted from the download cache.
func (s *Store) PlanRollback(n int) (*Plan, error) {
	target, err := s.LoadGeneration(n)
	if err != nil {
		return nil, err
	}
	plan := &Plan{Explicit: map[string]bool{}, Base: map[string]bool{}}
	for name, ti := range target.Packages {
		cur := s.State.Packages[name]
		if cur == nil || cur.Pkg.Version != ti.Pkg.Version {
			plan.Install = append(plan.Install, ti.Pkg)
		}
		if ti.Explicit {
			plan.Explicit[name] = true
		}
		if ti.Base {
			plan.Base[name] = true
		}
	}
	for name := range s.State.Packages {
		if target.Packages[name] == nil {
			plan.Remove = append(plan.Remove, name)
		}
	}
	sort.Strings(plan.Remove)
	plan.Install = orderPackages(s.Scheme, s.Src.Backend, target.Packages, plan.Install)
	return plan, nil
}

// orderPackages sorts pkgs dependencies-first, using the package set all
// (name -> record) to find dependency edges.
func orderPackages(sch version.Scheme, backendName string, all map[string]*Installed, pkgs []*pkg.Package) []*pkg.Package {
	if len(pkgs) == 0 {
		return pkgs
	}
	ix := &pkg.Index{Backend: backendName}
	for _, i := range all {
		ix.Packages = append(ix.Packages, i.Pkg)
	}
	ix.Build()
	var names []version.Constraint
	want := map[string]bool{}
	for _, p := range pkgs {
		names = append(names, version.Constraint{Name: p.Name, Op: version.EQ, Version: p.Version})
		want[p.Name] = true
	}
	res, err := solver.Resolve(ix, sch, names, solver.Options{})
	if err != nil {
		return pkgs
	}
	var out []*pkg.Package
	for _, p := range res.Packages {
		if want[p.Name] {
			out = append(out, p)
			delete(want, p.Name)
		}
	}
	for _, p := range pkgs { // anything the resolver did not order
		if want[p.Name] {
			out = append(out, p)
		}
	}
	return out
}

// PlanRepair re-installs every package of the store at its current version.
func (s *Store) PlanRepair() *Plan {
	plan := &Plan{Explicit: map[string]bool{}, Base: map[string]bool{}}
	var pkgs []*pkg.Package
	for n, i := range s.State.Packages {
		pkgs = append(pkgs, i.Pkg)
		plan.Explicit[n] = i.Explicit
		plan.Base[n] = i.Base
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].Name < pkgs[j].Name })
	plan.Install = orderPackages(s.Scheme, s.Src.Backend, s.State.Packages, pkgs)
	return plan
}

// ApplyCached applies a plan using only cached package files.
func (s *Store) ApplyCached(plan *Plan, o ApplyOpts) error {
	files := map[string]string{}
	for _, p := range plan.Install {
		f := backend.CacheFile(s.Env.Paths, s.Src.Name, p)
		if _, err := os.Stat(f); err != nil {
			return fmt.Errorf("%s %s is no longer in the package cache", p.Name, p.Version)
		}
		files[p.Name] = f
	}
	return s.applyFiles(plan, files, o)
}

// Destroy deletes the whole store.
func (s *Store) Destroy() error {
	// make everything writable first (packages may ship read-only dirs)
	filepath.Walk(s.Dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.IsDir() {
			os.Chmod(p, 0o755)
		}
		return nil
	})
	return os.RemoveAll(s.Dir)
}

// ErrNotInstalled is returned for unknown packages.
var ErrNotInstalled = errors.New("not installed")
