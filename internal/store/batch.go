package store

import (
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/pkg"
	"github.com/IgorCielniak/lpm/internal/runtime"
	"github.com/IgorCielniak/lpm/internal/trace"
)

type stagedPkg struct {
	dir string
	ex  *backend.Extracted
}

// stageAll extracts every package into its own staging directory using all
// CPUs. Nothing in the store root changes; a failure aborts the transaction
// before anything is installed.
func (s *Store) stageAll(pkgs []*pkg.Package, files map[string]string) ([]stagedPkg, error) {
	base := filepath.Join(s.Dir, "staging")
	os.RemoveAll(base)
	out := make([]stagedPkg, len(pkgs))
	errs := make([]error, len(pkgs))
	n := goruntime.NumCPU()
	if n > len(pkgs) {
		n = len(pkgs)
	}
	sem := make(chan struct{}, max(n, 1))
	var wg sync.WaitGroup
	for i, p := range pkgs {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, p *pkg.Package) {
			defer wg.Done()
			defer func() { <-sem }()
			dir := filepath.Join(base, strconv.Itoa(i))
			ex, err := s.B.Extract(s.Env, s.Src, p, files[p.Name], dir)
			if err != nil {
				errs[i] = fmt.Errorf("installing %s: %w", p.NV(), err)
				return
			}
			out[i] = stagedPkg{dir: dir, ex: ex}
		}(i, p)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			os.RemoveAll(base)
			return nil, err
		}
	}
	return out, nil
}

// scriptRun is one program run inside the store as fake root.
type scriptRun struct {
	pkg   string // package the script belongs to ("" for triggers)
	label string
	body  string   // script text to write and run; "" = run argv directly
	argv  []string // arguments (body set) or the command line (body empty)
}

// scriptsFor prepares the maintainer scripts of a phase for runBatch. args,
// when non-nil, replaces the arguments stored with each script (upgrades);
// xbps scripts get their "update" flag set instead. Debian scripts run from
// /var/lib/dpkg/info when the package's control files are there.
func (s *Store) scriptsFor(pkgName string, scripts []backend.Script, phase string, args []string) []scriptRun {
	var out []scriptRun
	for _, sc := range scripts {
		if sc.Phase != phase {
			continue
		}
		if s.Src.Flavor == "termux" && !s.Termux {
			continue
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
		a := sc.Args
		if args != nil {
			a = args
		} else if s.Src.Backend == "xbps" && len(sc.Args) >= 4 && (phase == "post-upgrade" || phase == "pre-remove") {
			a = append([]string{}, sc.Args...)
			a[3] = "yes"
		}
		if path := s.debInfoScript(pkgName, phase); path != "" {
			// run it where dpkg would, so debconf finds the templates and config
			out = append(out, scriptRun{pkg: pkgName, label: phase, argv: append([]string{path}, a...)})
			continue
		}
		out = append(out, scriptRun{pkg: pkgName, label: phase, body: body, argv: a})
	}
	return out
}

// triggerRuns returns lpm's housekeeping commands that exist in the store.
// early = only what scripts need before they run (the linker cache).
func (s *Store) triggerRuns(early bool) []scriptRun {
	if s.Src.Flavor == "termux" && !s.Termux {
		return nil
	}
	var out []scriptRun
	add := func(argv ...string) {
		for _, cand := range alternatives(argv[0]) {
			if p, err := archive.ResolveAll(s.Root, strings.TrimPrefix(cand, "/")); err == nil && fileExists(p) {
				argv[0] = cand
				out = append(out, scriptRun{label: "trigger " + filepath.Base(cand), argv: argv})
				return
			}
		}
	}
	add("/sbin/ldconfig")
	if early {
		return out
	}
	add("/usr/bin/update-ca-certificates")
	if fileExists(filepath.Join(s.Root, "usr/share/glib-2.0/schemas")) {
		add("/usr/bin/glib-compile-schemas", "/usr/share/glib-2.0/schemas")
	}
	add("/usr/bin/fc-cache", "-s")
	return out
}

func shq(v string) string { return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'" }

// runBatch runs everything in one sandbox start: a driver script calls each
// program in order and records its exit code and output.
func (s *Store) runBatch(runs []scriptRun) {
	if len(runs) == 0 {
		return
	}
	defer trace.Span(fmt.Sprintf("scripts+triggers (%d in one sandbox)", len(runs)))()
	kind := runtime.ChooseForScripts()
	if kind == "" {
		if !s.warnedScripts {
			s.Env.Warnf("no bwrap/proot available: skipping maintainer scripts")
			s.warnedScripts = true
		}
		return
	}
	if p, err := archive.ResolveAll(s.Root, "bin/sh"); err != nil || !fileExists(p) {
		s.Env.Logf("%s: no /bin/sh in the store; skipping %d scripts", s.Src.Name, len(runs))
		return
	}
	rel := fmt.Sprintf("var/lib/lpm/scripts/batch-%d", time.Now().UnixNano())
	dir := filepath.Join(s.Root, rel)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	defer os.RemoveAll(dir)
	var d strings.Builder
	d.WriteString("#!/bin/sh\ncd /\nD=/" + rel + "\n")
	if trace.Enabled() { // per-program timings for LPM_TRACE
		d.WriteString("run() { n=$1; shift; read t0 _ </proc/uptime; \"$@\" >\"$D/$n.log\" 2>&1 </dev/null; echo $? >\"$D/$n.rc\"; read t1 _ </proc/uptime; echo \"$t0 $t1\" >\"$D/$n.time\"; }\n")
	} else {
		d.WriteString("run() { n=$1; shift; \"$@\" >\"$D/$n.log\" 2>&1 </dev/null; echo $? >\"$D/$n.rc\"; }\n")
	}
	for i, r := range runs {
		id := fmt.Sprintf("%04d", i)
		cmd := r.argv
		if r.body != "" {
			if err := os.WriteFile(filepath.Join(dir, id), []byte(r.body), 0o755); err != nil {
				continue
			}
			cmd = append([]string{"/" + rel + "/" + id}, r.argv...)
		}
		q := make([]string, len(cmd))
		for j, a := range cmd {
			q[j] = shq(a)
		}
		fmt.Fprintf(&d, "run %s %s\n", id, strings.Join(q, " "))
	}
	if err := os.WriteFile(filepath.Join(dir, "driver"), []byte(d.String()), 0o755); err != nil {
		return
	}
	null := devNull()
	defer func() {
		if null != nil {
			null.Close()
		}
	}()
	code, err := runtime.Run(kind, runtime.Spec{Root: s.Root, Argv: []string{"/bin/sh", "/" + rel + "/driver"}, AsRoot: true,
		Isolate: true, Termux: s.Termux, Stdin: null, Stdout: null, Stderr: null, Timeout: 30 * time.Minute})
	if err != nil || code != 0 {
		s.Env.Logf("%s: script driver exited %d: %v", s.Src.Name, code, err)
	}
	for i, r := range runs {
		id := fmt.Sprintf("%04d", i)
		if trace.Enabled() {
			if b, err := os.ReadFile(filepath.Join(dir, id+".time")); err == nil {
				var t0, t1 float64
				fmt.Sscan(string(b), &t0, &t1)
				what := r.label
				if r.body == "" && len(r.argv) > 0 {
					what += " " + r.argv[0]
				} else if r.pkg != "" {
					what += " " + r.pkg
				}
				fmt.Fprintf(os.Stderr, "trace   script %-40s %6.0fms\n", what, (t1-t0)*1000)
			}
		}
		rc, _ := os.ReadFile(filepath.Join(dir, id+".rc"))
		c := strings.TrimSpace(string(rc))
		if c == "0" && !s.Env.Verbose {
			continue
		}
		log, _ := os.ReadFile(filepath.Join(dir, id+".log"))
		msg := strings.TrimSpace(string(log))
		if len(msg) > 600 {
			msg = "…" + msg[len(msg)-600:]
		}
		what := r.label
		if r.pkg != "" {
			what = r.pkg + " " + r.label
		}
		if c != "0" {
			s.Env.Logf("%s: %s exited %s: %s", s.Src.Name, what, c, msg)
		} else if msg != "" { // -v: what successful scripts said
			s.Env.Logf("%s: %s:\n%s", s.Src.Name, what, msg)
		}
	}
}

// ensureLocalesBatch generates missing compiled locales (see ensureLocales).
func (s *Store) ensureLocalesBatch() {
	var runs []scriptRun
	s.ensureLocales(func(argv ...string) {
		runs = append(runs, scriptRun{label: "trigger localedef", argv: argv})
	})
	s.runBatch(runs)
	os.Remove(filepath.Join(s.Root, "var/tmp/lpm-charmap-UTF-8"))
}

// debInfoScript returns the store path ("/var/lib/dpkg/info/<pkg>.postinst")
// of a Debian package's maintainer script for phase, or "" when the store is
// not a deb store or the file is not there (packages extracted by an older
// lpm, or a package already removed).
func (s *Store) debInfoScript(pkgName, phase string) string {
	file := map[string]string{"pre-install": "preinst", "post-install": "postinst", "pre-remove": "prerm", "post-remove": "postrm"}[phase]
	if file == "" || pkgName == "" || s.Src == nil || s.Src.Backend != "deb" {
		return ""
	}
	dir := filepath.Join(s.Root, "var/lib/dpkg/info")
	cands := []string{filepath.Join(dir, pkgName+"."+file)}
	if m, _ := filepath.Glob(filepath.Join(dir, pkgName+":*."+file)); len(m) > 0 {
		cands = append(cands, m...)
	}
	for _, c := range cands {
		if fi, err := os.Lstat(c); err == nil && fi.Mode().IsRegular() {
			return "/var/lib/dpkg/info/" + filepath.Base(c)
		}
	}
	return ""
}
