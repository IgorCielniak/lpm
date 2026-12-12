package hostcmd

import (
	"bytes"
	"debug/elf"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/IgorCielniak/lpm/internal/optstore"
	"github.com/IgorCielniak/lpm/internal/sysstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// The library check of system packages: before an install, upgrade or
// removal changes anything, the dynamic loader (ldd -r: every library
// found and every symbol bound, without running the program) is run over
// the system as the change would leave it, in a private mount namespace
// (the new files over /, the removed ones hidden), for the package's own
// programs and libraries and for every program and library on the system
// that needs a library the change adds, replaces or removes. What it
// reports there and not on the system as it is now (a library not found, a
// symbol a new version dropped) stops the change. The .pc files the package
// installs must name library and include directories that exist.

// libChange is what a change does to the files the loader sees.
type libChange struct {
	stage   string          // staging tree of the new files ("" for a removal)
	removed []string        // paths that go
	newELF  []string        // paths of the package's programs and libraries (from stage)
	newPC   []string        // paths of the .pc files it installs (from stage)
	touched map[string]bool // paths added, replaced or removed
}

func planLibChange(p *sysstore.Plan) libChange {
	c := libChange{stage: p.Stage(), touched: map[string]bool{}}
	for _, a := range p.Actions {
		if a.Kind != sysstore.Add && a.Kind != sysstore.Replace {
			continue
		}
		c.touched[a.Path] = true
		if a.Type != "f" {
			continue
		}
		switch {
		case strings.HasSuffix(a.Path, ".pc") && strings.Contains(a.Path, "/pkgconfig/"):
			c.newPC = append(c.newPC, a.Path)
		case (strings.Contains(filepath.Base(a.Path), ".so") || a.Mode&0o111 != 0) && optstore.IsELF(a.Source()):
			c.newELF = append(c.newELF, a.Path)
		}
	}
	for _, e := range p.Remove {
		c.removed = append(c.removed, e.Path)
		c.touched[e.Path] = true
	}
	return c
}

func removeLibChange(rps []*sysstore.RemovePlan) libChange {
	c := libChange{touched: map[string]bool{}}
	for _, rp := range rps {
		for _, e := range rp.Remove {
			c.removed = append(c.removed, e.Path)
			c.touched[e.Path] = true
		}
	}
	return c
}

// affectedLibs are the names in the loader's directories (under root) the
// change touches: what a program's DT_NEEDED can name. That is the files
// themselves and the symlinks that lead to one (libz.so.1 -> libz.so.1.3.1:
// programs name the soname, an upgrade replaces the file behind it).
func affectedLibs(root string, touched map[string]bool, loaderDirs []string) map[string]bool {
	dirs := map[string]bool{}
	for _, d := range loaderDirs {
		d = filepath.Clean(d)
		if r, err := filepath.EvalSymlinks(filepath.Join(root, d)); err == nil {
			if rel, err := filepath.Rel(root, r); err == nil {
				d = "/" + rel
			}
		}
		dirs[filepath.Clean(d)] = true
	}
	out := map[string]bool{}
	for p := range touched {
		if dirs[filepath.Dir(p)] && strings.Contains(filepath.Base(p), ".so") {
			out[filepath.Base(p)] = true
		}
	}
	for d := range dirs {
		ents, err := os.ReadDir(filepath.Join(root, d))
		if err != nil {
			continue
		}
		for _, e := range ents {
			if e.Type()&fs.ModeSymlink == 0 || !strings.Contains(e.Name(), ".so") || out[e.Name()] {
				continue
			}
			// each link of the chain: libz.so -> libz.so.1 -> libz.so.1.3.1
			p := filepath.Join(d, e.Name())
			for range 10 {
				target, err := os.Readlink(filepath.Join(root, p))
				if err != nil {
					break
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(p), target)
				}
				p = filepath.Clean(target)
				if touched[p] {
					out[e.Name()] = true
					break
				}
			}
		}
	}
	return out
}

// libScanDirs are where programs and libraries live.
var libScanDirs = []string{"/usr/bin", "/usr/sbin", "/usr/libexec", "/usr/lib", "/usr/lib64", "/usr/local", "/opt"}

// libConsumers lists the programs and libraries under root that need one
// of names (DT_NEEDED), except the paths in skip.
func libConsumers(root string, names map[string]bool, skip map[string]bool) []string {
	if len(names) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, d := range libScanDirs {
		top, err := filepath.EvalSymlinks(filepath.Join(root, d))
		if err != nil || seen[top] {
			continue
		}
		seen[top] = true
		filepath.WalkDir(top, func(p string, de fs.DirEntry, err error) error {
			if err != nil || !de.Type().IsRegular() {
				return nil
			}
			if !strings.Contains(de.Name(), ".so") {
				fi, err := de.Info()
				if err != nil || fi.Mode()&0o111 == 0 {
					return nil
				}
			}
			rel := "/" + strings.TrimPrefix(strings.TrimPrefix(p, root), "/")
			if skip[rel] {
				return nil
			}
			f, err := elf.Open(p)
			if err != nil {
				return nil
			}
			defer f.Close()
			needed, _ := f.DynString(elf.DT_NEEDED)
			for _, n := range needed {
				if names[n] {
					out = append(out, rel)
					break
				}
			}
			return nil
		})
	}
	sort.Strings(out)
	return out
}

// lddProblemRE matches what ldd -r reports as a failure.
var lddProblemRE = regexp.MustCompile(`not found|undefined symbol|not defined in file`)

// newProblems are the problems after the change that were not there before.
func newProblems(before, after map[string][]string) map[string][]string {
	out := map[string][]string{}
	for f, ps := range after {
		had := map[string]bool{}
		for _, p := range before[f] {
			had[p] = true
		}
		for _, p := range ps {
			if !had[p] {
				out[f] = append(out[f], p)
			}
		}
	}
	return out
}

// pcProblems checks the libdir and includedir of the new .pc files: they
// must exist after the change (in the stage, or on the system and not
// removed).
func pcProblems(root string, c libChange) []string {
	removed := map[string]bool{}
	for _, r := range c.removed {
		removed[r] = true
	}
	exists := func(dir string) bool {
		if fi, err := os.Stat(filepath.Join(c.stage, dir)); err == nil && fi.IsDir() {
			return true
		}
		fi, err := os.Stat(filepath.Join(root, dir))
		return err == nil && fi.IsDir() && !removed[dir]
	}
	var out []string
	for _, pc := range c.newPC {
		b, err := os.ReadFile(filepath.Join(c.stage, pc))
		if err != nil {
			continue
		}
		vars := pcVars(string(b))
		for _, k := range []string{"libdir", "includedir"} {
			v, ok := vars[k]
			if !ok || !strings.HasPrefix(v, "/") || strings.Contains(v, "${") {
				continue
			}
			if !exists(v) {
				out = append(out, fmt.Sprintf("%s: %s=%s is not a directory", pc, k, v))
			}
		}
	}
	return out
}

var pcVarRE = regexp.MustCompile(`\$\{([A-Za-z0-9_.]+)\}`)

// pcVars reads the variables of a .pc file, ${name} expanded.
func pcVars(s string) map[string]string {
	raw := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.IndexAny(line, "=:")
		if i <= 0 || line[i] != '=' {
			continue
		}
		raw[strings.TrimSpace(line[:i])] = strings.TrimSpace(line[i+1:])
	}
	out := map[string]string{}
	for k, v := range raw {
		for range 10 {
			nv := pcVarRE.ReplaceAllStringFunc(v, func(m string) string {
				if r, ok := raw[m[2:len(m)-1]]; ok {
					return r
				}
				return m
			})
			if nv == v {
				break
			}
			v = nv
		}
		out[k] = v
	}
	return out
}

// checkLibs runs the library check of a change on the running system; an
// error lists what would break. lpm sys install/remove --ignore-libs skips it.
func (a app) checkLibs(s *sysstore.Store, c libChange) error {
	if a.Opts.Bool("ignore-libs") {
		ui.Warn("the library check is skipped (--ignore-libs)")
		return nil
	}
	if s.Root != "/" {
		a.Env.Logf("library check: only on the running system (root %s)", s.Root)
		return nil
	}
	var problems []string
	for _, p := range pcProblems("/", c) {
		problems = append(problems, p)
	}
	names := affectedLibs("/", c.touched, optstore.LoaderDirs(""))
	check := libConsumers("/", names, c.touched)
	check = append(check, c.newELF...)
	if len(check) > 0 {
		ui.Info("library check: %s (ldd -r over the system as it is and as the change leaves it)…", fmt.Sprintf("%d programs and libraries", len(check)))
		before, err := runLdd(check, nil)
		if err != nil {
			return fmt.Errorf("library check (the system as it is): %w", err)
		}
		after, err := runLdd(check, &c)
		if err != nil {
			return fmt.Errorf("library check (as the change leaves it): %w", err)
		}
		files := newProblems(before, after)
		var keys []string
		for f := range files {
			keys = append(keys, f)
		}
		sort.Strings(keys)
		for _, f := range keys {
			for _, p := range files[f] {
				problems = append(problems, f+": "+p)
			}
		}
	}
	if len(problems) == 0 {
		return nil
	}
	shown := problems
	if len(shown) > 30 {
		shown = append(shown[:30:30], fmt.Sprintf("… and %d more", len(problems)-30))
	}
	return fmt.Errorf("the change would break what the dynamic loader finds (nothing was changed):\n  %s\n"+
		"(--ignore-libs goes ahead anyway)", strings.Join(shown, "\n  "))
}

// runLdd runs the dynamic loader in trace mode over the files (what ldd -r
// does: every library found, every symbol bound, the program's own code not
// run): on the system as it is (c nil), or over the system as c leaves it.
// Only the loader the files name and, for the after state, the running
// system's ldconfig are used: no program a change could break (grep, a
// shell) takes part. The after state is an overlay (the removed paths
// hidden, the stage, /) in a private mount namespace of one locked thread;
// the loader runs chrooted into it.
func runLdd(files []string, c *libChange) (map[string][]string, error) {
	if c == nil {
		return lddAll(files, "")
	}
	type result struct {
		res map[string][]string
		err error
	}
	tmp, err := os.MkdirTemp("/run", "lpm-libcheck-")
	if err != nil {
		return nil, err
	}
	// removed from the system's /run (in the namespace it is a mount point)
	defer os.Remove(tmp)
	ch := make(chan result, 1)
	go func() {
		// never unlocked: the thread, and with it the namespace, ends with this goroutine
		goruntime.LockOSThread()
		res, err := lddInOverlay(files, c, tmp)
		ch <- result{res, err}
	}()
	r := <-ch
	return r.res, r.err
}

func lddInOverlay(files []string, c *libChange, tmp string) (map[string][]string, error) {
	if err := syscall.Unshare(syscall.CLONE_NEWNS); err != nil {
		return nil, fmt.Errorf("unshare: %w", err)
	}
	// first: nothing mounted here may reach the system's mounts
	if err := syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, ""); err != nil {
		return nil, fmt.Errorf("making the mounts private: %w", err)
	}
	if err := syscall.Mount("lpm-libcheck", tmp, "tmpfs", 0, "mode=0755"); err != nil {
		return nil, fmt.Errorf("tmpfs: %w", err)
	}
	wh, empty, upper, work, m := tmp+"/wh", tmp+"/empty", tmp+"/upper", tmp+"/work", tmp+"/m"
	for _, d := range []string{wh, empty, upper, work, m} {
		if err := os.Mkdir(d, 0o755); err != nil {
			return nil, err
		}
	}
	for _, r := range c.removed {
		if err := os.MkdirAll(filepath.Join(wh, filepath.Dir(r)), 0o755); err != nil {
			return nil, err
		}
		if err := syscall.Mknod(filepath.Join(wh, r), syscall.S_IFCHR, 0); err != nil { // an overlay whiteout
			return nil, fmt.Errorf("whiteout %s: %w", r, err)
		}
	}
	// the stage cannot be a layer itself when it is on the same file system as /
	// (the kernel refuses overlapping layers): what the loader reads is copied
	stage := empty
	if c.stage != "" {
		stage = tmp + "/stage"
		if err := copyLoaderFiles(c.stage, stage); err != nil {
			return nil, fmt.Errorf("copying the new programs and libraries: %w", err)
		}
	}
	// writable (on the tmpfs) for ldconfig's cache of the after state
	opts := "lowerdir=" + wh + ":" + stage + ":/,upperdir=" + upper + ",workdir=" + work
	if err := syscall.Mount("lpm-libcheck", m, "overlay", 0, opts); err != nil {
		return nil, fmt.Errorf("overlay (%s): %w", opts, err)
	}
	for _, d := range []string{"dev", "proc"} {
		if err := syscall.Mount("/"+d, filepath.Join(m, d), "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
			return nil, fmt.Errorf("bind /%s: %w", d, err)
		}
	}
	if out, err := exec.Command("ldconfig", "-r", m).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("ldconfig -r: %v: %s", err, out)
	}
	return lddAll(files, m)
}

// lddAll runs the loader over files, chrooted into root unless it is "",
// several at a time; processes start from the calling thread (the locked
// one of lddInOverlay, in its namespace).
func lddAll(files []string, root string) (map[string][]string, error) {
	interp := defaultInterp()
	if interp == "" {
		return nil, fmt.Errorf("no dynamic loader found (PT_INTERP of /bin/sh)")
	}
	res := map[string][]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, goruntime.NumCPU())
	for _, f := range files {
		sem <- struct{}{}
		var out bytes.Buffer
		ld := interp
		if p := elfInterp(filepath.Join(root, f)); p != "" {
			ld = p
		}
		cmd := exec.Command(ld, f)
		cmd.Env = []string{"LD_TRACE_LOADED_OBJECTS=1", "LD_WARN=yes", "LD_BIND_NOW=yes", "LANG=C"}
		cmd.Stdout, cmd.Stderr = &out, &out
		cmd.Dir = "/"
		if root != "" {
			cmd.SysProcAttr = &syscall.SysProcAttr{Chroot: root}
		}
		if err := cmd.Start(); err != nil {
			<-sem
			mu.Lock()
			res[f] = []string{"the loader did not start: " + err.Error()}
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func(f string) {
			defer wg.Done()
			timer := time.AfterFunc(30*time.Second, func() { cmd.Process.Kill() })
			cmd.Wait()
			timer.Stop()
			<-sem
			var ps []string
			for _, line := range strings.Split(out.String(), "\n") {
				line = strings.Join(strings.Fields(line), " ")
				if lddProblemRE.MatchString(line) {
					ps = append(ps, line)
				}
			}
			mu.Lock()
			res[f] = ps
			mu.Unlock()
		}(f)
	}
	wg.Wait()
	return res, nil
}

// elfInterp is the program interpreter (PT_INTERP) an executable names.
func elfInterp(p string) string {
	f, err := elf.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	for _, pr := range f.Progs {
		if pr.Type == elf.PT_INTERP {
			b := make([]byte, pr.Filesz)
			if _, err := pr.ReadAt(b, 0); err == nil {
				return strings.TrimRight(string(b), "\x00")
			}
		}
	}
	return ""
}

// defaultInterp is the system's dynamic loader, for shared libraries
// (which name none).
func defaultInterp() string {
	for _, p := range []string{"/bin/sh", "/usr/bin/env"} {
		if i := elfInterp(p); i != "" {
			return i
		}
	}
	return ""
}

// copyLoaderFiles copies from a staging tree what the dynamic loader
// reads: directories, symlinks, ELF files and the loader's configuration
// (headers, documentation and data are left out).
func copyLoaderFiles(from, to string) error {
	return filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(dst, 0o755)
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(target, dst)
		case !d.Type().IsRegular():
			return nil
		}
		if !optstore.IsELF(p) && !strings.HasPrefix(rel, "etc/ld.so.conf") {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	})
}
