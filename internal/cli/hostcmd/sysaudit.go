package hostcmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/recipe"
	"github.com/IgorCielniak/lpm/internal/sysstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// lpm sys audit compares the recipes of system packages with what the
// installed packages show of how they were built, without building: a
// recipe that would build something else is found before an upgrade uses
// it. What it reads: the recipe's version, its configure command against
// the one the software records (gcc -v, Python's CONFIG_ARGS, Perl's
// config_args), static libraries (installed or not, against
// --disable-static), the library directory of the installed .pc and .la
// files, versioned doc directories, configuration and state directories,
// and the paths the install steps name. Only a build shows everything
// (lpm sys adopt NAME builds and compares); the audit says which packages'
// lists of files come from a book rather than a build.

// auditFinding is one difference between a recipe and the installed package.
type auditFinding struct {
	Note bool // worth knowing, not a mistake in the recipe
	Text string
}

// auditInput is what the checks read of one package.
type auditInput struct {
	root    string
	pkg     *sysstore.Package
	rec     *recipe.Recipe
	steps   string // pre, steps and post
	install string
	// recorded returns the configure arguments the installed software
	// records (nil: none)
	recorded func(name string) []string
}

func auditPackage(in auditInput) []auditFinding {
	var out []auditFinding
	add := func(note bool, f string, args ...any) {
		out = append(out, auditFinding{Note: note, Text: fmt.Sprintf(f, args...)})
	}
	all := in.steps + "\n" + in.install
	if in.rec.Version != in.pkg.Version {
		add(false, "the recipe builds %s, the system has %s", in.rec.Version, in.pkg.Version)
	}
	for _, f := range auditConfigure(in) {
		out = append(out, f)
	}
	for _, f := range auditStatic(in.root, in.pkg, all) {
		out = append(out, f)
	}
	for _, f := range auditLibDirs(in.root, in.pkg, all) {
		out = append(out, f)
	}
	for _, f := range auditDocDirs(in.root, in.pkg, all) {
		out = append(out, f)
	}
	for _, f := range auditConfDirs(in.pkg, in.steps) {
		out = append(out, f)
	}
	for _, p := range auditInstallPaths(in.root, in.install) {
		add(true, "the install steps make %s, which this system does not have (an upgrade adds it)", p)
	}
	return out
}

// configureRE finds a configure command: autotools, Perl's Configure, OpenSSL's Configure/config.
var configureRE = regexp.MustCompile(`(?m)(?:^|[;&|(]\s*)((?:\.\./|\./)configure|sh Configure|\./Configure|\./config)(?:[ \t]|\\\n|$)`)

// configureArgs returns the arguments of the first configure command in
// steps, as the shell would split them (variables left as they are).
func configureArgs(steps string) (cmd string, args []string, ok bool) {
	loc := configureRE.FindStringSubmatchIndex(steps)
	if loc == nil {
		return "", nil, false
	}
	cmd = steps[loc[2]:loc[3]]
	return cmd, shellWords(steps[loc[3]:]), true
}

// shellWords splits the first command of s (to an unquoted newline, ;, &&,
// || or |) into words: quotes removed, backslash-newline joined.
func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	in := false
	flush := func() {
		if in {
			words = append(words, cur.String())
			cur.Reset()
			in = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			if s[i+1] == '\n' {
				i++
				continue
			}
			cur.WriteByte(s[i+1])
			in = true
			i++
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				j = len(s) - i - 1
			}
			cur.WriteString(s[i+1 : i+1+j])
			in = true
			i += j + 1
		case c == '"':
			j := i + 1
			for ; j < len(s) && s[j] != '"'; j++ {
				if s[j] == '\\' && j+1 < len(s) {
					j++
					cur.WriteByte(s[j])
					continue
				}
				cur.WriteByte(s[j])
			}
			in = true
			i = j
		case c == '\n' || c == ';' || c == '|' || c == '&' || c == '#' && !in:
			flush()
			return words
		case c == ' ' || c == '\t':
			flush()
		default:
			cur.WriteByte(c)
			in = true
		}
	}
	flush()
	return words
}

// perlPairs joins Perl's "-D name=value" into "-Dname=value" (both forms
// are accepted by Configure and recorded either way).
func perlPairs(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if (args[i] == "-D" || args[i] == "-U" || args[i] == "-A") && i+1 < len(args) {
			out = append(out, args[i]+args[i+1])
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// auditConfigure compares the recipe's configure command with the one the
// installed software records.
func auditConfigure(in auditInput) []auditFinding {
	if in.recorded == nil {
		return nil
	}
	have := in.recorded(in.pkg.Name)
	if have == nil {
		return nil
	}
	_, want, ok := configureArgs(in.steps)
	if !ok {
		return []auditFinding{{Text: "the installed software records how it was configured; the recipe runs no configure command"}}
	}
	if in.pkg.Name == "perl" {
		have, want = perlPairs(have), perlPairs(want)
	}
	var onlyHave, onlyWant []string
	for _, h := range have {
		if !slices.Contains(want, h) {
			onlyHave = append(onlyHave, h)
		}
	}
	for _, w := range want {
		if !slices.Contains(have, w) {
			onlyWant = append(onlyWant, w)
		}
	}
	var out []auditFinding
	if len(onlyHave) > 0 {
		out = append(out, auditFinding{Text: "configured with " + strings.Join(onlyHave, " ") + ", the recipe without"})
	}
	if len(onlyWant) > 0 {
		out = append(out, auditFinding{Text: "the recipe configures with " + strings.Join(onlyWant, " ") + ", the installed one was not"})
	}
	return out
}

// recordedConfigure returns the configure arguments installed software
// records about itself: gcc (gcc -v), Python (CONFIG_ARGS), Perl
// (config_arg1…). nil for other software, or when it cannot be asked.
func recordedConfigure(name string) []string {
	run := func(cmd string, args ...string) string {
		out, err := exec.Command(cmd, args...).CombinedOutput()
		if err != nil {
			return ""
		}
		return string(out)
	}
	switch name {
	case "gcc":
		for _, line := range strings.Split(run("gcc", "-v"), "\n") {
			if rest, ok := strings.CutPrefix(line, "Configured with: "); ok {
				f := strings.Fields(rest)
				if len(f) > 0 {
					return f[1:] // after ../configure
				}
			}
		}
	case "python":
		s := strings.TrimSpace(run("python3", "-c", "import sysconfig; print(sysconfig.get_config_var('CONFIG_ARGS') or '')"))
		if s != "" {
			return shellWords(s)
		}
	case "perl":
		s := run("perl", "-MConfig", "-e", `print join("\0", map { $Config{"config_arg$_"} } 1..$Config{config_argc})`)
		if s != "" {
			return strings.Split(s, "\x00")
		}
	}
	return nil
}

// libStem is libfoo of /usr/lib/libfoo.so.1.2.
var libStemRE = regexp.MustCompile(`^(lib[^/]+?)\.so(\.[0-9.]+)?$`)

// auditStatic finds static libraries the system has that the recipe would
// not build (it disables them): an installed libtool .la records whether
// the static library was built (old_library); without one, libX.a next to
// the package's libX.so shows it was. (The other way round is not
// checked: whether a build without --disable-static makes one depends on
// the package's own default.)
func auditStatic(root string, pkg *sysstore.Package, all string) []auditFinding {
	disabled := strings.Contains(all, "--disable-static") || strings.Contains(all, "default_library=shared")
	if !disabled {
		return nil
	}
	seen := map[string]bool{}
	var has []string
	for _, e := range pkg.Entries {
		dir, base := filepath.Dir(e.Path), filepath.Base(e.Path)
		if !strings.HasPrefix(dir, "/usr/lib") || strings.Count(dir, "/") > 3 {
			continue
		}
		m := libStemRE.FindStringSubmatch(base)
		if m == nil || seen[dir+"/"+m[1]] {
			continue
		}
		seen[dir+"/"+m[1]] = true
		a := dir + "/" + m[1] + ".a"
		if strings.Contains(all, m[1]+".a") || strings.Contains(all, "*.a") || strings.Contains(all, "lib*.a") {
			continue // the steps handle it themselves (the books remove static libraries by name)
		}
		static := false
		la := filepath.Join(root, dir, m[1]+".la")
		if b, err := os.ReadFile(la); err == nil {
			static = strings.Contains(string(b), "old_library='"+m[1]+".a'")
		} else if _, err := os.Stat(filepath.Join(root, a)); err == nil {
			static = true
		}
		if static {
			has = append(has, a)
		}
	}
	if len(has) == 0 {
		return nil
	}
	return []auditFinding{{Text: "the system has " + strings.Join(has, ", ") + " (static); the recipe disables static libraries"}}
}

// auditLibDirs reads the library directory of the package's installed .pc
// and .la files: /usr/lib64 is where the recipe does not put libraries
// (system packages install into /usr/lib).
func auditLibDirs(root string, pkg *sysstore.Package, all string) []auditFinding {
	if strings.Contains(all, "lib64") {
		return nil
	}
	var in64 []string
	for _, e := range pkg.Entries {
		if e.Type != "f" {
			continue
		}
		var libdir string
		switch {
		case strings.HasSuffix(e.Path, ".pc"):
			b, err := os.ReadFile(filepath.Join(root, e.Path))
			if err != nil {
				continue
			}
			libdir = pcVars(string(b))["libdir"]
		case strings.HasSuffix(e.Path, ".la"):
			b, err := os.ReadFile(filepath.Join(root, e.Path))
			if err != nil {
				continue
			}
			if m := regexp.MustCompile(`(?m)^libdir='([^']*)'`).FindSubmatch(b); m != nil {
				libdir = string(m[1])
			}
		default:
			if strings.HasPrefix(e.Path, "/usr/lib64/") && libStemRE.MatchString(filepath.Base(e.Path)) {
				libdir = "/usr/lib64"
			}
		}
		if libdir == "/usr/lib64" {
			in64 = append(in64, e.Path)
		}
	}
	if len(in64) == 0 {
		return nil
	}
	return []auditFinding{{Note: true, Text: fmt.Sprintf("installed into /usr/lib64 (%s); the recipe installs into /usr/lib, so an upgrade moves it", in64[0])}}
}

var docDirRefRE = regexp.MustCompile(`/share/doc/([A-Za-z0-9_+.-]+?)-([0-9][A-Za-z0-9_.+-]*)`)

// auditDocDirs compares the versioned doc directories the steps name with
// the installed version.
func auditDocDirs(root string, pkg *sysstore.Package, all string) []auditFinding {
	var out []auditFinding
	seen := map[string]bool{}
	for _, m := range docDirRefRE.FindAllStringSubmatch(all, -1) {
		name, ver := m[1], strings.TrimRight(m[2], ".")
		if seen[name+"-"+ver] || ver == pkg.Version || strings.HasPrefix(pkg.Version, ver+"-") {
			continue
		}
		seen[name+"-"+ver] = true
		if _, err := os.Stat(filepath.Join(root, "usr/share/doc", name+"-"+pkg.Version)); err == nil {
			out = append(out, auditFinding{Text: fmt.Sprintf("the steps use the doc directory %s-%s; the installed one is %s-%s", name, ver, name, pkg.Version)})
		}
	}
	return out
}

// auditConfDirs: an autotools configure without --sysconfdir or
// --localstatedir puts configuration in /usr/etc and state in /usr/var;
// the package has files in /etc or /var.
func auditConfDirs(pkg *sysstore.Package, steps string) []auditFinding {
	cmd, args, ok := configureArgs(steps)
	if !ok || cmd == "sh Configure" || cmd == "./Configure" || cmd == "./config" {
		return nil
	}
	prefix := ""
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "--prefix="); ok {
			prefix = v
		}
	}
	if prefix != "/usr" {
		return nil
	}
	var out []auditFinding
	for _, c := range []struct{ opt, dir string }{{"--sysconfdir", "/etc/"}, {"--localstatedir", "/var/"}} {
		if strings.Contains(steps, c.opt) {
			continue
		}
		for _, e := range pkg.Entries {
			if e.Type != "d" && strings.HasPrefix(e.Path, c.dir) {
				out = append(out, auditFinding{Note: true, Text: fmt.Sprintf("the package has %s; configure without %s puts it in /usr%s unless the configure script picks %s itself for --prefix=/usr (glibc's does)", e.Path, c.opt, strings.TrimSuffix(c.dir, "/"), strings.TrimSuffix(c.dir, "/"))})
				break
			}
		}
	}
	return out
}

var installPathRE = regexp.MustCompile(`(?:^|[\s=>'"])(/(?:usr|etc|var)/[A-Za-z0-9_+.,@/-]*[A-Za-z0-9_+@-])`)

// auditInstallPaths lists the absolute paths the install steps name that
// the system does not have (what they remove, and paths with variables or
// patterns, left out).
func auditInstallPaths(root, install string) []string {
	var out []string
	seen := map[string]bool{}
	var cmd strings.Builder
	lines := strings.Split(install, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		cmd.WriteString(line)
		if strings.HasSuffix(strings.TrimSpace(line), "\\") {
			cmd.WriteString(" ")
			continue
		}
		c := strings.TrimSpace(cmd.String())
		cmd.Reset()
		f := strings.Fields(c)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		switch f[0] {
		case "rm", "rmdir", "unlink", "mv", "sed", "test", "[", "if", "for", "case", "grep":
			continue
		}
		for _, m := range installPathRE.FindAllStringSubmatchIndex(c, -1) {
			p := c[m[2]:m[3]]
			if m[3] < len(c) && strings.ContainsRune("$*{?[", rune(c[m[3]])) {
				continue // the path goes on with a variable or a pattern
			}
			if seen[p] || strings.ContainsAny(p, "$*{?[") {
				continue
			}
			seen[p] = true
			if _, err := os.Lstat(filepath.Join(root, p)); err != nil {
				out = append(out, p)
			}
		}
	}
	return out
}

// sysAudit runs the audit over system packages (all when none are named).
func (a app) sysAudit(names []string) error {
	s := a.sysStore()
	if len(names) == 0 {
		pkgs, err := s.List()
		if err != nil {
			return err
		}
		for _, p := range pkgs {
			names = append(names, p.Name)
		}
	}
	sort.Strings(names)
	bad, notes, noRecipe := 0, 0, 0
	var fromBook []string
	for _, n := range names {
		pkg, err := s.Load(n)
		if err != nil {
			return err
		}
		if pkg.Source == sysstore.SourceLocal {
			continue
		}
		rec, err := a.findRecipe(n)
		if err != nil {
			noRecipe++
			fmt.Printf("  %s %-24s %s\n", ui.Dim("-"), n, ui.Dim("no recipe"))
			continue
		}
		ov, err := build.LoadOverride(rec.BuildFile())
		if err != nil {
			return fmt.Errorf("%s: %w", n, err)
		}
		in := auditInput{root: s.Root, pkg: pkg, rec: rec, steps: ov.Pre + "\n" + ov.Steps + "\n" + ov.Post, install: ov.Install, recorded: recordedConfigure}
		if s.Root != "/" {
			in.recorded = nil // the software on this machine is not that root's
		}
		fs := auditPackage(in)
		how := map[string]string{"": "built", sysstore.SourceBuild: "built", sysstore.SourceRecords: "install records",
			sysstore.SourceArchive: "archive", sysstore.SourceBook: "book list"}[pkg.Source]
		if pkg.Source == sysstore.SourceBook {
			fromBook = append(fromBook, n)
		}
		mark, isBad := ui.Green("✓"), false
		for _, f := range fs {
			if !f.Note {
				isBad = true
			}
		}
		if isBad {
			mark = ui.Yellow("!")
			bad++
		}
		fmt.Printf("  %s %-24s %s\n", mark, n+" "+pkg.Version, ui.Dim("("+how+")"))
		for _, f := range fs {
			if f.Note {
				notes++
				fmt.Printf("      %s %s\n", ui.Dim("note:"), f.Text)
			} else {
				fmt.Printf("      %s\n", f.Text)
			}
		}
	}
	fmt.Printf("\n%d packages: %d whose recipe differs from what is installed, %d notes", len(names), bad, notes)
	if noRecipe > 0 {
		fmt.Printf(", %d without a recipe", noRecipe)
	}
	fmt.Println()
	if len(fromBook) > 0 {
		fmt.Printf("%d lists of files come from a book, not a build: only building shows everything their recipe\n"+
			"installs (lpm sys adopt NAME builds and compares, changing nothing)\n", len(fromBook))
	}
	if bad > 0 {
		return &cli.ExitError{Code: 1}
	}
	return nil
}
