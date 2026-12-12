package build

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/config"
)

// TreeOverrideFile is the override a project may ship in its source tree.
const TreeOverrideFile = ".lpm-build.toml"

// An Override changes what Detect decides for one project. It comes from
// the project's .lpm-build.toml and from the user's own file (see
// UserOverridePath), the user's file winning field by field:
//
//	system = "cmake"          # force a build system (cargo, go, meson, cmake, …)
//	subdir = "src"            # build in this directory of the tree
//	deps = ["foo"]            # extra packages of the build store, any distribution
//	tools = ["perl"]          # extra tools (cc, cmake, ninja, meson, autotools, git, …)
//	pkgconfig = ["x11"]       # extra pkg-config modules
//	pre = "..."               # run before the build steps
//	steps = """..."""         # replaces the detected steps
//	post = """..."""          # run after them (still in the build directory)
//
//	package = "foo"           # lpm build --native: the package name (default: the repository's)
//	depends = ["xauth"]       # lpm build --native: runtime packages beyond the detected libraries
//
//	[distro-deps]             # extra packages by backend or flavor
//	deb = ["libfoo-dev"]
//	alpine = ["foo-dev"]
//
//	[env]                     # environment of the build
//	CFLAGS = "-O2"
type Override struct {
	System    string
	Subdir    string
	Deps      []string
	Tools     []string
	PkgConfig []string
	Pre       string
	Steps     string
	Post      string
	// Install: commands run as root in a private namespace over an overlay
	// of / after the build, for system recipes (target = "system"): what
	// they write there is the package. For instructions that install with
	// absolute paths and no DESTDIR (the LFS and BLFS books).
	Install    string
	DistroDeps map[string][]string
	Env        map[string]string
	Package    string   // native package name (lpm build --native)
	Depends    []string // native runtime dependencies (lpm build --native)
	Files      []string // the files read
}

// UserOverridePath is where the user keeps the override of the project key
// ("github:owner/repo", "git:https://host/x.git", "dir:/path"):
// <config>/builds/github/owner/repo.toml, …/git/host/x.toml,
// …/dir/<basename>.toml.
func UserOverridePath(configDir, key string) string {
	host, rest, _ := strings.Cut(key, ":")
	switch host {
	case "git":
		rest = strings.TrimSuffix(rest, ".git")
		if _, after, ok := strings.Cut(rest, "://"); ok {
			rest = after
		}
		if _, after, ok := strings.Cut(rest, "@"); ok && !strings.Contains(rest[:strings.Index(rest, "@")], "/") {
			rest = after // user@host:path
		}
		rest = strings.Replace(rest, ":", "/", 1)
	case "dir":
		rest = filepath.Base(strings.TrimRight(rest, "/"))
	}
	var parts []string
	for _, p := range strings.Split(rest, "/") {
		p = unsafeName.ReplaceAllString(p, "_")
		if p != "" && p != "." && p != ".." {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		parts = []string{"_"}
	}
	return filepath.Join(append([]string{configDir, "builds", unsafeName.ReplaceAllString(host, "_")}, parts...)...) + ".toml"
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._+-]`)

// LoadOverride reads the given override files (missing ones are skipped);
// later files win.
func LoadOverride(files ...string) (*Override, error) {
	o := &Override{DistroDeps: map[string][]string{}, Env: map[string]string{}}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := o.merge(string(b)); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		o.Files = append(o.Files, f)
	}
	return o, nil
}

func (o *Override) merge(src string) error {
	tabs, err := config.ParseTOML(src)
	if err != nil {
		return err
	}
	for t := range tabs {
		if t != "" && t != "env" && t != "distro-deps" {
			return fmt.Errorf("unknown table [%s]", t)
		}
	}
	str := func(k string, dst *string) error {
		if v, ok := tabs[""][k]; ok {
			s, ok := v.(string)
			if !ok {
				return fmt.Errorf("%s: want a string", k)
			}
			*dst = s
		}
		return nil
	}
	list := func(v any, k string) ([]string, error) {
		l, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("%s: want a list of strings", k)
		}
		var out []string
		for _, x := range l {
			s, ok := x.(string)
			if !ok {
				return nil, fmt.Errorf("%s: want a list of strings", k)
			}
			out = append(out, s)
		}
		return out, nil
	}
	for k, v := range tabs[""] {
		switch k {
		case "system", "subdir", "pre", "steps", "post", "package", "install":
		case "deps", "tools", "pkgconfig", "depends":
			l, err := list(v, k)
			if err != nil {
				return err
			}
			switch k {
			case "deps":
				o.Deps = l
			case "tools":
				o.Tools = l
			case "pkgconfig":
				o.PkgConfig = l
			case "depends":
				o.Depends = l
			}
		default:
			return fmt.Errorf("unknown key %q", k)
		}
	}
	for _, f := range []struct {
		k string
		p *string
	}{{"system", &o.System}, {"subdir", &o.Subdir}, {"pre", &o.Pre}, {"steps", &o.Steps}, {"post", &o.Post}, {"package", &o.Package}, {"install", &o.Install}} {
		if err := str(f.k, f.p); err != nil {
			return err
		}
	}
	for k, v := range tabs["distro-deps"] {
		l, err := list(v, "distro-deps."+k)
		if err != nil {
			return err
		}
		o.DistroDeps[k] = l
	}
	for k, v := range tabs["env"] {
		s, ok := v.(string)
		if !ok {
			return fmt.Errorf("env.%s: want a string", k)
		}
		if !envName.MatchString(k) {
			return fmt.Errorf("env: bad variable name %q", k)
		}
		o.Env[k] = s
	}
	if o.Subdir != "" && !filepath.IsLocal(o.Subdir) {
		return fmt.Errorf("subdir %q is not inside the source tree", o.Subdir)
	}
	return nil
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Empty reports whether the override changes nothing.
func (o *Override) Empty() bool { return len(o.Files) == 0 }

// Plan detects how to build dir (its Subdir) and applies the override.
func (o *Override) Plan(dir string) (*Plan, error) {
	if o.Subdir != "" {
		dir = filepath.Join(dir, o.Subdir)
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return nil, fmt.Errorf("subdir %s: not a directory of the source tree", o.Subdir)
		}
	}
	p, err := DetectAs(dir, o.System)
	if err != nil {
		if o.Steps == "" || o.System != "" {
			return nil, err
		}
		p = &Plan{System: "custom", Language: guessLanguage(dir), Tools: []string{"cc", "make", "pkgconf"},
			PkgConfig: scanPkgConfig(dir)}
	}
	if o.Steps != "" {
		p.Steps = o.Steps
		if p.System != "custom" {
			p.System += " (custom steps)"
		}
	}
	if o.Pre != "" {
		p.Steps = o.Pre + "\n" + p.Steps
	}
	if o.Post != "" {
		p.Steps += "\n" + o.Post
	}
	p.Tools = uniq(append(p.Tools, o.Tools...))
	p.PkgConfig = uniq(append(p.PkgConfig, o.PkgConfig...))
	return p, nil
}

// DepsFor returns the extra packages for a store of the given backend and
// flavor.
func (o *Override) DepsFor(backend, flavor string) []string {
	out := append([]string{}, o.Deps...)
	out = append(out, o.DistroDeps[backend]...)
	if flavor != "" && flavor != backend {
		out = append(out, o.DistroDeps[flavor]...)
	}
	return uniq(out)
}

// Environ returns the override's environment as KEY=VALUE, sorted.
func (o *Override) Environ() []string {
	var out []string
	for k, v := range o.Env {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}
