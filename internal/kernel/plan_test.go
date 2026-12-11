package kernel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeRoot struct {
	dir string
	p   Paths
}

func newFakeRoot(t *testing.T) *fakeRoot {
	t.Helper()
	d := t.TempDir()
	r := &fakeRoot{dir: d, p: Paths{Boot: filepath.Join(d, "boot"), Modules: filepath.Join(d, "usr/lib/modules"),
		GrubCfg: filepath.Join(d, "boot/grub/grub.cfg"), GrubFile: filepath.Join(d, "boot/grub/lpm-kernels.cfg")}}
	for _, rel := range []string{"7.3.4-luks-next", "7.3.4-luks-clang"} {
		r.kernel(t, rel)
	}
	os.MkdirAll(filepath.Dir(r.p.GrubCfg), 0o755)
	os.WriteFile(r.p.GrubCfg, []byte(grubCfg), 0o644)
	return r
}

func (r *fakeRoot) kernel(t *testing.T, rel string) {
	os.MkdirAll(filepath.Join(r.p.Modules, rel, "kernel"), 0o755)
	os.WriteFile(filepath.Join(r.p.Modules, rel, "kernel", "x.ko"), make([]byte, 1000), 0o644)
	os.MkdirAll(r.p.Boot, 0o755)
	for _, f := range []string{"vmlinuz-", "initrd.img-", "System.map-"} {
		os.WriteFile(filepath.Join(r.p.Boot, f+rel), make([]byte, 100), 0o644)
	}
	os.WriteFile(filepath.Join(r.p.Boot, "config-"+rel), []byte(strings.Replace(baseConfig, `"-luks"`, `"`+strings.TrimPrefix(rel, "7.3.4")+`"`, 1)), 0o644)
}

func (r *fakeRoot) spec(t *testing.T) *InstallSpec {
	rels := loadReleases(t)
	rel, _ := Resolve(rels, CDN, "stable")
	base, _ := os.ReadFile(filepath.Join(r.p.Boot, "config-7.3.4-luks-next"))
	frag, _ := ParseFragment("/sources/kernel-next.config", []byte("CONFIG_CFI=y\n"))
	return &InstallSpec{Release: rel, Track: "stable", SourceDir: filepath.Join(r.dir, "sources"), BuildRoot: filepath.Join(r.dir, "sources"),
		BaseConfig: filepath.Join(r.p.Boot, "config-7.3.4-luks-next"), Base: base, Fragments: []*Fragment{frag}, LLVM: "auto", Jobs: 4,
		Initramfs: "mkinitramfs-luks {REL}", Verify: "signature", Snapshot: true, Running: "7.3.4-luks-next", Paths: r.p}
}

func kinds(p *Plan) string {
	var k []string
	for _, s := range p.Steps {
		k = append(k, s.Kind)
	}
	return strings.Join(k, " ")
}

func TestPlanInstall(t *testing.T) {
	r := newFakeRoot(t)
	p, err := PlanInstall(r.spec(t))
	if err != nil {
		t.Fatal(err)
	}
	if p.Rel != "7.3.8-luks-next" || p.LLVM || !p.Modules {
		t.Errorf("rel %s llvm %v modules %v", p.Rel, p.LLVM, p.Modules)
	}
	src := filepath.Join(r.dir, "sources", "linux-7.3.8")
	build := filepath.Join(r.dir, "sources", "linux-7.3.8-build-luks-next")
	if p.SrcTree != src || p.BuildDir != build || p.Tarball != src+".tar.xz" {
		t.Errorf("paths %s %s %s", p.SrcTree, p.BuildDir, p.Tarball)
	}
	want := "sums download signature unpack builddir config make review make release make snapshot image file file modules depmod initramfs record grub snapshot snapgrub"
	if got := kinds(p); got != want {
		t.Errorf("steps\n %s\nwant\n %s", got, want)
	}
	text := strings.Join(p.Describe(), "\n")
	for _, s := range []string{
		"[user] complete the configuration\n      $ make -C " + src + " O=" + build + " LOCALVERSION= olddefconfig",
		"[user] build\n      $ make -C " + src + " O=" + build + " LOCALVERSION= -j4\n",
		"LOCALVERSION= INSTALL_MOD_PATH=" + build + "/.lpm/modules modules_install",
		"[root] initramfs hook\n      $ mkinitramfs-luks 7.3.8-luks-next",
		"$ depmod 7.3.8-luks-next",
		"check the autosigner's signature of https://cdn.kernel.org/pub/linux/kernel/v7.x/sha256sums.asc",
		"check linux-7.3.8.tar.sign",
		"vmlinuz-7.3.8-luks-next",
	} {
		if !strings.Contains(text, s) {
			t.Errorf("plan lacks %q:\n%s", s, text)
		}
	}
	// every make runs as the user, every install step as root
	for _, s := range p.Steps {
		if (s.Kind == StepMake) != s.User {
			t.Errorf("%s: user %v", s.Title, s.User)
		}
	}
	if !strings.Contains(string(p.Merged), "CONFIG_CFI=y") || strings.Contains(string(p.Merged), "# CONFIG_CFI is not set") {
		t.Error("fragment not merged")
	}
}

func TestPlanVariants(t *testing.T) {
	r := newFakeRoot(t)
	// a clang base switches LLVM on; localversion, menuconfig, no snapshots, sha256 only
	s := r.spec(t)
	s.Base = []byte(strings.Replace(string(s.Base), "CONFIG_CC_IS_GCC=y", "CONFIG_CC_IS_CLANG=y", 1))
	s.LocalVersion, s.LocalSet = "-luks-clang2", true
	s.Menuconfig, s.Snapshot, s.Verify, s.Initramfs = "nconfig", false, "sha256", ""
	p, err := PlanInstall(s)
	if err != nil {
		t.Fatal(err)
	}
	if p.Rel != "7.3.8-luks-clang2" || !p.LLVM {
		t.Errorf("rel %s llvm %v", p.Rel, p.LLVM)
	}
	if got := kinds(p); got != "sums download unpack builddir config make make review make release make image file file modules depmod record grub" {
		t.Errorf("steps %s", got)
	}
	text := strings.Join(p.Describe(), "\n")
	if !strings.Contains(text, "LOCALVERSION= LLVM=1 nconfig") || !strings.Contains(text, "LLVM=1 -j4") {
		t.Errorf("LLVM=1 missing:\n%s", text)
	}
	if len(p.Notes) == 0 || !strings.Contains(strings.Join(p.Notes, " "), "no initramfs hook") {
		t.Errorf("notes %v", p.Notes)
	}
	s.LLVM = "no"
	if p, _ := PlanInstall(s); p.LLVM {
		t.Error("llvm = no")
	}
	// release candidates: unsigned, only with --unverified
	s = r.spec(t)
	s.Release, _ = Resolve(loadReleases(t), CDN, "mainline")
	if _, err := PlanInstall(s); err == nil || !strings.Contains(err.Error(), "--unverified") {
		t.Errorf("rc without --unverified: %v", err)
	}
	s.Verify = "none"
	p, err = PlanInstall(s)
	if err != nil {
		t.Fatal(err)
	}
	if p.Rel != "7.4.0-rc6-luks-next" || strings.HasPrefix(kinds(p), "sums") || strings.Contains(kinds(p), "signature") {
		t.Errorf("rc: %s %s", p.Rel, kinds(p))
	}
	// no modules
	s = r.spec(t)
	s.Base = []byte(strings.Replace(string(s.Base), "CONFIG_MODULES=y", "# CONFIG_MODULES is not set", 1))
	if p, _ := PlanInstall(s); strings.Contains(kinds(p), "modules") || strings.Contains(kinds(p), "depmod") {
		t.Errorf("modules without CONFIG_MODULES: %s", kinds(p))
	}
	// a bad local version
	s = r.spec(t)
	s.LocalVersion, s.LocalSet = "luks", true
	if _, err := PlanInstall(s); err == nil {
		t.Error("local version without -")
	}
}

func TestPlanRefusals(t *testing.T) {
	r := newFakeRoot(t)
	// the running kernel, even with --force
	s := r.spec(t)
	s.Release = Listed(nil, CDN, "7.3.4")
	s.Force = true
	if _, err := PlanInstall(s); err == nil || !strings.Contains(err.Error(), "running kernel") {
		t.Errorf("running: %v", err)
	}
	// an installed release: only with --force
	s = r.spec(t)
	s.Release = Listed(nil, CDN, "7.3.4")
	s.LocalVersion, s.LocalSet = "-luks-clang", true
	if _, err := PlanInstall(s); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Errorf("installed: %v", err)
	}
	s.Force = true
	if p, err := PlanInstall(s); err != nil || len(p.Notes) == 0 {
		t.Errorf("--force: %v", err)
	}
	// modules only (a half-removed kernel) count too
	os.MkdirAll(filepath.Join(r.p.Modules, "7.3.8-luks-next"), 0o755)
	if _, err := PlanInstall(r.spec(t)); err == nil {
		t.Error("existing modules directory")
	}
	os.Remove(filepath.Join(r.p.Modules, "7.3.8-luks-next"))
	// a build directory lpm did not make
	build := filepath.Join(r.dir, "sources", "linux-7.3.8-build-luks-next")
	os.MkdirAll(build, 0o755)
	if _, err := PlanInstall(r.spec(t)); err == nil || !strings.Contains(err.Error(), "--build-dir") {
		t.Errorf("foreign build dir: %v", err)
	}
	os.WriteFile(filepath.Join(build, BuildMarker), nil, 0o644)
	if _, err := PlanInstall(r.spec(t)); err != nil {
		t.Errorf("lpm's build dir: %v", err)
	}
	// a source tree lpm did not unpack is left alone
	tree := filepath.Join(r.dir, "sources", "linux-7.3.8")
	os.MkdirAll(tree, 0o755)
	if p, _ := PlanInstall(r.spec(t)); p.SrcTree != tree+"-lpm" || !strings.Contains(kinds(p), "unpack") {
		t.Errorf("foreign tree: %s", p.SrcTree)
	}
	os.MkdirAll(tree+"-lpm", 0o755) // not lpm's either: refused, never deleted
	if _, err := PlanInstall(r.spec(t)); err == nil || !strings.Contains(err.Error(), "did not unpack") {
		t.Errorf("foreign -lpm tree: %v", err)
	}
	os.Remove(tree + "-lpm")
	os.WriteFile(filepath.Join(tree, TreeMarker), nil, 0o644)
	if p, _ := PlanInstall(r.spec(t)); p.SrcTree != tree || strings.Contains(kinds(p), "unpack") {
		t.Errorf("lpm's tree: %s %s", p.SrcTree, kinds(p))
	}
}

func TestInventoryAndSafety(t *testing.T) {
	r := newFakeRoot(t)
	r.kernel(t, "7.3.8-luks-next")
	r.kernel(t, "7.3.6-luks-next")
	r.kernel(t, "7.3.5-luks-next")
	os.MkdirAll(filepath.Join(r.p.Modules, "7.3.1-gone"), 0o755) // modules only
	st := &State{}
	now := time.Now()
	for i, rel := range []string{"7.3.8-luks-next", "7.3.6-luks-next", "7.3.5-luks-next"} {
		v, lv := VersionOfRelease(rel)
		st.Put(Record{Release: rel, Version: v, LocalVersion: lv, Installed: now.Add(-time.Duration(i) * time.Hour), Entry: "menuentry '" + rel + "' --id lpm-" + rel + " {\n\tlinux /vmlinuz-" + rel + "\n}\n"})
	}
	cfg := AddHook(grubCfg, "lpm-kernels.cfg")
	m := ParseMenu(cfg, "lpm-kernels.cfg", GrubFile(st.Entries()))
	inv, err := Inventory(r.p, st, m, "7.3.4-luks-next", "7.3.6-luks-next")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	byRel := map[string]*Installed{}
	for _, k := range inv {
		got = append(got, k.Release)
		byRel[k.Release] = k
	}
	if strings.Join(got, " ") != "7.3.8-luks-next 7.3.6-luks-next 7.3.5-luks-next 7.3.4-luks-clang 7.3.4-luks-next 7.3.1-gone" {
		t.Errorf("inventory %v", got)
	}
	next := byRel["7.3.4-luks-next"]
	if !next.Running || !next.InGrubCfg || next.Managed || !next.Image || next.Size < 1300 {
		t.Errorf("7.3.4-luks-next %+v", next)
	}
	if k := byRel["7.3.8-luks-next"]; !k.Managed || k.InGrubCfg || k.Running {
		t.Errorf("7.3.8 %+v", k)
	}
	if k := byRel["7.3.1-gone"]; k.Image || k.Modules == "" || len(k.Files) != 0 {
		t.Errorf("modules-only %+v", k)
	}
	// removal rules
	for rel, wantErr := range map[string]string{
		"7.3.4-luks-next":  "running",
		"7.3.6-luks-next":  "default",
		"7.3.4-luks-clang": "grub.cfg has a menu entry",
		"7.3.1-gone":       "not installed by lpm",
		"7.3.8-luks-next":  "",
	} {
		err := CheckRemove(byRel[rel], false)
		if (wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), wantErr)) {
			t.Errorf("%s: %v, want %q", rel, err, wantErr)
		}
	}
	if err := CheckRemove(byRel["7.3.1-gone"], true); err != nil {
		t.Errorf("--force: %v", err)
	}
	if err := CheckRemove(byRel["7.3.4-luks-next"], true); err == nil {
		t.Error("--force removes the running kernel")
	}
	// clean: keep 1 per local version, never running/default
	st.Put(Record{Release: "7.3.2-other", Version: "7.3.2", LocalVersion: "-other"})
	var gone []string
	for _, c := range CleanCandidates(st, 1, "7.3.4-luks-next", "7.3.8-luks-next") {
		gone = append(gone, c.Release)
	}
	if strings.Join(gone, " ") != "7.3.5-luks-next" { // 7.3.8 default (not counted), 7.3.6 kept, 7.3.5 goes; -other kept
		t.Errorf("clean %v", gone)
	}
	gone = nil
	for _, c := range CleanCandidates(st, 1, "7.3.5-luks-next", "") {
		gone = append(gone, c.Release)
	}
	if strings.Join(gone, " ") != "7.3.6-luks-next" { // 7.3.8 kept, 7.3.5 running
		t.Errorf("clean with 7.3.5 running %v", gone)
	}
}

func TestState(t *testing.T) {
	p := filepath.Join(t.TempDir(), "kernel", "kernels.json")
	st, err := LoadState(p)
	if err != nil || len(st.Kernels) != 0 {
		t.Fatal(st, err)
	}
	st.Put(Record{Release: "7.3.6-a", Version: "7.3.6", LocalVersion: "-a", Fragments: []string{"/f"}})
	st.Put(Record{Release: "7.3.8-a", Version: "7.3.8", LocalVersion: "-a"})
	st.Put(Record{Release: "6.18.67-b", Version: "6.18.67", LocalVersion: "-b", Track: "longterm"})
	st.Put(Record{Release: "7.3.6-a", Version: "7.3.6", LocalVersion: "-a", BuildDir: "/b"}) // replaces
	if err := st.Save(p); err != nil {
		t.Fatal(err)
	}
	st2, err := LoadState(p)
	if err != nil {
		t.Fatal(err)
	}
	var rels []string
	for _, r := range st2.Kernels {
		rels = append(rels, r.Release)
	}
	if strings.Join(rels, " ") != "7.3.8-a 7.3.6-a 6.18.67-b" || st2.Find("7.3.6-a").BuildDir != "/b" || st2.Find("7.3.6-a").Fragments != nil {
		t.Errorf("state %v", st2.Kernels)
	}
	var newest []string
	for _, r := range st2.Newest() {
		newest = append(newest, r.Release)
	}
	if strings.Join(newest, " ") != "7.3.8-a 6.18.67-b" {
		t.Errorf("newest %v", newest)
	}
	st2.Remove("7.3.8-a")
	if st2.Find("7.3.8-a") != nil || len(st2.Kernels) != 2 {
		t.Error("Remove")
	}
}

func TestSettings(t *testing.T) {
	s := DefaultSettings("/c", "/d")
	src := `
source_dir = "/sources"
build_root = "builds"
track = "longterm"
localversion = "-luks-next"
fragments = ["kernel-next.config", "/abs/clang.config"]
llvm = true
jobs = 4
make_args = ["KCFLAGS=-march=native"]
initramfs = "mkinitramfs-luks {REL}"
cmdline = "root=/dev/sda1"
keep = 3
snapshot = false
verify = "sha256"
`
	if err := ParseSettings(src, "/etc/lpm", &s); err != nil {
		t.Fatal(err)
	}
	if s.SourceDir != "/sources" || s.BuildRoot != "/etc/lpm/builds" || s.Track != "longterm" || !s.LocalSet || s.LocalVersion != "-luks-next" ||
		strings.Join(s.Fragments, ",") != "/etc/lpm/kernel-next.config,/abs/clang.config" || s.LLVM != "yes" || s.Jobs != 4 ||
		s.MakeArgs[0] != "KCFLAGS=-march=native" || s.Initramfs != "mkinitramfs-luks {REL}" || s.Keep != 3 || s.Snapshot || s.Verify != "sha256" {
		t.Errorf("%+v", s)
	}
	for _, bad := range []string{"unknown = 1", "[table]\nx = 1", "track = \"lts\"", "llvm = \"maybe\"", "keep = 0", "verify = \"none\"",
		"fragments = \"a\"", "localversion = \"luks\"", "jobs = \"4\"", "snapshot = 1", "grub_file = \"\""} {
		s := DefaultSettings("/c", "/d")
		if err := ParseSettings(bad, "/", &s); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	s = DefaultSettings("/c", "/d")
	if err := ParseSettings(`localversion = ""`, "/", &s); err != nil || !s.LocalSet || s.LocalVersion != "" {
		t.Errorf("empty localversion: %v %+v", err, s)
	}
	if got := HookCommand("mkinitramfs-luks {REL} && echo {rel}", "7.3.8-luks-next"); got != "mkinitramfs-luks 7.3.8-luks-next && echo 7.3.8-luks-next" {
		t.Errorf("hook %q", got)
	}
	if got := HookCommand("x {REL}", "7.3.8;rm -rf /"); got != "x '7.3.8;rm -rf /'" {
		t.Errorf("hook quoting %q", got)
	}
	// the template parses (comments only) and names every key
	tmpl := DefaultSettings("/c", "/d").Template()
	s = DefaultSettings("/c", "/d")
	if err := ParseSettings(tmpl, "/", &s); err != nil {
		t.Error(err)
	}
	for _, k := range SettingsKeys {
		if !strings.Contains(tmpl, "# "+k+" = ") {
			t.Errorf("template lacks %s", k)
		}
	}
}
