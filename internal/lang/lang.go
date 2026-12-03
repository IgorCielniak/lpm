// Package lang installs programs from language package registries (PyPI,
// npm, crates.io). The registries' metadata comes from their JSON APIs; the
// installation itself runs pip, npm or cargo inside a store (see the cli
// package), and the result is recorded there as a built package named
// "pip:<name>", "npm:<name>" or "cargo:<name>".
package lang

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Kinds are the supported ecosystems.
var Kinds = []string{"pip", "npm", "cargo"}

// Registry API roots (tests point them at a fake).
var (
	PyPI     = "https://pypi.org/pypi"
	NPM      = "https://registry.npmjs.org"
	CratesIO = "https://crates.io/api/v1/crates"
)

// Getter fetches a URL (fetch.Client.Get).
type Getter func(ctx context.Context, url string, headers map[string]string) ([]byte, error)

// Info is what a registry says about a package's newest version.
type Info struct {
	Kind, Name  string
	Version     string
	Description string
	License     string
	Homepage    string
}

// Key is the name lpm records the package under ("pip:httpie").
func Key(kind, name string) string { return kind + ":" + name }

var (
	nameRe = map[string]*regexp.Regexp{
		// PEP 508 names; extras and URLs are not accepted
		"pip": regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`),
		// npm names, scoped or not
		"npm": regexp.MustCompile(`^(@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*$`),
		// crates.io names
		"cargo": regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`),
	}
	versionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]{0,63}$`)
)

// Parse splits "pip:name[@version]" (npm scopes keep their leading @).
func Parse(spec string) (kind, name, ver string, ok bool) {
	for _, k := range Kinds {
		rest, found := strings.CutPrefix(spec, k+":")
		if !found || rest == "" {
			continue
		}
		name = rest
		if i := strings.LastIndexByte(rest, '@'); i > 0 {
			name, ver = rest[:i], rest[i+1:]
			if ver == "" {
				return "", "", "", false
			}
		}
		if !nameRe[k].MatchString(name) || (ver != "" && !versionRe.MatchString(ver)) {
			return "", "", "", false
		}
		return k, name, ver, true
	}
	return "", "", "", false
}

// ValidVersion reports whether v is safe to put in an install command.
func ValidVersion(v string) bool { return versionRe.MatchString(v) }

// Latest asks the registry about name's newest (non-prerelease) version.
func Latest(ctx context.Context, get Getter, kind, name string) (*Info, error) {
	info := &Info{Kind: kind, Name: name}
	switch kind {
	case "pip":
		b, err := get(ctx, PyPI+"/"+url.PathEscape(name)+"/json", nil)
		if err != nil {
			return nil, err
		}
		var r struct {
			Info struct {
				Name, Version, Summary, License, HomePage string
				ProjectURLs                               map[string]string `json:"project_urls"`
			} `json:"info"`
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("PyPI: %w", err)
		}
		info.Version, info.Description, info.License = r.Info.Version, r.Info.Summary, r.Info.License
		info.Homepage = r.Info.HomePage
		for _, k := range []string{"Homepage", "Source", "Repository"} {
			if info.Homepage == "" {
				info.Homepage = r.Info.ProjectURLs[k]
			}
		}
	case "npm":
		// a scoped name keeps its @ and has its / escaped
		b, err := get(ctx, NPM+"/"+strings.Replace(name, "/", "%2F", 1)+"/latest", nil)
		if err != nil {
			return nil, err
		}
		var r struct {
			Version, Description, Homepage string
			License                        any
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("npm: %w", err)
		}
		info.Version, info.Description, info.Homepage = r.Version, r.Description, r.Homepage
		if s, ok := r.License.(string); ok {
			info.License = s
		}
	case "cargo":
		b, err := get(ctx, CratesIO+"/"+url.PathEscape(name), nil)
		if err != nil {
			return nil, err
		}
		var r struct {
			Crate struct {
				MaxStable   string `json:"max_stable_version"`
				MaxVersion  string `json:"max_version"`
				Description string `json:"description"`
				Homepage    string `json:"homepage"`
				Repository  string `json:"repository"`
			} `json:"crate"`
			Versions []struct {
				Num     string `json:"num"`
				License string `json:"license"`
			} `json:"versions"`
		}
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, fmt.Errorf("crates.io: %w", err)
		}
		info.Version = r.Crate.MaxStable
		if info.Version == "" {
			info.Version = r.Crate.MaxVersion
		}
		info.Description, info.Homepage = strings.TrimSpace(r.Crate.Description), r.Crate.Homepage
		if info.Homepage == "" {
			info.Homepage = r.Crate.Repository
		}
		for _, v := range r.Versions {
			if v.Num == info.Version {
				info.License = v.License
			}
		}
	default:
		return nil, fmt.Errorf("unknown kind %q", kind)
	}
	if !ValidVersion(info.Version) {
		return nil, fmt.Errorf("%s: the registry gave no usable version (%q)", Key(kind, name), info.Version)
	}
	return info, nil
}

// Tools are the abstract build tools (see build.ToolPackages) an ecosystem
// needs in the store.
func Tools(kind string) []string {
	switch kind {
	case "pip":
		return []string{"python", "cc"} // cc: packages without wheels compile
	case "npm":
		return []string{"node"}
	case "cargo":
		return []string{"cc", "cargo", "pkgconf"}
	}
	return nil
}

// Root is where pip installs keep their virtual environments, inside the
// store (versioned: an upgrade never writes into the running one).
const Root = "/opt/lpm-lang"

// Steps returns the shell steps that install name at version ver into
// $DESTDIR$PREFIX (commands in $PREFIX/bin). name and ver must have passed
// Parse/ValidVersion: they are put in the script unquoted-safe.
func Steps(kind, name, ver string) string {
	switch kind {
	case "pip":
		// a venv only works at the path it was made at: make it there, then
		// move it into the staging tree, which lpm puts back at that path
		venv := fmt.Sprintf("%s/pip/%s-%s", Root, name, ver)
		return fmt.Sprintf(`V=%s
if [ -e "$V" ]; then mv "$V" "$V.lpm-old"; fi
trap 'rm -rf "$V"; if [ -e "$V.lpm-old" ]; then mv "$V.lpm-old" "$V"; fi' EXIT
mkdir -p "${V%%/*}"
python3 -m venv "$V"
before=" $(cd "$V/bin" && echo *) "
"$V/bin/python" -m pip install --no-cache-dir --disable-pip-version-check --no-warn-script-location '%s==%s'
mkdir -p "$DESTDIR$PREFIX/bin" "$DESTDIR%s/pip"
for f in "$V"/bin/*; do
  c=${f##*/}
  case $before in *" $c "*) continue ;; esac
  case $c in activate*|python*|pip*|*.pyc|__pycache__) continue ;; esac
  ln -s "$V/bin/$c" "$DESTDIR$PREFIX/bin/$c"
done
mv "$V" "$DESTDIR%s/pip/"
rm -rf "$V.lpm-old"
trap - EXIT
if [ -z "$(ls "$DESTDIR$PREFIX/bin")" ]; then echo "lpm: %s installs no commands" >&2; fi`, venv, name, ver, Root, Root, name)
	case "npm":
		return fmt.Sprintf(`npm install --global --prefix "$DESTDIR$PREFIX" --no-audit --no-fund --no-update-notifier '%s@%s'
if [ ! -d "$DESTDIR$PREFIX/bin" ]; then echo "lpm: %s installs no commands" >&2; fi`, name, ver, name)
	case "cargo":
		return fmt.Sprintf(`cargo install --locked --no-track --root "$DESTDIR$PREFIX" --version '=%s' '%s' ||
cargo install --no-track --root "$DESTDIR$PREFIX" --version '=%s' '%s'
rm -f "$DESTDIR$PREFIX/.crates.toml" "$DESTDIR$PREFIX/.crates2.json"`, ver, name, ver, name)
	}
	return ""
}
