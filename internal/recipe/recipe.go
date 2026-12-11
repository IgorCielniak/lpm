// Package recipe reads machine recipes: how this machine builds a package,
// kept so it can be rebuilt after its source tree is gone.
//
// A recipe is a directory <config>/recipes/NAME with
//
//	recipe.toml   where the source comes from and what is changed in it
//	build.toml    how it is built: an ordinary build override (system,
//	              steps, env, …; see `lpm help build`), copied into the
//	              tree as .lpm-build.toml
//	files/        files copied into the tree (relative paths kept)
//	*.patch       patches named in recipe.toml
//
// recipe.toml:
//
//	version = "5.4"
//	source  = "https://dl.suckless.org/tools/dmenu-5.4.tar.gz"  # an archive …
//	sha256  = "…"                                              # … and its hash
//	cache   = "/sources/dmenu-5.4.tar.gz"   # a local copy, used when its hash matches
//	git     = "https://github.com/htop-dev/htop.git"           # … or a git commit
//	commit  = "21bbc80…"                                       # (full hash)
//	upstream = "https://github.com/htop-dev/htop"  # with git: where new commits come from
//	track   = "main"           # the upstream branch `lpm upgrade` follows (needs upstream)
//	upgrade = "manual"         # tracked, but rebuilt only when named (long builds)
//	patches = ["local.patch", "/sources/unzip-6.0-consolidated_fixes-1.patch"]
//	files   = ["config.mak"]
//	installed = "/opt/dmenu (lpm opt)"      # where the running copy lives
//	notes   = """why the patches exist"""
//
//	[extra]   # more archives, unpacked next to the tree (../NAME from the steps)
//	spirv-headers = ["https://…/cb42dec.tar.gz", "sha256 hex", "/sources/spirv-headers.tar.gz"]
package recipe

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/config"
)

// Archive is a downloadable source archive.
type Archive struct {
	Name   string // the directory for extra archives
	URL    string
	SHA256 string
	Cache  string
}

type Recipe struct {
	Name, Dir   string
	Version     string
	Archive     Archive // when the source is an archive
	Git, Commit string  // when it is a git commit
	Upstream    string  // the repository new commits are fetched from (git recipes)
	Track       string  // the upstream branch lpm upgrade follows
	Upgrade     string  // "" (auto) or "manual": rebuilt by lpm upgrade --builds only when named
	Patches     []string
	Files       []string
	Extra       []Archive
	Installed   string
	Notes       string
}

var (
	nameRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
	sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)
	commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)
	branchRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)
)

// ValidName reports whether name can be a recipe.
func ValidName(name string) bool { return nameRE.MatchString(name) }

// Load reads the recipe NAME under root.
func Load(root, name string) (*Recipe, error) {
	if !ValidName(name) {
		return nil, fmt.Errorf("invalid recipe name %q", name)
	}
	dir := filepath.Join(root, name)
	b, err := os.ReadFile(filepath.Join(dir, "recipe.toml"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no recipe %s (%s/recipe.toml; lpm recipes lists them)", name, dir)
	}
	if err != nil {
		return nil, err
	}
	r, err := Parse(name, string(b))
	if err != nil {
		return nil, fmt.Errorf("%s/recipe.toml: %w", dir, err)
	}
	r.Dir = dir
	return r, nil
}

// Parse reads recipe.toml.
func Parse(name, src string) (*Recipe, error) {
	tabs, err := config.ParseTOML(src)
	if err != nil {
		return nil, err
	}
	r := &Recipe{Name: name}
	for t := range tabs {
		if t != "" && t != "extra" {
			return nil, fmt.Errorf("unknown table [%s]", t)
		}
	}
	strs := map[string]*string{"version": &r.Version, "source": &r.Archive.URL, "sha256": &r.Archive.SHA256,
		"cache": &r.Archive.Cache, "git": &r.Git, "commit": &r.Commit, "installed": &r.Installed, "notes": &r.Notes,
		"upstream": &r.Upstream, "track": &r.Track, "upgrade": &r.Upgrade}
	lists := map[string]*[]string{"patches": &r.Patches, "files": &r.Files}
	for k, v := range tabs[""] {
		if p, ok := strs[k]; ok {
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("%s: want a string", k)
			}
			*p = s
		} else if p, ok := lists[k]; ok {
			l, err := strList(v)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			*p = l
		} else {
			return nil, fmt.Errorf("unknown key %q", k)
		}
	}
	for k, v := range tabs["extra"] {
		l, err := strList(v)
		if err != nil || len(l) < 2 || len(l) > 3 || !ValidName(k) {
			return nil, fmt.Errorf("extra.%s: want [url, sha256] or [url, sha256, cache]", k)
		}
		a := Archive{Name: k, URL: l[0], SHA256: l[1]}
		if len(l) == 3 {
			a.Cache = l[2]
		}
		r.Extra = append(r.Extra, a)
	}
	sort.Slice(r.Extra, func(i, j int) bool { return r.Extra[i].Name < r.Extra[j].Name })
	r.Archive.Name = name
	switch {
	case r.Version == "":
		return nil, errors.New("no version")
	case r.Git != "" && (r.Archive.URL != "" || r.Archive.Cache != ""):
		return nil, errors.New("both git and an archive (source/cache)")
	case r.Git != "" && !commitRE.MatchString(r.Commit):
		return nil, errors.New("git needs commit = the full 40-character hash")
	case r.Git == "" && r.Archive.URL == "" && r.Archive.Cache == "":
		return nil, errors.New("no source: give source (and sha256) or git and commit")
	case (r.Upstream != "" || r.Track != "") && r.Git == "":
		return nil, errors.New("upstream and track are for git recipes")
	case r.Track != "" && r.Upstream == "":
		return nil, errors.New("track needs upstream = the repository to follow")
	case r.Track != "" && !branchRE.MatchString(r.Track):
		return nil, fmt.Errorf("track: %q is not a branch name", r.Track)
	case r.Upgrade != "" && r.Upgrade != "manual":
		return nil, fmt.Errorf("upgrade: %q (want \"manual\" or nothing)", r.Upgrade)
	}
	archives := r.Extra
	if r.Git == "" {
		archives = append([]Archive{r.Archive}, r.Extra...)
	}
	for _, a := range archives {
		if !sha256RE.MatchString(a.SHA256) {
			return nil, fmt.Errorf("%s: sha256 must be the archive's 64-character hex hash", a.Name)
		}
	}
	for _, f := range r.Files {
		if !filepath.IsLocal(f) {
			return nil, fmt.Errorf("files: %q is not a relative path", f)
		}
	}
	return r, nil
}

func strList(v any) ([]string, error) {
	l, ok := v.([]any)
	if !ok {
		return nil, errors.New("want a list of strings")
	}
	out := make([]string, 0, len(l))
	for _, x := range l {
		s, ok := x.(string)
		if !ok {
			return nil, errors.New("want a list of strings")
		}
		out = append(out, s)
	}
	return out, nil
}

// List returns the recipes under root, by name.
func List(root string) ([]*Recipe, []error) {
	ents, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, []error{err}
	}
	var out []*Recipe
	var errs []error
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		r, err := Load(root, e.Name())
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, r)
	}
	return out, errs
}

// PatchPath resolves a patch name (relative to the recipe, or absolute).
func (r *Recipe) PatchPath(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(r.Dir, p)
}

// BuildFile is the recipe's build override.
func (r *Recipe) BuildFile() string { return filepath.Join(r.Dir, "build.toml") }

// Check reports what is missing or does not match: patches, files, the
// build override, and archives whose cache is present but differs. Archives
// with no cache are not downloaded.
func (r *Recipe) Check() []string {
	var probs []string
	for _, p := range r.Patches {
		if _, err := os.Stat(r.PatchPath(p)); err != nil {
			probs = append(probs, "patch "+p+": missing")
		}
	}
	for _, f := range r.Files {
		if _, err := os.Stat(filepath.Join(r.Dir, "files", f)); err != nil {
			probs = append(probs, "file "+f+": missing in files/")
		}
	}
	if _, err := os.Stat(r.BuildFile()); err != nil {
		probs = append(probs, "build.toml: missing")
	}
	archives := r.Extra
	if r.Git == "" {
		archives = append([]Archive{r.Archive}, r.Extra...)
	}
	for _, a := range archives {
		if a.Cache == "" {
			if a.URL == "" && r.Git == "" {
				probs = append(probs, a.Name+": no source and no cache")
			}
			continue
		}
		if _, err := os.Stat(a.Cache); err != nil {
			if a.URL == "" {
				probs = append(probs, a.Name+": cache "+a.Cache+" missing and no source URL")
			}
			continue
		}
		if err := VerifySHA256(a.Cache, a.SHA256); err != nil {
			probs = append(probs, a.Name+": "+err.Error())
		}
	}
	return probs
}

// VerifySHA256 checks a file's hash.
func VerifySHA256(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != strings.ToLower(want) {
		return fmt.Errorf("%s: sha256 %s, the recipe says %s", path, got, want)
	}
	return nil
}

// Tracked reports whether lpm upgrade follows an upstream branch for r.
func (r *Recipe) Tracked() bool { return r.Git != "" && r.Track != "" }

// IsCommit reports whether s is a full commit hash.
func IsCommit(s string) bool { return commitRE.MatchString(s) }

// NextVersion names the build of commit next for a recipe whose version is
// old at commit prev: a version ending in "-" plus a prefix of prev (7 to 40
// characters) keeps its base and gets the same length of next; any other
// version becomes git-DATE-SHORT (date = the commit's, YYYYMMDD).
func NextVersion(old, prev, next, date string) string {
	if i := strings.LastIndexByte(old, '-'); i >= 0 {
		tail := old[i+1:]
		if len(tail) >= 7 && len(tail) <= 40 && strings.HasPrefix(prev, tail) && len(next) >= len(tail) {
			return old[:i+1] + next[:len(tail)]
		}
	}
	return "git-" + date + "-" + next[:8]
}

var (
	versionLine = regexp.MustCompile(`(?m)^version[ \t]*=[ \t]*"[^"\n]*"[ \t]*$`)
	commitLine  = regexp.MustCompile(`(?m)^commit[ \t]*=[ \t]*"[0-9a-f]{40}"[ \t]*$`)
)

// SetCommit points the recipe at another commit and version, editing only
// those two lines of recipe.toml (comments and notes stay). The previous file
// is kept as recipe.toml.prev.
func (r *Recipe) SetCommit(commit, version string) error {
	if r.Git == "" || !commitRE.MatchString(commit) {
		return fmt.Errorf("%s: not a git recipe or not a full commit hash", r.Name)
	}
	p := filepath.Join(r.Dir, "recipe.toml")
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	src := string(b)
	if len(versionLine.FindAllStringIndex(src, -1)) != 1 || len(commitLine.FindAllStringIndex(src, -1)) != 1 {
		return fmt.Errorf("%s: want exactly one version = \"…\" and one commit = \"…\" line to change", p)
	}
	src = versionLine.ReplaceAllLiteralString(src, `version = "`+version+`"`)
	src = commitLine.ReplaceAllLiteralString(src, `commit = "`+commit+`"`)
	nr, err := Parse(r.Name, src)
	if err != nil {
		return fmt.Errorf("%s after the change: %w", p, err)
	}
	if nr.Version != version || nr.Commit != commit {
		return fmt.Errorf("%s: the change did not take", p)
	}
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	if err := os.WriteFile(p+".prev", b, fi.Mode().Perm()); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(src), fi.Mode().Perm()); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	r.Version, r.Commit = version, commit
	return nil
}

// RestorePrev puts recipe.toml.prev back (after a failed upgrade build).
func (r *Recipe) RestorePrev() error {
	p := filepath.Join(r.Dir, "recipe.toml")
	return os.Rename(p+".prev", p)
}
