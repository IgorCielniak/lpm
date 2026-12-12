package hostcmd

import "testing"

func TestArchiveVersion(t *testing.T) {
	for name, want := range map[string][2]string{
		"bluez-5.88.tar.xz":                   {"bluez", "5.88"},
		"libX11-1.8.12.tar.xz":                {"libX11", "1.8.12"},
		"SPIRV-LLVM-Translator-23.1.3.tar.gz": {"SPIRV-LLVM-Translator", "23.1.3"},
		"LVM2.2.03.44.tgz":                    {"LVM2", "2.03.44"}, // a dot before the version
		"btrfs-progs-v7.3.tar.xz":             {"btrfs-progs", "7.3"},
		"Python-3.14.7.tar.xz":                {"Python", "3.14.7"},
		"tzdata2026a.tar.gz":                  {"", ""},
	} {
		m := archiveVersionRE.FindStringSubmatch(name)
		got := [2]string{}
		if m != nil {
			got = [2]string{m[1], m[2]}
		}
		if got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

func TestLookupNames(t *testing.T) {
	if got := lookupNames("perl-xml-parser", "XML-Parser-2.61.tar.gz"); len(got) != 3 || got[2] != "perl-XML-Parser" {
		t.Errorf("a Perl module: %q", got)
	}
	if got := lookupNames("harfbuzz-gir", "harfbuzz-15.1.0.tar.xz"); len(got) != 2 || got[1] != "harfbuzz" {
		t.Errorf("harfbuzz-gir: %q", got)
	}
}
