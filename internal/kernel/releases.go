// Package kernel manages kernels built from kernel.org sources on Linux From
// Scratch: the releases kernel.org publishes, verification of the tarballs
// (the signed sha256sums.asc of the autosigner and the developers' .tar.sign
// signatures), configuration (a base .config plus fragments), the install
// plan, the kernels found in /boot and the modules directory, lpm's own GRUB
// file and the record of the kernels lpm built.
//
// The package does no I/O beyond reading and writing the files it is given;
// downloads, privilege changes and snapshots are the caller's (internal/cli).
package kernel

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ReleasesURL lists the current releases (mainline, stable, longterm, next).
const ReleasesURL = "https://www.kernel.org/releases.json"

// CDN is where release tarballs and their checksums live.
const CDN = "https://cdn.kernel.org/pub/linux/kernel"

// Release is one kernel.org release.
type Release struct {
	Moniker string // mainline | stable | longterm | linux-next ("" when not listed)
	Version string // 7.3.8, 7.4-rc6, 7.4
	EOL     bool
	Date    string // YYYY-MM-DD
	Source  string // tarball URL ("" for linux-next)
	PGP     string // signature of the uncompressed tar ("" for release candidates)
}

type releasesJSON struct {
	LatestStable struct {
		Version string `json:"version"`
	} `json:"latest_stable"`
	Releases []struct {
		Moniker  string  `json:"moniker"`
		Version  string  `json:"version"`
		IsEOL    bool    `json:"iseol"`
		Source   *string `json:"source"`
		PGP      *string `json:"pgp"`
		Released struct {
			ISODate string `json:"isodate"`
		} `json:"released"`
	} `json:"releases"`
}

// ParseReleases reads kernel.org's releases.json.
func ParseReleases(data []byte) ([]Release, error) {
	var j releasesJSON
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, fmt.Errorf("releases.json: %w", err)
	}
	if len(j.Releases) == 0 {
		return nil, fmt.Errorf("releases.json lists no releases")
	}
	out := make([]Release, 0, len(j.Releases))
	for _, r := range j.Releases {
		rel := Release{Moniker: r.Moniker, Version: r.Version, EOL: r.IsEOL, Date: r.Released.ISODate}
		if r.Source != nil {
			rel.Source = *r.Source
		}
		if r.PGP != nil {
			rel.PGP = *r.PGP
		}
		if rel.Version == "" {
			continue
		}
		out = append(out, rel)
	}
	return out, nil
}

// Tracks are the release kinds `install` and `upgrade` follow by name.
var Tracks = []string{"stable", "longterm", "mainline"}

// IsTrack reports whether s names a track.
func IsTrack(s string) bool {
	for _, t := range Tracks {
		if s == t {
			return true
		}
	}
	return false
}

var (
	versionRE = regexp.MustCompile(`^([1-9][0-9]*)\.([0-9]+)(?:\.([0-9]+))?(?:-rc([0-9]+))?$`)
	seriesRE  = regexp.MustCompile(`^[1-9][0-9]*\.[0-9]+$`)
	relRE     = regexp.MustCompile(`^([1-9][0-9]*)\.([0-9]+)\.([0-9]+)(-rc[0-9]+)?`)
)

// ValidVersion reports whether v is a kernel.org version (7.3, 7.3.8, 7.4-rc6).
func ValidVersion(v string) bool { return versionRE.MatchString(v) }

type ver struct{ major, minor, patch, rc int } // rc 0 = a release

func parseVer(v string) (ver, bool) {
	m := versionRE.FindStringSubmatch(v)
	if m == nil {
		return ver{}, false
	}
	n := func(s string) int { x, _ := strconv.Atoi(s); return x }
	return ver{n(m[1]), n(m[2]), n(m[3]), n(m[4])}, true
}

// CompareVersions orders kernel versions; a release candidate comes before
// its release (7.4-rc6 < 7.4 < 7.4.1). Unparsable versions sort first.
func CompareVersions(a, b string) int {
	x, okx := parseVer(a)
	y, oky := parseVer(b)
	switch {
	case !okx && !oky:
		return strings.Compare(a, b)
	case !okx:
		return -1
	case !oky:
		return 1
	}
	for _, d := range [][2]int{{x.major, y.major}, {x.minor, y.minor}, {x.patch, y.patch}} {
		if d[0] != d[1] {
			if d[0] < d[1] {
				return -1
			}
			return 1
		}
	}
	rx, ry := x.rc, y.rc
	if rx == 0 {
		rx = 1 << 30
	}
	if ry == 0 {
		ry = 1 << 30
	}
	switch {
	case rx < ry:
		return -1
	case rx > ry:
		return 1
	}
	return 0
}

// Series is the major.minor of a version ("7.3" for 7.3.8 and 7.3-rc2).
func Series(v string) string {
	x, ok := parseVer(v)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%d.%d", x.major, x.minor)
}

// IsRC reports whether v is a release candidate.
func IsRC(v string) bool { x, ok := parseVer(v); return ok && x.rc > 0 }

// MakeVersion is the version the kernel's Makefile reports for a release:
// 7.4 builds as 7.4.0, 7.4-rc6 as 7.4.0-rc6.
func MakeVersion(v string) string {
	x, ok := parseVer(v)
	if !ok {
		return v
	}
	s := fmt.Sprintf("%d.%d.%d", x.major, x.minor, x.patch)
	if x.rc > 0 {
		s += fmt.Sprintf("-rc%d", x.rc)
	}
	return s
}

// ReleaseName is the kernel release (uname -r) of version v built with
// CONFIG_LOCALVERSION localversion, from a tarball (no SCM suffix).
func ReleaseName(v, localversion string) string { return MakeVersion(v) + localversion }

// VersionOfRelease returns the kernel.org version a release name was built
// from and its local version ("7.3.4-luks-next" → "7.3.4", "-luks-next";
// "7.4.0-rc6-x" → "7.4-rc6", "-x"; "7.4.0" → "7.4").
func VersionOfRelease(rel string) (string, string) {
	m := relRE.FindStringSubmatch(rel)
	if m == nil {
		return "", rel
	}
	v := m[1] + "." + m[2]
	if m[3] != "0" {
		v += "." + m[3]
	}
	return v + m[4], rel[len(m[0]):]
}

// TarballURL is the kernel.org URL of a version's source: the CDN's .tar.xz
// for releases, git.kernel.org's snapshot for release candidates.
func TarballURL(cdn, v string) string {
	x, ok := parseVer(v)
	if !ok {
		return ""
	}
	if x.rc > 0 {
		return "https://git.kernel.org/torvalds/t/linux-" + v + ".tar.gz"
	}
	return fmt.Sprintf("%s/v%d.x/linux-%s.tar.xz", strings.TrimRight(cdn, "/"), x.major, v)
}

// SumsURL is the signed checksum list that covers a CDN tarball ("" when
// the source is not on the CDN, e.g. release candidates).
func SumsURL(source string) string {
	if !strings.HasSuffix(source, ".tar.xz") || strings.Contains(source, "git.kernel.org") {
		return ""
	}
	return source[:strings.LastIndex(source, "/")] + "/sha256sums.asc"
}

// Listed builds the Release of a version given explicitly: the listed one
// when releases.json has it, else one with the CDN's URLs.
func Listed(rels []Release, cdn, v string) Release {
	for _, r := range rels {
		if r.Version == v && r.Source != "" {
			return r
		}
	}
	r := Release{Version: v, Source: TarballURL(cdn, v)}
	if !IsRC(v) {
		r.PGP = strings.TrimSuffix(r.Source, ".xz") + ".sign"
	}
	return r
}

// Resolve turns what the user asked for into a release: a track (stable,
// longterm, mainline: its newest release), a series (7.3: its newest listed
// release) or a version (7.3.4).
func Resolve(rels []Release, cdn, spec string) (Release, error) {
	spec = strings.TrimPrefix(strings.TrimSpace(spec), "v")
	switch {
	case IsTrack(spec):
		var best *Release
		for i := range rels {
			r := &rels[i]
			if r.Moniker == spec && r.Source != "" && (best == nil || CompareVersions(r.Version, best.Version) > 0) {
				best = r
			}
		}
		if best == nil {
			return Release{}, fmt.Errorf("kernel.org lists no %s release", spec)
		}
		return *best, nil
	case seriesRE.MatchString(spec): // the series' newest listed release, else the x.y release
		if r, ok := NewestInSeries(rels, spec); ok {
			return r, nil
		}
		return Listed(rels, cdn, spec), nil
	case ValidVersion(spec):
		return Listed(rels, cdn, spec), nil
	}
	return Release{}, fmt.Errorf("%q is not a kernel version (7.3.8, 7.3, 7.4-rc6) or one of %s", spec, strings.Join(Tracks, ", "))
}

// NewestInSeries returns the newest listed release of a series.
func NewestInSeries(rels []Release, series string) (Release, bool) {
	var best *Release
	for i := range rels {
		r := &rels[i]
		if r.Source != "" && Series(r.Version) == series && (best == nil || CompareVersions(r.Version, best.Version) > 0) {
			best = r
		}
	}
	if best == nil {
		return Release{}, false
	}
	return *best, true
}

// UpgradeTarget returns the release an installed version moves to: the
// newest release of its series, or when the series has none newer (it ended),
// the newest of track (when the record follows one). ok is false when the
// installed version is the newest.
func UpgradeTarget(rels []Release, installed, track string) (Release, bool) {
	if r, ok := NewestInSeries(rels, Series(installed)); ok && CompareVersions(r.Version, installed) > 0 {
		return r, true
	}
	if IsTrack(track) {
		if r, err := Resolve(rels, CDN, track); err == nil && CompareVersions(r.Version, installed) > 0 {
			return r, true
		}
	}
	return Release{}, false
}

// SortReleases orders releases for display: mainline, stable, longterm
// (newest first), linux-next.
func SortReleases(rels []Release) {
	rank := map[string]int{"mainline": 0, "stable": 1, "longterm": 2, "linux-next": 3}
	sort.SliceStable(rels, func(i, j int) bool {
		a, b := rels[i], rels[j]
		if rank[a.Moniker] != rank[b.Moniker] {
			return rank[a.Moniker] < rank[b.Moniker]
		}
		return CompareVersions(a.Version, b.Version) > 0
	})
}
