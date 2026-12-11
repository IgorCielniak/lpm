package kernel

import (
	"os"
	"testing"
)

func loadReleases(t *testing.T) []Release {
	t.Helper()
	b, err := os.ReadFile("testdata/releases.json")
	if err != nil {
		t.Fatal(err)
	}
	rels, err := ParseReleases(b)
	if err != nil {
		t.Fatal(err)
	}
	return rels
}

func TestParseReleases(t *testing.T) {
	rels := loadReleases(t)
	if len(rels) != 9 {
		t.Fatalf("got %d releases, want 9", len(rels))
	}
	first := rels[0]
	if first.Moniker != "mainline" || first.Version != "7.4-rc6" || first.PGP != "" || first.Date != "2026-12-06" ||
		first.Source != "https://git.kernel.org/torvalds/t/linux-7.4-rc6.tar.gz" {
		t.Errorf("mainline: %+v", first)
	}
	st := rels[1]
	if st.Moniker != "stable" || st.Version != "7.3.8" || st.PGP != "https://cdn.kernel.org/pub/linux/kernel/v7.x/linux-7.3.8.tar.sign" {
		t.Errorf("stable: %+v", st)
	}
	var next *Release
	eol := 0
	for i := range rels {
		if rels[i].Moniker == "linux-next" {
			next = &rels[i]
		}
		if rels[i].EOL {
			eol++
		}
	}
	if next == nil || next.Source != "" || next.Version != "next-20261209" {
		t.Errorf("linux-next: %+v", next)
	}
	if eol != 2 {
		t.Errorf("%d end-of-life releases, want 2", eol)
	}
	if _, err := ParseReleases([]byte(`{"releases": []}`)); err == nil {
		t.Error("an empty list parsed")
	}
	if _, err := ParseReleases([]byte(`<html>`)); err == nil {
		t.Error("HTML parsed")
	}
}

func TestResolve(t *testing.T) {
	rels := loadReleases(t)
	for _, c := range []struct{ spec, version, source string }{
		{"stable", "7.3.8", "https://cdn.kernel.org/pub/linux/kernel/v7.x/linux-7.3.8.tar.xz"},
		{"longterm", "6.18.67", "https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-6.18.67.tar.xz"},
		{"mainline", "7.4-rc6", "https://git.kernel.org/torvalds/t/linux-7.4-rc6.tar.gz"},
		{"6.12", "6.12.121", "https://cdn.kernel.org/pub/linux/kernel/v6.x/linux-6.12.121.tar.xz"},
		{"7.3.4", "7.3.4", "https://cdn.kernel.org/pub/linux/kernel/v7.x/linux-7.3.4.tar.xz"},
		{"v7.3.8", "7.3.8", "https://cdn.kernel.org/pub/linux/kernel/v7.x/linux-7.3.8.tar.xz"},
		{"7.2", "7.2", "https://cdn.kernel.org/pub/linux/kernel/v7.x/linux-7.2.tar.xz"}, // not listed: the x.y release
		{"7.5-rc1", "7.5-rc1", "https://git.kernel.org/torvalds/t/linux-7.5-rc1.tar.gz"},
	} {
		r, err := Resolve(rels, CDN, c.spec)
		if err != nil {
			t.Errorf("%s: %v", c.spec, err)
			continue
		}
		if r.Version != c.version || r.Source != c.source {
			t.Errorf("%s: got %s %s, want %s %s", c.spec, r.Version, r.Source, c.version, c.source)
		}
	}
	r, _ := Resolve(rels, CDN, "7.3.4")
	if r.PGP != "https://cdn.kernel.org/pub/linux/kernel/v7.x/linux-7.3.4.tar.sign" {
		t.Errorf("unlisted version's signature: %q", r.PGP)
	}
	for _, bad := range []string{"latest", "7", "7.3.4.1", "linux-7.3", ""} {
		if _, err := Resolve(rels, CDN, bad); err == nil {
			t.Errorf("%q resolved", bad)
		}
	}
}

func TestVersions(t *testing.T) {
	order := []string{"6.1.194", "6.18.67", "7.3", "7.3.4", "7.3.8", "7.4-rc1", "7.4-rc6", "7.4", "7.4.1", "7.10"}
	for i := range order {
		for j := range order {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := CompareVersions(order[i], order[j]); got != want {
				t.Errorf("CompareVersions(%s, %s) = %d, want %d", order[i], order[j], got, want)
			}
		}
	}
	for v, want := range map[string]string{"7.4": "7.4.0", "7.4-rc6": "7.4.0-rc6", "7.3.8": "7.3.8"} {
		if got := MakeVersion(v); got != want {
			t.Errorf("MakeVersion(%s) = %s, want %s", v, got, want)
		}
	}
	if got := ReleaseName("7.4", "-luks-next"); got != "7.4.0-luks-next" {
		t.Errorf("ReleaseName = %s", got)
	}
	for rel, want := range map[string][2]string{
		"7.3.4-luks-next": {"7.3.4", "-luks-next"}, "7.4.0": {"7.4", ""}, "7.4.0-rc6-x": {"7.4-rc6", "-x"},
		"6.18.67": {"6.18.67", ""}, "weird": {"", "weird"},
	} {
		v, lv := VersionOfRelease(rel)
		if v != want[0] || lv != want[1] {
			t.Errorf("VersionOfRelease(%s) = %s %s, want %v", rel, v, lv, want)
		}
	}
	if Series("7.3.8") != "7.3" || Series("7.4-rc2") != "7.4" || Series("x") != "" {
		t.Error("Series")
	}
	if SumsURL("https://cdn.kernel.org/pub/linux/kernel/v7.x/linux-7.3.8.tar.xz") != "https://cdn.kernel.org/pub/linux/kernel/v7.x/sha256sums.asc" {
		t.Error("SumsURL of a CDN tarball")
	}
	if SumsURL("https://git.kernel.org/torvalds/t/linux-7.4-rc6.tar.gz") != "" {
		t.Error("SumsURL of a git snapshot")
	}
}

func TestUpgradeTarget(t *testing.T) {
	rels := loadReleases(t)
	for _, c := range []struct {
		installed, track, want string
	}{
		{"7.3.4", "", "7.3.8"},  // same series
		{"7.3.8", "", ""},       // newest
		{"7.3.8", "stable", ""}, // the track has nothing newer
		{"7.3.8", "mainline", "7.4-rc6"},
		{"7.1.3", "", ""},            // series gone, no track: stays
		{"7.1.3", "stable", "7.3.8"}, // series gone: the track's
		{"6.12.100", "longterm", "6.12.121"},
	} {
		r, ok := UpgradeTarget(rels, c.installed, c.track)
		got := ""
		if ok {
			got = r.Version
		}
		if got != c.want {
			t.Errorf("UpgradeTarget(%s, %q) = %q, want %q", c.installed, c.track, got, c.want)
		}
	}
}
