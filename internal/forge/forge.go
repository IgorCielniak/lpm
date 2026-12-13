// Package forge talks to code hosting services (GitHub, GitLab, Codeberg)
// to find releases, prebuilt binaries and source archives.
package forge

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/IgorCielniak/lpm/internal/lazyre"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/arch"
	"github.com/IgorCielniak/lpm/internal/fetch"
)

// Ref identifies a repository (and optionally a tag/branch/commit).
type Ref struct {
	Host  string // github | gitlab | codeberg | git | dir | gentoo (Owner = category, Repo = PN, Ref = version)
	Owner string
	Repo  string
	Ref   string // requested tag/branch/commit ("" = latest release, else default branch)
	URL   string // git URL or local directory
}

// Key is the stable identifier used in lpm's database.
func (r *Ref) Key() string {
	switch r.Host {
	case "git":
		return "git:" + r.URL
	case "dir":
		return "dir:" + r.URL
	case "recipe":
		return "recipe:" + r.Repo
	}
	return r.Host + ":" + r.Owner + "/" + r.Repo
}

// Name is a short name for the project (the repository name).
func (r *Ref) Name() string {
	if r.Repo != "" {
		return r.Repo
	}
	return strings.TrimSuffix(filepath.Base(strings.TrimRight(r.URL, "/")), ".git")
}

var hostRe = lazyre.New(`^https?://(github\.com|gitlab\.com|codeberg\.org)/([^/]+)/([^/#?]+?)(?:\.git)?/?(?:/(?:tree|releases/tag)/([^/?#]+))?$`)

// Parse recognises forge specs:
//
//	github:owner/repo[@ref]  gitlab:owner/repo[@ref]  codeberg:owner/repo[@ref]
//	https://github.com/owner/repo[/tree/ref]  git+https://host/repo.git[@ref]
//	./dir  /abs/dir  dir:/path  gentoo:[category/]name[@version]  recipe:name
func Parse(spec string) (*Ref, bool) {
	at := func(s string) (string, string) {
		if i := strings.LastIndexByte(s, '@'); i > 0 {
			return s[:i], s[i+1:]
		}
		return s, ""
	}
	switch {
	case strings.HasPrefix(spec, "github:"), strings.HasPrefix(spec, "gitlab:"), strings.HasPrefix(spec, "codeberg:"):
		host, rest, _ := strings.Cut(spec, ":")
		path, ref := at(rest)
		owner, repo, ok := strings.Cut(path, "/")
		if !ok || owner == "" || repo == "" {
			return nil, false
		}
		return &Ref{Host: host, Owner: owner, Repo: strings.TrimSuffix(repo, ".git"), Ref: ref}, true
	case strings.HasPrefix(spec, "gentoo:"):
		path, ref := at(strings.TrimPrefix(spec, "gentoo:"))
		cat, pn, ok := strings.Cut(path, "/")
		if !ok {
			cat, pn = "", path
		}
		if pn == "" || strings.Contains(pn, "/") {
			return nil, false
		}
		return &Ref{Host: "gentoo", Owner: cat, Repo: pn, Ref: ref}, true
	case strings.HasPrefix(spec, "recipe:"):
		name, ref := at(strings.TrimPrefix(spec, "recipe:"))
		if name == "" || strings.ContainsAny(name, "/:") {
			return nil, false
		}
		return &Ref{Host: "recipe", Repo: name, Ref: ref}, true
	case strings.HasPrefix(spec, "git+"):
		u, ref := strings.TrimPrefix(spec, "git+"), ""
		if i := strings.LastIndexByte(u, '@'); i > strings.Index(u, "://")+3 && !strings.Contains(u[i:], "/") {
			u, ref = u[:i], u[i+1:]
		}
		return &Ref{Host: "git", URL: u, Ref: ref}, true
	case strings.HasPrefix(spec, "dir:"):
		p, _ := filepath.Abs(strings.TrimPrefix(spec, "dir:"))
		return &Ref{Host: "dir", URL: p}, true
	case strings.HasPrefix(spec, "./"), strings.HasPrefix(spec, "../"), strings.HasPrefix(spec, "/"), spec == ".":
		if fi, err := os.Stat(spec); err == nil && fi.IsDir() {
			p, _ := filepath.Abs(spec)
			return &Ref{Host: "dir", URL: p}, true
		}
		return nil, false
	}
	if m := hostRe().FindStringSubmatch(spec); m != nil {
		host := map[string]string{"github.com": "github", "gitlab.com": "gitlab", "codeberg.org": "codeberg"}[m[1]]
		return &Ref{Host: host, Owner: m[2], Repo: m[3], Ref: m[4]}, true
	}
	return nil, false
}

// Repo is repository metadata.
type Repo struct {
	Description   string
	DefaultBranch string
	Languages     map[string]int // bytes per language
	Stars         int
	License       string
}

// MainLanguage returns the language with the most bytes.
func (r *Repo) MainLanguage() string {
	best, n := "", 0
	for l, b := range r.Languages {
		if b > n || (b == n && l < best) {
			best, n = l, b
		}
	}
	return best
}

// Release is a published release.
type Release struct {
	Tag    string
	Name   string
	Assets []Asset
}

// Asset is a release file.
type Asset struct {
	Name   string
	URL    string
	Size   int64
	Digest string // "sha256:…" when the host publishes it
}

// Client queries forges.
type Client struct{ F *fetch.Client }

func (c *Client) headers(host string) map[string]string {
	h := map[string]string{}
	switch host {
	case "github":
		h["Accept"] = "application/vnd.github+json"
		h["X-GitHub-Api-Version"] = "2022-11-28"
		if t := githubToken(); t != "" {
			h["Authorization"] = "Bearer " + t
		}
	case "gitlab":
		if t := os.Getenv("GITLAB_TOKEN"); t != "" {
			h["PRIVATE-TOKEN"] = t
		}
	}
	return h
}

func (c *Client) getJSON(ctx context.Context, host, u string, v any) error {
	b, err := c.F.Get(ctx, u, c.headers(host))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// GitHubAPI is GitHub's API endpoint; LPM_GITHUB_API overrides it (GitHub
// Enterprise, or a test server).
var GitHubAPI = func() string {
	if u := os.Getenv("LPM_GITHUB_API"); u != "" {
		return strings.TrimRight(u, "/")
	}
	return "https://api.github.com"
}()

func (r *Ref) api() string {
	switch r.Host {
	case "github":
		return GitHubAPI + "/repos/" + r.Owner + "/" + r.Repo
	case "gitlab":
		return "https://gitlab.com/api/v4/projects/" + url.PathEscape(r.Owner+"/"+r.Repo)
	case "codeberg":
		return "https://codeberg.org/api/v1/repos/" + r.Owner + "/" + r.Repo
	}
	return ""
}

// Info returns repository metadata and languages.
func (c *Client) Info(ctx context.Context, r *Ref) (*Repo, error) {
	if r.api() == "" {
		return &Repo{}, nil
	}
	var raw struct {
		Description   string `json:"description"`
		DefaultBranch string `json:"default_branch"`
		Stars         int    `json:"stargazers_count"`
		StarCount     int    `json:"star_count"`
		StarsCount    int    `json:"stars_count"`
		License       *struct {
			SPDX string `json:"spdx_id"`
		} `json:"license"`
	}
	if err := c.getJSON(ctx, r.Host, r.api(), &raw); err != nil {
		return nil, err
	}
	repo := &Repo{Description: raw.Description, DefaultBranch: raw.DefaultBranch, Stars: raw.Stars + raw.StarCount + raw.StarsCount}
	if raw.License != nil {
		repo.License = raw.License.SPDX
	}
	langs := map[string]float64{}
	if err := c.getJSON(ctx, r.Host, r.api()+"/languages", &langs); err == nil {
		repo.Languages = map[string]int{}
		for l, n := range langs {
			repo.Languages[l] = int(n * 1000) // GitLab reports percentages
		}
	}
	return repo, nil
}

// LatestRelease returns the newest non-prerelease release (or the one with
// tag ref). nil, nil when the project publishes no releases.
func (c *Client) LatestRelease(ctx context.Context, r *Ref, ref string) (*Release, error) {
	switch r.Host {
	case "github", "codeberg":
		u := r.api() + "/releases/latest"
		if ref != "" {
			u = r.api() + "/releases/tags/" + url.PathEscape(ref)
		}
		var raw struct {
			Tag    string `json:"tag_name"`
			Name   string `json:"name"`
			Assets []struct {
				Name   string `json:"name"`
				URL    string `json:"browser_download_url"`
				Size   int64  `json:"size"`
				Digest string `json:"digest"`
			} `json:"assets"`
		}
		if err := c.getJSON(ctx, r.Host, u, &raw); err != nil {
			if strings.Contains(err.Error(), "not found") {
				return nil, nil
			}
			return nil, err
		}
		rel := &Release{Tag: raw.Tag, Name: raw.Name}
		for _, a := range raw.Assets {
			rel.Assets = append(rel.Assets, Asset{Name: a.Name, URL: a.URL, Size: a.Size, Digest: a.Digest})
		}
		return rel, nil
	case "gitlab":
		u := r.api() + "/releases/permalink/latest"
		if ref != "" {
			u = r.api() + "/releases/" + url.PathEscape(ref)
		}
		var raw struct {
			Tag    string `json:"tag_name"`
			Name   string `json:"name"`
			Assets struct {
				Links []struct {
					Name string `json:"name"`
					URL  string `json:"direct_asset_url"`
				} `json:"links"`
			} `json:"assets"`
		}
		if err := c.getJSON(ctx, r.Host, u, &raw); err != nil {
			if strings.Contains(err.Error(), "not found") {
				return nil, nil
			}
			return nil, err
		}
		rel := &Release{Tag: raw.Tag, Name: raw.Name}
		for _, l := range raw.Assets.Links {
			rel.Assets = append(rel.Assets, Asset{Name: l.Name, URL: l.URL})
		}
		return rel, nil
	}
	return nil, nil
}

// Commit resolves a branch or tag to a commit id (GitHub/Codeberg/GitLab).
func (c *Client) Commit(ctx context.Context, r *Ref, ref string) (string, error) {
	var raw struct {
		SHA string `json:"sha"`
		ID  string `json:"id"`
	}
	var u string
	switch r.Host {
	case "github":
		u = r.api() + "/commits/" + url.PathEscape(ref)
	case "codeberg":
		u = r.api() + "/git/commits/" + url.PathEscape(ref)
	case "gitlab":
		u = r.api() + "/repository/commits/" + url.PathEscape(ref)
	default:
		return "", fmt.Errorf("unsupported host %s", r.Host)
	}
	if err := c.getJSON(ctx, r.Host, u, &raw); err != nil {
		return "", err
	}
	if raw.SHA != "" {
		return raw.SHA, nil
	}
	return raw.ID, nil
}

// Tarball returns the source archive URL for ref.
func (r *Ref) Tarball(ref string) string {
	switch r.Host {
	case "github":
		base := "https://codeload.github.com"
		if u := os.Getenv("LPM_GITHUB_CODELOAD"); u != "" { // a test server
			base = strings.TrimRight(u, "/")
		}
		return base + "/" + r.Owner + "/" + r.Repo + "/tar.gz/" + ref
	case "gitlab":
		return "https://gitlab.com/" + r.Owner + "/" + r.Repo + "/-/archive/" + ref + "/" + r.Repo + "-" + ref + ".tar.gz"
	case "codeberg":
		return "https://codeberg.org/" + r.Owner + "/" + r.Repo + "/archive/" + ref + ".tar.gz"
	}
	return ""
}

// CloneURL returns a git URL for the repository.
func (r *Ref) CloneURL() string {
	switch r.Host {
	case "github":
		return "https://github.com/" + r.Owner + "/" + r.Repo + ".git"
	case "gitlab":
		return "https://gitlab.com/" + r.Owner + "/" + r.Repo + ".git"
	case "codeberg":
		return "https://codeberg.org/" + r.Owner + "/" + r.Repo + ".git"
	}
	return r.URL
}

// ---------------------------------------------------------------- assets

var archTokens = map[arch.Arch][]string{
	arch.X86_64:  {"x86_64", "x86-64", "amd64", "x64", "linux64", "64bit"},
	arch.AArch64: {"aarch64", "arm64", "armv8"},
	arch.ARMv7:   {"armv7", "armhf", "armv7l", "arm-unknown-linux-gnueabihf", "gnueabihf", "arm32"},
	arch.ARMv6:   {"armv6", "arm-unknown-linux-gnueabi", "armel"},
	arch.I686:    {"i686", "i386", "x86_32", "386", "linux32"},
	arch.RISCV64: {"riscv64"},
}

var rejectRe = lazyre.New(`(?i)(windows|win32|win64|\.exe$|darwin|macos|osx|apple|freebsd|netbsd|openbsd|illumos|solaris|\.sha\d*(sum)?$|\.sig$|\.asc$|\.pem$|\.sbom|\.spdx|\.json$|checksums?|\.txt$|\.md$|\.deb$|\.rpm$|\.apk$|\.msi$|\.dmg$|\.pkg$|\.flatpak|\.snap$|\.appimage$|\.zsync$|source|src\.|vendor|debug|symbols|\.dsym|\.pdb$|\.b3$|\.intoto|attestation|\.whl$|\.vsix$|\.jar$)`)

// PickAsset chooses the release asset for this machine; nil if none fits.
func PickAsset(assets []Asset, a arch.Arch, termux bool) (*Asset, []string) {
	type cand struct {
		a     Asset
		score int
	}
	var cands []cand
	for _, as := range assets {
		n := strings.ToLower(as.Name)
		if rejectRe().MatchString(n) {
			continue
		}
		if strings.Contains(n, "android") != termux && strings.Contains(n, "android") {
			continue
		}
		score := 0
		matched := false
		for arc, toks := range archTokens {
			for _, tok := range toks {
				if strings.Contains(n, tok) {
					if arc == a {
						matched = true
					} else if !(a == arch.X86_64 && arc == arch.I686 && tok == "386" && strings.Contains(n, "x86_64")) {
						score -= 100 // names another architecture
					}
				}
			}
		}
		// "x86" alone means 32-bit, unless it is part of x86_64/x86-64
		if a == arch.X86_64 && strings.Contains(n, "x86") && !strings.Contains(n, "x86_64") && !strings.Contains(n, "x86-64") {
			score -= 100
		}
		if matched {
			score += 50
		} else {
			continue // never guess the architecture
		}
		if strings.Contains(n, "linux") {
			score += 30
		} else if !termux {
			score -= 5
		}
		switch {
		case strings.Contains(n, "musl"):
			score += 12 // static: runs on any distro
		case strings.Contains(n, "gnu") || strings.Contains(n, "glibc"):
			score += 8
		}
		switch {
		case strings.HasSuffix(n, ".tar.gz"), strings.HasSuffix(n, ".tgz"), strings.HasSuffix(n, ".tar.xz"),
			strings.HasSuffix(n, ".tar.zst"), strings.HasSuffix(n, ".tar.bz2"):
			score += 10
		case strings.HasSuffix(n, ".zip"):
			score += 6
		case strings.HasSuffix(n, ".gz"), strings.HasSuffix(n, ".xz"), strings.HasSuffix(n, ".zst"):
			score += 5
		case !strings.Contains(filepath.Ext(n), ".") || len(filepath.Ext(n)) > 6:
			score += 4 // a bare binary
		default:
			score -= 20
		}
		cands = append(cands, cand{as, score})
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	var why []string
	for _, c := range cands {
		why = append(why, fmt.Sprintf("%s (%d)", c.a.Name, c.score))
	}
	if len(cands) == 0 || cands[0].score < 40 {
		return nil, why
	}
	return &cands[0].a, why
}

// SearchResult is a repository found by Search.
type SearchResult struct {
	Key, Description, Language string
	Stars                      int
}

// Search finds GitHub repositories (most stars first).
func (c *Client) Search(ctx context.Context, q string, n int) ([]SearchResult, error) {
	u := GitHubAPI + "/search/repositories?sort=stars&order=desc&per_page=" + fmt.Sprint(n) + "&q=" + url.QueryEscape(q)
	var raw struct {
		Items []struct {
			FullName    string `json:"full_name"`
			Description string `json:"description"`
			Language    string `json:"language"`
			Stars       int    `json:"stargazers_count"`
		} `json:"items"`
	}
	if err := c.getJSON(ctx, "github", u, &raw); err != nil {
		return nil, err
	}
	var out []SearchResult
	for _, it := range raw.Items {
		out = append(out, SearchResult{Key: "github:" + it.FullName, Description: it.Description, Language: it.Language, Stars: it.Stars})
	}
	return out, nil
}
