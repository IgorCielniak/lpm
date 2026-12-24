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
//	program = "claude"   # the source is a ready-to-run program: lpm install (as a user)
//	                     # exports it as this command, with no build (lpm build still builds)
//	notes   = """why the patches exist"""
//
//	[extra]   # more archives, unpacked next to the tree (../NAME from the steps)
//	spirv-headers = ["https://…/cb42dec.tar.gz", "sha256 hex", "/sources/spirv-headers.tar.gz"]
//
//	[arch]    # the source on other architectures (prebuilt releases): replaces
//	          # source, sha256 and cache there; lpm's names (x86_64, aarch64, armv7, …)
//	aarch64 = ["https://…/2.1.357/linux-arm64/claude", "sha256 hex"]  # [url, sha256] or [url, sha256, cache]
package recipe

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/arch"
	"github.com/IgorCielniak/lpm/internal/config"
)

// Archive is a downloadable source archive.
type Archive struct {
	Name   string // the directory for extra archives
	URL    string
	SHA256 string
	Cache  string
	// Checksums: how a new release of an extra archive is verified (its own
	// gentoo:/fedora:/… or URL, as the recipe's checksums); an extra archive
	// whose URL has the recipe's version moves with it only when it has one
	Checksums string
}

type Recipe struct {
	Name, Dir   string
	Version     string
	Archive     Archive // when the source is an archive
	Git, Commit string  // when it is a git commit
	Upstream    string  // git recipes: the repository new commits are fetched from; archive recipes: where releases are published (ReleaseSource)
	Track       string  // the upstream branch lpm upgrade follows
	Upgrade     string  // "" (auto) or "manual": rebuilt by lpm upgrade --builds only when named
	// Target: "" builds into /opt/NAME/VERSION; "system" installs into /usr,
	// /etc and /var as a system package (lpm sys), PREFIX=/usr
	Target string
	// Follows: the recipe's version is the installed version of another
	// package (a system package or /opt build of that name, or
	// pkg-config:MODULE): lpm upgrade moves it when that one changes, after
	// it (introspection data built for a library: harfbuzz-gir follows harfbuzz)
	Follows string
	// lpm recipes bump: how a new release is verified ({version} in the URLs)
	Checksums  string // URL of a checksum list (sha256/sha512 lines naming the source file), or gentoo:CAT/PN, fedora:PKG, blfs:ID
	Signature  string // URL of a detached OpenPGP signature over Checksums (or over the source)
	SigningKey string // fingerprint of the key that must have made Signature
	// SigningKeyURL: where the project publishes that key (fetched instead of
	// keys.openpgp.org, whose copy can lack renewed signatures); the
	// fingerprint stays what is trusted
	SigningKeyURL string
	// SignaturePolicy "sha1-bindings": the signing key's own binding
	// signatures use SHA-1 (keys from before ~2016: Rust's); accept SHA-1
	// there, where only second pre-image resistance matters, and nowhere
	// else (sqv refuses it by default since 2023)
	SignaturePolicy string
	Patches         []string
	Files           []string
	Depends         []string // recipes built before this one by lpm upgrade --builds
	Verified        string   // how the release was checked when lpm recipes bump moved the recipe to it
	Extra           []Archive
	// Arches: [arch], the source on other architectures (Name is lpm's
	// architecture name); the release is the same, checked the same way
	Arches []Archive
	// Program: the source is a ready-to-run program, exported as this command
	// by lpm install (no build)
	Program   string
	Installed string
	Notes     string
}

var (
	nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
	// the [arch] table's header, and any table header
	archTableRE = regexp.MustCompile(`(?m)^\[arch\][ \t]*(#.*)?$`)
	tableRE     = regexp.MustCompile(`(?m)^\[`)
	sha256RE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	commitRE    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	branchRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)
	// a Gentoo package: checksums = "gentoo:CATEGORY/PACKAGE"
	gentooAtomRE = regexp.MustCompile(`^gentoo:[A-Za-z0-9][A-Za-z0-9+_.-]*/[A-Za-z0-9][A-Za-z0-9+_.-]*$`)
	// checksums = "fedora:PACKAGE" (Fedora's dist-git sources) or "blfs:ID" (the BLFS book's MD5)
	fedoraPkgRE       = regexp.MustCompile(`^fedora:[A-Za-z0-9][A-Za-z0-9+_.-]*$`)
	archPkgRE         = regexp.MustCompile(`^arch:[a-z0-9@_+][a-z0-9@._+-]*$`)
	kernelOrgRE       = regexp.MustCompile(`^kernel\.org:linux$`)
	blfsIDRE          = regexp.MustCompile(`^blfs:[A-Za-z0-9._+-]+$|^lfs:[a-z0-9._+-]+$`)
	distroChecksumsRE = regexp.MustCompile(`^(gentoo|fedora|arch|kernel\.org|blfs|lfs):`)
	// an OpenPGP v4 fingerprint (spaces allowed, as gpg prints it; removed by Fingerprint)
	fingerprintRE = regexp.MustCompile(`^([0-9A-Fa-f][ \t]*){40}$`)
	// where an archive recipe's releases are published
	releaseRE = regexp.MustCompile(`^((github|codeberg):[A-Za-z0-9._-]+/[A-Za-z0-9._-]+|gitlab:[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+|blfs:[A-Za-z0-9._+-]+|lfs:[a-z0-9._+-]+|golang:|crates:[A-Za-z0-9_-]+|version:https?://[^ ]+|mozilla:(firefox|firefox-esr|firefox-beta|firefox-devedition|firefox-nightly)|gentoo:[A-Za-z0-9][A-Za-z0-9+_.-]*/[A-Za-z0-9][A-Za-z0-9+_.-]*)$`)
	// archive and release download URLs on the forges lpm can ask for releases
	forgeURLRE = regexp.MustCompile(`^https://(github\.com|gitlab\.com|codeberg\.org)/([A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)+?)/(?:-/)?(?:archive|releases)/`)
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
		if t != "" && t != "extra" && t != "arch" {
			return nil, fmt.Errorf("unknown table [%s]", t)
		}
	}
	strs := map[string]*string{"version": &r.Version, "source": &r.Archive.URL, "sha256": &r.Archive.SHA256,
		"cache": &r.Archive.Cache, "git": &r.Git, "commit": &r.Commit, "installed": &r.Installed, "notes": &r.Notes,
		"upstream": &r.Upstream, "track": &r.Track, "upgrade": &r.Upgrade, "target": &r.Target, "follows": &r.Follows,
		"checksums": &r.Checksums, "signature": &r.Signature, "signing_key": &r.SigningKey, "signing_key_url": &r.SigningKeyURL, "signature_policy": &r.SignaturePolicy, "verified": &r.Verified, "program": &r.Program}
	lists := map[string]*[]string{"patches": &r.Patches, "files": &r.Files, "depends": &r.Depends}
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
		if err != nil || len(l) < 2 || len(l) > 4 || !ValidName(k) {
			return nil, fmt.Errorf("extra.%s: want [url, sha256], [url, sha256, cache] or [url, sha256, cache, checksums]", k)
		}
		a := Archive{Name: k, URL: l[0], SHA256: l[1]}
		if len(l) >= 3 {
			a.Cache = l[2]
		}
		if len(l) == 4 {
			a.Checksums = l[3]
			if c := (&Recipe{Checksums: a.Checksums}); strings.Contains(a.Checksums, ":") && !strings.Contains(a.Checksums, "://") {
				if kind, _ := c.DistroChecksums(); kind == "" {
					return nil, fmt.Errorf("extra.%s: checksums %q (want gentoo:, fedora:, arch:, blfs:, lfs: or a URL)", k, a.Checksums)
				}
			}
		}
		r.Extra = append(r.Extra, a)
	}
	sort.Slice(r.Extra, func(i, j int) bool { return r.Extra[i].Name < r.Extra[j].Name })
	for k, v := range tabs["arch"] {
		l, err := strList(v)
		if err != nil || len(l) < 2 || len(l) > 3 {
			return nil, fmt.Errorf("arch.%s: want [url, sha256] or [url, sha256, cache]", k)
		}
		if a := arch.Parse(k); a == arch.Unknown || string(a) != k {
			return nil, fmt.Errorf("arch.%s: not an architecture name of lpm (x86_64, aarch64, armv7, armv6, i686, riscv64)", k)
		}
		a := Archive{Name: k, URL: l[0], SHA256: l[1]}
		if len(l) == 3 {
			a.Cache = l[2]
		}
		if a.URL == "" && a.Cache == "" {
			return nil, fmt.Errorf("arch.%s: no source", k)
		}
		r.Arches = append(r.Arches, a)
	}
	sort.Slice(r.Arches, func(i, j int) bool { return r.Arches[i].Name < r.Arches[j].Name })
	r.Archive.Name = name
	switch {
	case r.Version == "":
		return nil, errors.New("no version")
	case r.Git != "" && (r.Archive.URL != "" || r.Archive.Cache != ""):
		return nil, errors.New("both git and an archive (source/cache)")
	case r.Git != "" && !commitRE.MatchString(r.Commit):
		return nil, errors.New("git needs commit = the full 40-character hash")
	case r.Git != "" && len(r.Arches) > 0:
		return nil, errors.New("[arch] is for archive recipes")
	case r.Program != "" && r.Git != "":
		return nil, errors.New("program is for archive recipes (a prebuilt release)")
	case r.Program != "" && !nameRE.MatchString(r.Program):
		return nil, fmt.Errorf("program: %q is not a command name", r.Program)
	case r.Git == "" && r.Archive.URL == "" && r.Archive.Cache == "":
		return nil, errors.New("no source: give source (and sha256) or git and commit")
	case r.Track != "" && r.Git == "":
		return nil, errors.New("track is for git recipes")
	case r.Upstream != "" && r.Git == "" && !releaseRE.MatchString(r.Upstream):
		return nil, fmt.Errorf("upstream: %q; for an archive recipe give where releases are published: github:OWNER/REPO, gitlab:GROUP/PROJECT, codeberg:OWNER/REPO, blfs:ID, lfs:ID, gentoo:CATEGORY/PACKAGE, golang:, crates:NAME, version:URL (a plain-text latest-version file) or mozilla:firefox (-esr, -beta, -devedition, -nightly)", r.Upstream)
	case r.Track != "" && r.Upstream == "":
		return nil, errors.New("track needs upstream = the repository to follow")
	case r.Track != "" && !branchRE.MatchString(r.Track):
		return nil, fmt.Errorf("track: %q is not a branch name", r.Track)
	case r.Upgrade != "" && r.Upgrade != "manual":
		return nil, fmt.Errorf("upgrade: %q (want \"manual\" or nothing)", r.Upgrade)
	case r.Follows != "" && !followsRE.MatchString(r.Follows):
		return nil, fmt.Errorf("follows: %q (want a package name, or pkg-config:MODULE)", r.Follows)
	case r.Follows != "" && r.Git != "":
		return nil, errors.New("follows is for archive recipes (a release of the followed package's version)")
	case r.Target != "" && r.Target != "system":
		return nil, fmt.Errorf("target: %q (want \"system\", or nothing for /opt)", r.Target)
	case (r.Checksums != "" || r.Signature != "" || r.SigningKey != "") && r.Git != "":
		return nil, errors.New("checksums, signature and signing_key are for archive recipes")
	case strings.HasPrefix(r.Checksums, "gentoo:") && !gentooAtomRE.MatchString(r.Checksums):
		return nil, fmt.Errorf("checksums: %q (want gentoo:CATEGORY/PACKAGE, e.g. gentoo:media-video/mpv)", r.Checksums)
	case strings.HasPrefix(r.Checksums, "fedora:") && !fedoraPkgRE.MatchString(r.Checksums):
		return nil, fmt.Errorf("checksums: %q (want fedora:PACKAGE, Fedora's package name, e.g. fedora:bluez)", r.Checksums)
	case strings.HasPrefix(r.Checksums, "kernel.org:") && !kernelOrgRE.MatchString(r.Checksums):
		return nil, fmt.Errorf("checksums: %q (want kernel.org:linux, the signed sha256sums.asc of the release's series)", r.Checksums)
	case strings.HasPrefix(r.Checksums, "arch:") && !archPkgRE.MatchString(r.Checksums):
		return nil, fmt.Errorf("checksums: %q (want arch:PACKAGE, Arch Linux's package name, e.g. arch:libx11)", r.Checksums)
	case (strings.HasPrefix(r.Checksums, "blfs:") || strings.HasPrefix(r.Checksums, "lfs:")) && !blfsIDRE.MatchString(r.Checksums):
		return nil, fmt.Errorf("checksums: %q (want blfs:ID or lfs:ID, the book's package id, e.g. blfs:bluez, lfs:gzip)", r.Checksums)
	case r.Signature != "" && distroChecksumsRE.MatchString(r.Checksums):
		return nil, errors.New("checksums = gentoo:/fedora:/arch:/blfs:… are checked against the distribution's list: no signature/signing_key with them")
	case r.Signature != "" && !fingerprintRE.MatchString(r.SigningKey):
		return nil, errors.New("signature needs signing_key = the signer's full fingerprint (40 hex digits)")
	case r.SignaturePolicy != "" && (r.SignaturePolicy != "sha1-bindings" || r.Signature == ""):
		return nil, fmt.Errorf("signature_policy: %q (want \"sha1-bindings\", with signature)", r.SignaturePolicy)
	case r.SigningKeyURL != "" && r.SigningKey == "":
		// the key's transport does not matter: the signer must be this fingerprint
		return nil, errors.New("signing_key_url needs signing_key = the key's fingerprint")
	case r.SigningKey != "" && r.Signature == "":
		return nil, errors.New("signing_key needs signature = the URL of the detached signature")
	}
	archives := r.Extra
	if r.Git == "" {
		archives = append([]Archive{r.Archive}, r.Extra...)
	}
	for _, a := range r.Arches {
		a.Name = "arch." + a.Name
		archives = append(archives, a)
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
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") { // .git when the recipes are a repository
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
	for _, a := range r.Arches {
		a.Name = "arch." + a.Name
		archives = append(archives, a)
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

// ForArch is the source archive on architecture a (lpm's name): its [arch]
// entry, else source, sha256 and cache.
func (r *Recipe) ForArch(a string) Archive {
	for _, x := range r.Arches {
		if x.Name == a {
			return Archive{Name: r.Archive.Name, URL: x.URL, SHA256: x.SHA256, Cache: x.Cache}
		}
	}
	return r.Archive
}

// HostArchive is the source archive on this machine (ForArch of its architecture).
func (r *Recipe) HostArchive() Archive { return r.ForArch(string(arch.Host())) }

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

// ReleaseSource is where lpm upgrade looks for new releases of an archive
// recipe: upstream when set, else the forge project its source URL comes from
// (github:O/R, gitlab:G/P, codeberg:O/R), else "". Git recipes: "".
func (r *Recipe) ReleaseSource() string {
	if r.Git != "" {
		return ""
	}
	if r.Upstream != "" {
		return r.Upstream
	}
	m := forgeURLRE.FindStringSubmatch(r.Archive.URL)
	if m == nil {
		return ""
	}
	host := map[string]string{"github.com": "github", "gitlab.com": "gitlab", "codeberg.org": "codeberg"}[m[1]]
	if host != "gitlab" && strings.Count(m[2], "/") != 1 {
		return ""
	}
	return host + ":" + m[2]
}

// ReleaseVersion turns a release tag into a version: without a leading
// project name ("bluez-5.87") and "v"; "" when what is left does not start
// with a digit (not a version tag).
func ReleaseVersion(tag, project string) string {
	v := tag
	if project != "" && len(v) > len(project) && strings.EqualFold(v[:len(project)], project) {
		if c := v[len(project)]; c == '-' || c == '_' {
			v = v[len(project)+1:]
		}
	}
	v = strings.TrimPrefix(strings.TrimPrefix(v, "v"), "V")
	if v == "" || v[0] < '0' || v[0] > '9' {
		return ""
	}
	return v
}

// Tracked reports whether lpm upgrade follows an upstream branch for r.
func (r *Recipe) Tracked() bool { return r.Git != "" && r.Track != "" }

// IsCommit reports whether s is a full commit hash.
func IsCommit(s string) bool { return commitRE.MatchString(s) }

// NextVersion names the build of commit next for a recipe whose version is
// old at commit prev: a version ending in "-" plus a prefix of prev (7 to 40
// characters) keeps its base and gets the same length of next; any other
// version becomes git-DATE-SHORT (date = the commit's, YYYYMMDD).
// SourceVersion splits Version into the release its source archive is and a
// local suffix: pipewire "1.6.12-bt" builds pipewire-1.6.12.tar.bz2, so the
// release is "1.6.12" and "-bt" stays on upgrades (1.6.13-bt). A version the
// source URL contains whole has no suffix; a shortened one must appear in the
// URL's file name (or be a whole directory of it) and still look like a
// version (a dot in it).
func (r *Recipe) SourceVersion() (release, local string) {
	if strings.Contains(r.Archive.URL, r.Version) {
		return r.Version, ""
	}
	base := path.Base(r.Archive.URL)
	for v := r.Version; ; {
		i := strings.LastIndexByte(v, '-')
		if i <= 0 {
			return r.Version, ""
		}
		v = v[:i]
		if strings.Contains(v, ".") && (strings.Contains(base, v) || strings.Contains(r.Archive.URL, "/"+v+"/")) {
			return v, r.Version[len(v):] // in the file name, or a directory of its own (…/2.1.346/linux-x64/claude)
		}
	}
}

func NextVersion(old, prev, next, date string) string {
	if i := strings.LastIndexByte(old, '-'); i >= 0 {
		tail := old[i+1:]
		if len(tail) >= 7 && len(tail) <= 40 && strings.HasPrefix(prev, tail) && len(next) >= len(tail) {
			return old[:i+1] + next[:len(tail)]
		}
	}
	return "git-" + date + "-" + next[:8]
}

// followsRE: a package name, or pkg-config:MODULE.
var followsRE = regexp.MustCompile(`^(pkg-config:[A-Za-z0-9+._-]+|[a-z0-9][a-z0-9+._-]*)$`)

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
	os.Remove(filepath.Join(r.Dir, "build.toml.prev")) // RestorePrev: only recipe.toml changes here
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
	prev := r.Version
	r.Version, r.Commit = version, commit
	r.changed(fmt.Sprintf("%s → %s (commit %s)", prev, version, commit))
	return nil
}

// Fingerprint is SigningKey without spaces, in upper case.
func (r *Recipe) Fingerprint() string {
	return strings.ToUpper(strings.Join(strings.Fields(r.SigningKey), ""))
}

// GentooAtom is the CATEGORY/PACKAGE of checksums = "gentoo:…", or "".
func (r *Recipe) GentooAtom() string {
	if a, ok := strings.CutPrefix(r.Checksums, "gentoo:"); ok {
		return a
	}
	return ""
}

// DistroChecksums splits checksums = "gentoo:CAT/PN" | "fedora:PKG" | "blfs:ID"
// into the distribution and its package ("", "" for a checksum list URL).
func (r *Recipe) DistroChecksums() (kind, id string) {
	if !distroChecksumsRE.MatchString(r.Checksums) {
		return "", ""
	}
	kind, id, _ = strings.Cut(r.Checksums, ":")
	return kind, id
}

// ValidArchName reports whether n can name an Arch Linux package.
func ValidArchName(n string) bool { return archPkgRE.MatchString("arch:" + n) }

// ReleaseURL fills {version} in a URL template (checksums, signature), and
// {series}: its major.minor (GNOME's directories: /sources/gtk/4.24/).
func ReleaseURL(tmpl, version string) string {
	s := strings.ReplaceAll(tmpl, "{version}", version)
	if mm := majorMinor(version); mm != "" {
		s = strings.ReplaceAll(s, "{series}", mm)
	}
	return s
}

var (
	sourceLine = regexp.MustCompile(`(?m)^source[ \t]*=[ \t]*"[^"\n]*"[ \t]*$`)
	sha256Line = regexp.MustCompile(`(?m)^sha256[ \t]*=[ \t]*"[0-9a-fA-F]*"[ \t]*$`)
	// verifiedLine matches a one-line basic string (escapes included)
	verifiedLine = regexp.MustCompile(`(?m)^verified[ \t]*=[ \t]*"(?:[^"\\\n]|\\.)*"[ \t]*$`)
	cacheLine    = regexp.MustCompile(`(?m)^cache[ \t]*=[ \t]*"[^"\n]*"[ \t]*$`)
)

// SetRelease points an archive recipe at another release: version, source,
// sha256 and (if the recipe has one) cache, editing only those lines of
// recipe.toml (comments and notes stay). The previous file is kept as
// recipe.toml.prev.
func (r *Recipe) SetRelease(version, source, sha256, cache, verified string) error {
	return r.SetReleaseExtras(version, source, sha256, cache, verified, nil)
}

// SetReleaseExtras is SetRelease that also moves extra archives (by name: the
// new URL, sha256 and cache; their checksums stay), in the same change.
func (r *Recipe) SetReleaseExtras(version, source, sha256, cache, verified string, extras []Archive) error {
	return r.SetReleaseAll(version, source, sha256, cache, verified, extras, nil)
}

// SetReleaseAll is SetReleaseExtras that also moves the sources of other
// architectures ([arch] entries, by name: the new URL, sha256 and cache).
func (r *Recipe) SetReleaseAll(version, source, sha256, cache, verified string, extras, arches []Archive) error {
	if r.Git != "" {
		return fmt.Errorf("%s: a git recipe (lpm upgrade --builds follows its branch)", r.Name)
	}
	p := filepath.Join(r.Dir, "recipe.toml")
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	src := string(b)
	one := func(re *regexp.Regexp, key, line string) error {
		if n := len(re.FindAllStringIndex(src, -1)); n != 1 {
			return fmt.Errorf("%s: want exactly one %s = \"…\" line to change (found %d)", p, key, n)
		}
		src = re.ReplaceAllLiteralString(src, line)
		return nil
	}
	if err := one(versionLine, "version", `version = "`+version+`"`); err != nil {
		return err
	}
	if err := one(sourceLine, "source", `source = "`+source+`"`); err != nil {
		return err
	}
	if err := one(sha256Line, "sha256", `sha256 = "`+sha256+`"`); err != nil {
		return err
	}
	if r.Archive.Cache != "" {
		if err := one(cacheLine, "cache", `cache = "`+cache+`"`); err != nil {
			return err
		}
	}
	for _, x := range extras {
		re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(x.Name) + `[ \t]*=[ \t]*\[[^\]\n]*\][ \t]*$`)
		vals := []string{tomlString(x.URL), tomlString(x.SHA256), tomlString(x.Cache)}
		if x.Checksums != "" {
			vals = append(vals, tomlString(x.Checksums))
		}
		if err := one(re, "extra."+x.Name, x.Name+" = ["+strings.Join(vals, ", ")+"]"); err != nil {
			return err
		}
	}
	if len(arches) > 0 {
		hdr := archTableRE.FindStringIndex(src)
		if hdr == nil {
			return fmt.Errorf("%s: no [arch] table", p)
		}
		end := len(src)
		if next := tableRE.FindStringIndex(src[hdr[1]:]); next != nil {
			end = hdr[1] + next[0]
		}
		tab := src[hdr[1]:end]
		for _, x := range arches {
			re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(x.Name) + `[ \t]*=[ \t]*\[[^\]\n]*\][ \t]*$`)
			if n := len(re.FindAllStringIndex(tab, -1)); n != 1 {
				return fmt.Errorf("%s: want exactly one %s = [\u2026] line in [arch] to change (found %d)", p, x.Name, n)
			}
			vals := []string{tomlString(x.URL), tomlString(x.SHA256)}
			if x.Cache != "" {
				vals = append(vals, tomlString(x.Cache))
			}
			tab = re.ReplaceAllLiteralString(tab, x.Name+" = ["+strings.Join(vals, ", ")+"]")
		}
		src = src[:hdr[1]] + tab + src[end:]
	}
	// verified: replaced, or added after sha256 (how lpm checked this release)
	vline := "verified = " + tomlString(verified)
	switch n := len(verifiedLine.FindAllStringIndex(src, -1)); {
	case verified == "":
		src = regexp.MustCompile(verifiedLine.String()+`\n?`).ReplaceAllLiteralString(src, "")
	case n == 1:
		src = verifiedLine.ReplaceAllLiteralString(src, vline)
	case n == 0:
		loc := sha256Line.FindStringIndex(src)
		src = src[:loc[1]] + "\n" + vline + src[loc[1]:]
	default:
		return fmt.Errorf("%s: more than one verified = line", p)
	}
	nr, err := Parse(r.Name, src)
	if err != nil {
		return fmt.Errorf("%s after the change: %w", p, err)
	}
	if nr.Version != version || nr.Archive.URL != source || nr.Archive.SHA256 != sha256 || nr.Verified != verified {
		return fmt.Errorf("%s: the change did not take", p)
	}
	for _, x := range arches {
		if got := nr.ForArch(x.Name); got.URL != x.URL || got.SHA256 != x.SHA256 {
			return fmt.Errorf("%s: the change of arch.%s did not take", p, x.Name)
		}
	}
	// build.toml: versioned doc directories (the books' --docdir=/usr/share/doc/NAME-VERSION)
	oldRel, _ := r.SourceVersion()
	newRel, _ := (&Recipe{Version: version, Archive: Archive{URL: source}}).SourceVersion()
	bp := filepath.Join(r.Dir, "build.toml")
	os.Remove(bp + ".prev") // RestorePrev puts back only what this change replaced
	var bnew string
	bold, berr := os.ReadFile(bp)
	if berr == nil {
		bnew = SwapDocVersion(string(bold), oldRel, newRel)
	}
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	if err := os.WriteFile(p+".prev", b, fi.Mode().Perm()); err != nil {
		return err
	}
	if berr == nil && bnew != string(bold) {
		if err := writeFileAtomic(bp, []byte(bnew), bp+".prev", bold); err != nil {
			return err
		}
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(src), fi.Mode().Perm()); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	prev := r.Version
	r.Version, r.Archive.URL, r.Archive.SHA256, r.Verified = version, source, sha256, verified
	if r.Archive.Cache != "" {
		r.Archive.Cache = cache
	}
	r.Arches = nr.Arches
	what := prev + " → " + version
	if verified != "" {
		what += "\n\nverified: " + verified
	}
	r.changed(what)
	return nil
}

// docDirRE matches a doc directory named NAME-VERSION in build steps.
var docDirRE = regexp.MustCompile(`/share/doc/[A-Za-z0-9_+.-]+`)

// SwapDocVersion moves the versioned doc directories in build steps
// (/usr/share/doc/pcre2-10.47, $PREFIX/share/doc/tcl-8.6.18) from release
// old to next; nothing else in the steps changes.
func SwapDocVersion(steps, old, next string) string {
	if old == "" || old == next {
		return steps
	}
	return docDirRE.ReplaceAllStringFunc(steps, func(d string) string {
		if strings.HasSuffix(d, "-"+old) {
			return strings.TrimSuffix(d, old) + next
		}
		return d
	})
}

// writeFileAtomic replaces p with b (same mode), keeping old as prev.
func writeFileAtomic(p string, b []byte, prev string, old []byte) error {
	fi, err := os.Stat(p)
	if err != nil {
		return err
	}
	if err := os.WriteFile(prev, old, fi.Mode().Perm()); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, fi.Mode().Perm()); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// RestorePrev puts recipe.toml.prev back (after a failed upgrade build), and
// build.toml.prev when the change moved doc directories in build.toml.
func (r *Recipe) RestorePrev() error {
	p := filepath.Join(r.Dir, "recipe.toml")
	if err := os.Rename(p+".prev", p); err != nil {
		return err
	}
	bp := filepath.Join(r.Dir, "build.toml")
	if _, err := os.Stat(bp + ".prev"); err == nil {
		if err := os.Rename(bp+".prev", bp); err != nil {
			return err
		}
	}
	r.changed("back to the previous version (the build of the new one failed)")
	return nil
}

// tomlString quotes s as a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, c := range s {
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteRune(c)
		case c == '\n':
			b.WriteString(`\n`)
		case c == '\t':
			b.WriteString(`\t`)
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, c)
		default:
			b.WriteRune(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// AddKeys adds top-level string keys to recipe.toml after the sha256 line
// (lpm recipes audit); a key the recipe already has is an error. The result
// must still parse.
func (r *Recipe) AddKeys(kv [][2]string) error {
	p := filepath.Join(r.Dir, "recipe.toml")
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	src := string(b)
	loc := sha256Line.FindStringIndex(src)
	if loc == nil {
		return fmt.Errorf("%s: no sha256 = line to add after", p)
	}
	var add strings.Builder
	for _, x := range kv {
		if regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(x[0]) + `[ \t]*=`).MatchString(src) {
			return fmt.Errorf("%s already has %s", p, x[0])
		}
		add.WriteString("\n" + x[0] + " = " + tomlString(x[1]))
	}
	src = src[:loc[1]] + add.String() + src[loc[1]:]
	if _, err := Parse(r.Name, src); err != nil {
		return fmt.Errorf("%s after the change: %w", p, err)
	}
	fi, err := os.Stat(p)
	if err != nil {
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
	var keys []string
	for _, x := range kv {
		keys = append(keys, x[0]+" = "+x[1])
	}
	r.changed("added " + strings.Join(keys, ", "))
	return nil
}

// Quote quotes s as a TOML basic string (for writing recipe lines).
func Quote(s string) string { return tomlString(s) }

// dependsLine matches a one-line depends = [...] (the form lpm writes).
var dependsLine = regexp.MustCompile(`(?m)^depends[ \t]*=[ \t]*\[[^\]\n]*\][ \t]*$`)

// SetDepends writes depends = [...] (sorted, without duplicates): it
// replaces a one-line depends, or adds one after the sha256 (or commit)
// line; the rest of recipe.toml stays as it is. A depends written over
// several lines is not changed (an error says so).
func (r *Recipe) SetDepends(deps []string) error {
	p := filepath.Join(r.Dir, "recipe.toml")
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	src := string(b)
	deps = slices.Compact(slices.Sorted(slices.Values(deps)))
	quoted := make([]string, len(deps))
	for i, d := range deps {
		if !ValidName(d) {
			return fmt.Errorf("depends: %q is not a recipe name", d)
		}
		quoted[i] = tomlString(d)
	}
	line := "depends = [" + strings.Join(quoted, ", ") + "]"
	switch {
	case dependsLine.MatchString(src):
		src = dependsLine.ReplaceAllLiteralString(src, line)
	case regexp.MustCompile(`(?m)^depends[ \t]*=`).MatchString(src):
		return fmt.Errorf("%s: depends spans several lines; change it by hand to %s", p, line)
	default:
		loc := sha256Line.FindStringIndex(src)
		if loc == nil {
			loc = commitLine.FindStringIndex(src)
		}
		if loc == nil {
			return fmt.Errorf("%s: no sha256 or commit line to add depends after", p)
		}
		src = src[:loc[1]] + "\n" + line + src[loc[1]:]
	}
	if _, err := Parse(r.Name, src); err != nil {
		return fmt.Errorf("%s after the change: %w", p, err)
	}
	fi, err := os.Stat(p)
	if err != nil {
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
	r.Depends = deps
	r.changed("depends = [" + strings.Join(deps, ", ") + "]")
	return nil
}

// checksumsLine matches a one-line checksums = "…".
var checksumsLine = regexp.MustCompile(`(?m)^checksums[ \t]*=[ \t]*"[^"\n]*"[ \t]*$`)

// SetChecksums replaces the checksums = "…" line of recipe.toml (where new
// releases are verified); the rest of the file stays as it is.
func (r *Recipe) SetChecksums(s string) error {
	p := filepath.Join(r.Dir, "recipe.toml")
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	src := string(b)
	if n := len(checksumsLine.FindAllStringIndex(src, -1)); n != 1 {
		return fmt.Errorf("%s: want exactly one checksums = \"…\" line to change (found %d)", p, n)
	}
	src = checksumsLine.ReplaceAllLiteralString(src, "checksums = "+tomlString(s))
	nr, err := Parse(r.Name, src)
	if err != nil {
		return fmt.Errorf("%s after the change: %w", p, err)
	}
	if nr.Checksums != s {
		return fmt.Errorf("%s: the change did not take", p)
	}
	fi, err := os.Stat(p)
	if err != nil {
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
	r.Checksums = s
	r.changed("checksums = " + s)
	return nil
}

// Changed, when set, is called after lpm changed the files of a recipe
// (dir is its directory, what a description: the first line is a summary):
// lpm commits the change when the recipes are a git repository.
var Changed func(dir, name, what string)

func (r *Recipe) changed(what string) {
	if Changed != nil && r.Dir != "" {
		Changed(r.Dir, r.Name, what)
	}
}

// SwapVersion puts release next in place of release old in a URL or file
// name: the version itself, and a directory of its major.minor
// (download.qt.io …/qt/6.12/6.12.1/…, download.gnome.org …/glib/2.90/
// glib-2.90.1…) when the two differ there.
func SwapVersion(s, old, next string) string {
	s = strings.ReplaceAll(s, old, next)
	om, nm := majorMinor(old), majorMinor(next)
	if om != "" && nm != "" && om != nm {
		s = strings.ReplaceAll(s, "/"+om+"/", "/"+nm+"/")
	}
	return s
}

// majorMinor is "6.12" of "6.12.1" ("" for a version with fewer parts).
func majorMinor(v string) string {
	parts := strings.Split(v, ".")
	if len(parts) < 3 {
		return ""
	}
	return parts[0] + "." + parts[1]
}
