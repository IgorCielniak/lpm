package kernel

import (
	"strings"
	"testing"
)

const baseConfig = `#
# Automatically generated file; DO NOT EDIT.
#
CONFIG_CC_IS_GCC=y
CONFIG_LOCALVERSION="-luks"
# CONFIG_LOCALVERSION_AUTO is not set
CONFIG_MODULES=y
CONFIG_KVM=m
# CONFIG_CFI is not set
CONFIG_HZ=1000
CONFIG_DEBUG_INFO=y
`

func TestParseFragment(t *testing.T) {
	f, err := ParseFragment("next.config", []byte("# hardening\nCONFIG_CFI=y\n\n# CONFIG_DEBUG_INFO is not set\nCONFIG_HZ=300\nCONFIG_LOCALVERSION=\"-next\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Assign{{"CFI", "y", "next.config:2"}, {"DEBUG_INFO", "n", "next.config:4"}, {"HZ", "300", "next.config:5"}, {"LOCALVERSION", `"-next"`, "next.config:6"}}
	if len(f.Assigns) != len(want) {
		t.Fatalf("%v", f.Assigns)
	}
	for i := range want {
		if f.Assigns[i] != want[i] {
			t.Errorf("%d: %v, want %v", i, f.Assigns[i], want[i])
		}
	}
	for _, bad := range []string{"CFI=y\n", "CONFIG_X=\n", "make olddefconfig\n", "# only comments\n"} {
		if _, err := ParseFragment("bad", []byte(bad)); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestMergeLikeMergeConfig(t *testing.T) {
	f1, _ := ParseFragment("a", []byte("CONFIG_CFI=y\n# CONFIG_DEBUG_INFO is not set\nCONFIG_NEW_THING=y\nCONFIG_HZ=300\n"))
	f2, _ := ParseFragment("b", []byte("CONFIG_HZ=1000\nCONFIG_KVM=y\n"))
	assigns, notes := Flatten([]*Fragment{f1, f2}, LocalVersionAssign("-luks-next"))
	if len(notes) != 1 || !strings.Contains(notes[0], "CONFIG_HZ=300 (a:4) is redefined as 1000 by b:1") {
		t.Errorf("notes %v", notes)
	}
	merged := string(Merge([]byte(baseConfig), assigns))
	for _, want := range []string{"CONFIG_CFI=y\n", "# CONFIG_DEBUG_INFO is not set\n", "CONFIG_HZ=1000\n", "CONFIG_KVM=y\n",
		"CONFIG_LOCALVERSION=\"-luks-next\"\n", "# lpm kernel: from the fragments\nCONFIG_NEW_THING=y\n"} {
		if !strings.Contains(merged, want) {
			t.Errorf("merged lacks %q:\n%s", want, merged)
		}
	}
	for _, gone := range []string{"# CONFIG_CFI is not set", "CONFIG_DEBUG_INFO=y", "CONFIG_KVM=m", `"-luks"`, "CONFIG_HZ=300"} {
		if strings.Contains(merged, gone) {
			t.Errorf("merged still has %q", gone)
		}
	}
	// in place: the order of the base stays
	if strings.Index(merged, "CONFIG_CFI=y") > strings.Index(merged, "CONFIG_HZ=1000") {
		t.Error("CONFIG_CFI moved")
	}
	v := Values([]byte(merged))
	if v["CFI"] != "y" || v["DEBUG_INFO"] != "n" || StringValue(v["LOCALVERSION"]) != "-luks-next" {
		t.Errorf("values %v", v)
	}
}

func TestUnmetAndDiff(t *testing.T) {
	f, _ := ParseFragment("frag", []byte("CONFIG_CFI=y\n# CONFIG_DEBUG_INFO is not set\nCONFIG_GONE=y\n# CONFIG_ABSENT is not set\nCONFIG_LOCALVERSION=\"-x\"\n"))
	final := Values([]byte("CONFIG_CFI=y\nCONFIG_DEBUG_INFO=y\nCONFIG_LOCALVERSION=\"-x\"\n"))
	unmet := Unmet(final, f.Assigns)
	if len(unmet) != 2 || !strings.Contains(unmet[0], "CONFIG_DEBUG_INFO: asked for not set (frag:2), the configuration has y") ||
		!strings.Contains(unmet[1], "CONFIG_GONE: asked for y (frag:3), the configuration has not set") {
		t.Errorf("unmet %q", unmet)
	}
	base := Values([]byte(baseConfig))
	after := Values([]byte(strings.Replace(strings.Replace(baseConfig, "CONFIG_KVM=m", "CONFIG_KVM=y", 1), "CONFIG_DEBUG_INFO=y\n", "", 1) + "CONFIG_ADDED=y\n# CONFIG_QUIET is not set\n"))
	var got []string
	for _, c := range Diff(base, after) {
		got = append(got, c.String())
	}
	want := []string{"-DEBUG_INFO y", "+ADDED y", " KVM m -> y"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("diff %q, want %q", got, want)
	}
}

func TestMakeArgv(t *testing.T) {
	got := strings.Join(MakeArgv("/sources/linux-7.3.8", "/sources/b", true, []string{"KCFLAGS=-march=native"}, 4), " ")
	if got != "make -C /sources/linux-7.3.8 O=/sources/b LOCALVERSION= LLVM=1 KCFLAGS=-march=native -j4" {
		t.Errorf("build: %s", got)
	}
	got = strings.Join(MakeArgv("/s", "/b", false, nil, 0, "olddefconfig"), " ")
	if got != "make -C /s O=/b LOCALVERSION= olddefconfig" {
		t.Errorf("olddefconfig: %s", got)
	}
}
