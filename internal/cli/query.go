package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/hostindex"
	"github.com/IgorCielniak/lpm/internal/lang"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/trace"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	register(&command{Name: "update", Aliases: []string{"sync", "refresh"}, Args: "[source...] [--files] [--force] [--native]", Lock: true,
		Help: "Download fresh package indexes\n\n--files also downloads the repositories' file lists (large; used by `lpm provides`); once\nenabled for a source they are refreshed on every update. --native also refreshes the host package manager.",
		Run:  cmdUpdate})
	register(&command{Name: "search", Dry: readOnly, Aliases: []string{"s", "find"}, Args: "<query> [-s source[,native]] [--no-native] [--exact] [--github] [--limit N] [--json]",
		Help: "Search packages in every enabled source and the host package manager\n\nMatches names first, then descriptions. Native results come from the host's own repository\nmetadata (apt lists, pacman sync dbs, apk/dnf/zypper/xbps caches) and are labelled with the\nmanager's name; disable with --no-native or search_native = false.\n--github searches GitHub repositories instead (install them with lpm install github:owner/repo).",
		Run:  cmdSearch})
	register(&command{Name: "info", Dry: readOnly, Aliases: []string{"show"}, Args: "<package> [--json]",
		Help: "Show details about a package from every source that has it", Run: cmdInfo})
}

func cmdUpdate(a *App) error {
	if err := a.offline("update indexes"); err != nil {
		return err
	}
	srcs, err := a.sourcesFor()
	if err != nil {
		return err
	}
	if len(a.Opts.Pos) > 0 {
		srcs = nil
		for _, n := range a.Opts.Pos {
			s := a.Cfg.Source(n)
			if s == nil {
				return fmt.Errorf("unknown source %q", n)
			}
			srcs = append(srcs, s)
		}
	}
	err = a.syncSources(srcs)
	a.migrateStores(srcs)
	if a.Opts.Bool("native") {
		if r, nerr := a.nativeRunner(); nerr == nil {
			ui.Info("Refreshing %s", r.M.Name)
			if nerr := r.Run("update"); nerr != nil {
				err = errors.Join(err, nerr)
			}
		}
	}
	return err
}

func (a *App) syncSources(srcs []*config.Source) error {
	if err := a.offline("download package indexes"); err != nil {
		return err
	}
	type res struct {
		src       *config.Source
		n         int
		err       error
		dur       time.Duration
		unchanged bool
		files     string
	}
	results := make([]res, len(srcs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8) // network-bound: sync many sources at once
	for i, s := range srcs {
		wg.Add(1)
		go func(i int, s *config.Source) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			start := time.Now()
			b, err := backend.Get(s.Backend)
			if err != nil {
				results[i] = res{src: s, err: err}
				return
			}
			env := *a.Env // per-source copy: change tracking is per sync
			env.Force = a.Opts.Bool("force", "f")
			if lx, err := pkg.OpenLix(backend.IndexPath(a.Cfg.Paths, s.Name)); err != nil || lx.OldFormat() ||
				backend.IndexOutdated(a.Cfg.Paths, s.Name, b) {
				env.Force = true // missing, unreadable, in an older format or parsed by an older parser
			}
			end := trace.Span("fetch+parse " + s.Name)
			ix, err := b.Sync(a.Ctx, &env, s)
			end()
			unchanged := errors.Is(err, backend.ErrUnchanged)
			n := 0
			if unchanged {
				var lx *pkg.Index
				if lx, err = backend.LoadIndex(a.Cfg.Paths, s.Name); err == nil {
					n = lx.Len()
				}
				ix = nil
			} else if err == nil {
				end := trace.Span("write index " + s.Name)
				err = backend.SaveIndex(a.Cfg.Paths, ix)
				if err == nil {
					err = backend.SaveIndexRevision(a.Cfg.Paths, s.Name, b)
				}
				n = len(ix.Packages)
				end()
			}
			note := ""
			if err == nil {
				end := trace.Span("file lists " + s.Name)
				note, err = a.syncFiles(&env, s, ix, !unchanged)
				end()
			}
			results[i] = res{src: s, n: n, err: err, dur: time.Since(start), unchanged: unchanged, files: note}
		}(i, s)
	}
	wg.Wait()
	var errs []error
	for _, r := range results {
		if r.err != nil {
			ui.Error("%-10s %v", r.src.Name, r.err)
			errs = append(errs, fmt.Errorf("%s: %w", r.src.Name, r.err))
			continue
		}
		if !ui.Quiet {
			note := ""
			if r.unchanged {
				note = ui.Dim(" (up to date)")
			}
			if r.files != "" {
				note += ui.Dim(" · " + r.files)
			}
			fmt.Printf("%s %-10s %6d packages  %s%s\n", ui.Green("✓"), r.src.Name, r.n, ui.Dim(r.dur.Round(time.Millisecond).String()), note)
		}
	}
	if len(errs) == len(srcs) && len(srcs) > 0 {
		return errors.Join(errs...)
	}
	if len(errs) > 0 {
		return &ExitError{Code: 1}
	}
	return nil
}

type hit struct {
	p     *pkg.Package
	score int
	inst  bool
}

// scoreEntry ranks a package against a lower-case query: exact name >
// name prefix > name substring > description substring.
func scoreEntry(name, desc, q string) int {
	if i := strings.LastIndexByte(name, '/'); i >= 0 && !strings.Contains(q, "/") {
		name = name[i+1:] // Gentoo "category/name": rank by the name
	}
	switch {
	case equalFoldASCII(name, q):
		return 100
	case len(name) >= len(q) && equalFoldASCII(name[:len(q)], q):
		return 80 - min(len(name)-len(q), 30)
	case containsFold(name, q):
		return 50 - min(len(name)-len(q), 30)
	case containsFold(desc, q):
		return 10
	}
	return 0
}

func score(p *pkg.Package, q string) int { return scoreEntry(p.Name, p.Description, q) }

func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 32
	}
	return c
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		if lowerASCII(a[i]) != b[i] {
			return false
		}
	}
	return true
}

// containsFold reports whether s contains q, ignoring ASCII case; q must be
// lower case. Candidate positions are found with IndexByte (vectorized),
// once for the lower- and once for the upper-case first byte.
func containsFold(s, q string) bool {
	if q == "" {
		return true
	}
	if len(q) > len(s) {
		return false
	}
	last := len(s) - len(q) // last possible start
	lo := q[0]
	scan := func(c byte) bool {
		for i := 0; i <= last; {
			j := strings.IndexByte(s[i:last+1], c)
			if j < 0 {
				return false
			}
			i += j
			if equalFoldASCII(s[i+1:i+len(q)], q[1:]) {
				return true
			}
			i++
		}
		return false
	}
	if scan(lo) {
		return true
	}
	if lo >= 'a' && lo <= 'z' {
		return scan(lo - 32)
	}
	return false
}

func cmdSearch(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: lpm search <query>")
	}
	if ok, err := a.searchExt(); ok { // --aur, --flatpak, --appimage
		return err
	}
	q := strings.ToLower(strings.Join(a.Opts.Pos, " "))
	if a.Opts.Bool("github", "gh") {
		res, err := a.forgeClient().Search(a.Ctx, strings.Join(a.Opts.Pos, " "), a.Opts.Int(15, "limit"))
		if err != nil {
			return err
		}
		w := ui.Width()
		for _, r := range res {
			lang := ""
			if r.Language != "" {
				lang = " " + ui.Dim(r.Language)
			}
			fmt.Printf("%s %s%s\n", ui.Bold(r.Key), ui.Yellow(fmt.Sprintf("★%d", r.Stars)), lang)
			if r.Description != "" {
				fmt.Printf("    %s\n", ui.Truncate(r.Description, max(w-6, 20)))
			}
		}
		if len(res) == 0 {
			return &ExitError{Code: 1}
		}
		return nil
	}
	srcs, err := a.syncedSources()
	if err != nil {
		return err
	}
	limit := a.Opts.Int(40, "limit")
	exact := a.Opts.Bool("exact", "e")
	var hits []hit
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, s := range srcs {
		wg.Add(1)
		go func(s *config.Source) {
			defer wg.Done()
			ix, err := backend.LoadIndex(a.Cfg.Paths, s.Name)
			if err != nil {
				ui.Warn("%v", err)
				return
			}
			installed := store.InstalledVersions(a.Cfg.Paths, s.Name)
			var local []hit
			ix.EachMatch(q, func(name, ver, desc string) bool {
				sc := scoreEntry(name, desc, q)
				if sc == 0 || (exact && sc < 100) {
					return true
				}
				// strings from the mapped index: copy what outlives the scan
				p := &pkg.Package{Name: strings.Clone(name), Version: strings.Clone(ver), Description: strings.Clone(desc), Source: s.Name}
				local = append(local, hit{p: p, score: sc*1000 + s.Priority, inst: installed[name] != ""})
				return true
			})
			mu.Lock()
			hits = append(hits, local...)
			mu.Unlock()
		}(s)
	}
	nativeRaw := false
	if a.Cfg.Settings.SearchNative && !a.Opts.Bool("no-native") && a.nativeSelected() || a.Opts.Bool("native") {
		if d := a.Native(); d.Manager != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sm := a.nativeSummary()
				if sm == nil {
					nativeRaw = true // metadata not readable: run the manager's own search
					return
				}
				inst := hostindex.InstalledCached(d.Manager, a.Cfg.Paths)
				prio := 0
				for _, s := range srcs {
					prio = max(prio, s.Priority)
				}
				if a.Cfg.Settings.PreferNative {
					prio++ // ties go to the host, as install would
				} else {
					prio = 0
				}
				var local []hit
				sm.EachMatch(q, func(name, ver, desc string) bool {
					sc := scoreEntry(name, desc, q)
					if sc == 0 || (exact && sc < 100) {
						return true
					}
					p := &pkg.Package{Name: strings.Clone(name), Version: strings.Clone(ver), Description: strings.Clone(desc), Source: "native"}
					local = append(local, hit{p: p, score: sc*1000 + prio, inst: inst[name]})
					return true
				})
				mu.Lock()
				hits = append(hits, local...)
				mu.Unlock()
			}()
		}
	}
	wg.Wait()
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].p.Name < hits[j].p.Name
	})
	total := len(hits)
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	if a.Opts.Bool("json") {
		out := []map[string]any{}
		for _, h := range hits {
			out = append(out, map[string]any{"source": h.p.Source, "name": h.p.Name, "version": h.p.Version,
				"description": h.p.Description, "installed": h.inst})
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	w := ui.Width()
	for _, h := range hits {
		mark := ""
		if h.inst {
			mark = " " + ui.Green("[installed]")
		}
		head := fmt.Sprintf("%s/%s %s", h.p.Source, h.p.Name, h.p.Version)
		label := h.p.Source + "/"
		if h.p.Source == "native" && a.Native().Manager != nil {
			label = a.Native().Manager.Name + "/"
		}
		fmt.Printf("%s%s %s%s\n", ui.Magenta(label), ui.Bold(h.p.Name), ui.Green(h.p.Version), mark)
		if h.p.Description != "" {
			fmt.Printf("    %s\n", ui.Truncate(h.p.Description, max(w-6, 20)))
		}
		_ = head
	}
	if total > len(hits) {
		fmt.Fprintf(os.Stderr, "%s\n", ui.Dim(fmt.Sprintf("… %d more results (use --limit 0 to show all)", total-len(hits))))
	}
	if nativeRaw {
		if r, err := a.nativeRunner(); err == nil {
			fmt.Println(ui.Bold("\nnative (" + r.M.Name + "):"))
			r.Run("search", a.Opts.Pos...)
		}
	}
	if total == 0 && !nativeRaw {
		return &ExitError{Code: 1}
	}
	return nil
}

func cmdInfo(a *App) error {
	if len(a.Opts.Pos) == 0 {
		return errors.New("usage: lpm info <package>")
	}
	all := []any{}
	found := false
	for _, arg := range a.Opts.Pos {
		if kind, name, _, ok := lang.Parse(arg); ok {
			if err := a.infoLang(kind, name); err != nil {
				return err
			}
			found = true
			continue
		}
		if kind, name, ok := extSpec(arg); ok && kind != "appimage-file" {
			if err := a.infoExt(kind, name); err != nil {
				return err
			}
			found = true
			continue
		}
		if r, ok := forge.Parse(arg); ok {
			if err := a.forgeInfo(r); err != nil {
				return err
			}
			found = true
			continue
		}
		sp, err := parseSpec(arg)
		if err != nil {
			return err
		}
		if sp.Source == "native" {
			r, err := a.nativeRunner()
			if err != nil {
				return err
			}
			found = true
			if err := r.Run("info", sp.Name); err != nil {
				return err
			}
			continue
		}
		synced, err := a.syncedSources()
		if err != nil {
			return err
		}
		var srcs []*config.Source
		for _, s := range synced {
			if sp.Source != "" && s.Name != sp.Source {
				continue
			}
			if ix, err := a.Index(s.Name); err != nil || !ix.HasName(sp.Name) {
				continue
			}
			srcs = append(srcs, s)
		}
		a.preload(srcs)
		for _, s := range srcs {
			ix, err := a.Index(s.Name)
			if err != nil {
				continue
			}
			p := ix.Newest(sp.Name)
			if p == nil {
				continue
			}
			found = true
			inst := a.installedRow(s, p.Name)
			if a.Opts.Bool("json") {
				all = append(all, infoJSON(s, p, inst)) // stable field names (integrate.go)
				continue
			}
			printInfo(p, inst, s)
		}
	}
	if a.Opts.Bool("json") {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(all)
	}
	if !found {
		return fmt.Errorf("no package %q found in any source%s", strings.Join(a.Opts.Pos, " "), a.posHint())
	}
	return nil
}

func printInfo(p *pkg.Package, inst *store.Installed, s *config.Source) {
	row := func(k, v string) {
		if v != "" {
			fmt.Printf("%-15s: %s\n", ui.Bold(k), v)
		}
	}
	row("Source", fmt.Sprintf("%s (%s, %s)", s.Name, s.Flavor, s.Backend))
	row("Name", p.Name)
	row("Version", p.Version)
	if inst != nil {
		row("Installed", inst.Pkg.Version+" ("+inst.Time.Format("2006-01-02 15:04")+")")
	}
	row("Description", p.Description)
	row("Architecture", p.Arch)
	row("Repository", p.Repo)
	row("URL", p.URL)
	row("License", p.License)
	row("Section", p.Section)
	if len(p.Groups) > 0 {
		row("Groups", strings.Join(p.Groups, " "))
	}
	row("Maintainer", p.Maintainer)
	row("Download size", fetch.HumanSize(p.Size))
	if p.InstalledSize > 0 {
		row("Installed size", fetch.HumanSize(p.InstalledSize))
	}
	var deps []string
	for _, d := range p.Depends {
		deps = append(deps, d.String())
	}
	if len(deps) > 0 {
		row("Depends", strings.Join(deps, ", "))
	}
	var provs []string
	for _, pr := range p.Provides {
		if !strings.HasPrefix(pr.Name, "/") {
			provs = append(provs, pr.String())
		}
	}
	if len(provs) > 0 {
		row("Provides", ui.Truncate(strings.Join(provs, ", "), 400))
	}
	var conf []string
	for _, c := range p.Conflicts {
		conf = append(conf, c.String())
	}
	if len(conf) > 0 {
		row("Conflicts", strings.Join(conf, ", "))
	}
	fmt.Println()
}

// migrateStores rewrites stores still in the old single-file state format
// (file lists inline in state.json) so later read-only commands stay fast.
func (a *App) migrateStores(srcs []*config.Source) {
	for _, s := range srcs {
		if !store.Exists(a.Cfg.Paths, s.Name) {
			continue
		}
		rows, ok := store.InstalledList(a.Cfg.Paths, s.Name)
		oldTSV := !ok || (len(rows) > 0 && rows[0].Time.IsZero()) // before the install-time column
		if st, err := store.Open(a.Env, s); err == nil && (oldTSV || st.NeedsMigration()) {
			if err := st.Save(); err != nil {
				a.Env.Logf("%s: migrating store state: %v", s.Name, err)
			}
		}
	}
}

// installedRow returns what info shows about an installed package, from
// installed.tsv when it has the install time, else from the store state.
func (a *App) installedRow(s *config.Source, name string) *store.Installed {
	if rows, ok := store.InstalledList(a.Cfg.Paths, s.Name); ok {
		i := sort.Search(len(rows), func(i int) bool { return rows[i].Name >= name })
		if i == len(rows) || rows[i].Name != name {
			return nil
		}
		if r := rows[i]; !r.Time.IsZero() {
			return &store.Installed{Pkg: &pkg.Package{Name: r.Name, Version: r.Version}, Explicit: r.Explicit, Time: r.Time}
		}
	}
	if !store.Exists(a.Cfg.Paths, s.Name) {
		return nil
	}
	if st, err := store.Open(a.Env, s); err == nil {
		return st.State.Packages[name]
	}
	return nil
}
