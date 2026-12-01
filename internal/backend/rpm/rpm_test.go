package rpm

import (
	"strings"
	"testing"
)

const primary = `<?xml version="1.0" encoding="UTF-8"?>
<metadata xmlns="http://linux.duke.edu/metadata/common" xmlns:rpm="http://linux.duke.edu/metadata/rpm" packages="2">
<package type="rpm">
  <name>jq</name><arch>x86_64</arch>
  <version epoch="0" ver="1.8.2" rel="5.fc45"/>
  <checksum type="sha256" pkgid="YES">deadbeef</checksum>
  <summary>Command-line JSON processor</summary>
  <size package="200000" installed="500000" archive="0"/>
  <location href="Packages/j/jq-1.8.2-5.fc45.x86_64.rpm"/>
  <format>
    <rpm:license>MIT</rpm:license>
    <rpm:sourcerpm>jq-1.8.2-5.fc45.src.rpm</rpm:sourcerpm>
    <rpm:provides><rpm:entry name="jq" flags="EQ" epoch="0" ver="1.8.2" rel="5.fc45"/></rpm:provides>
    <rpm:requires>
      <rpm:entry name="rpmlib(CompressedFileNames)" flags="LE" epoch="0" ver="3.0.4" rel="1"/>
      <rpm:entry name="libc.so.6()(64bit)"/>
      <rpm:entry name="oniguruma" flags="GE" epoch="1" ver="6.9"/>
      <rpm:entry name="(python3 or python2)"/>
      <rpm:entry name="(foo if bar)"/>
    </rpm:requires>
    <file>/usr/bin/jq</file>
  </format>
</package>
<package type="rpm">
  <name>jq</name><arch>i686</arch>
  <version epoch="0" ver="1.8.2" rel="5.fc45"/>
  <location href="x"/>
</package>
</metadata>`

func TestParsePrimary(t *testing.T) {
	ps, err := ParsePrimary(strings.NewReader(primary), map[string]bool{"x86_64": true, "noarch": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 {
		t.Fatalf("arch filter: got %d", len(ps))
	}
	p := ps[0]
	if p.Version != "1.8.2-5.fc45" || p.Checksum != "sha256:deadbeef" || p.Origin != "jq-1.8.2-5.fc45" {
		t.Fatalf("%+v", p)
	}
	if len(p.Depends) != 3 {
		t.Fatalf("depends %v (rpmlib and conditional deps must be dropped)", p.Depends)
	}
	if p.Depends[1][0].Version != "1:6.9" {
		t.Errorf("epoch: %v", p.Depends[1])
	}
	if len(p.Depends[2]) != 2 || p.Depends[2][1].Name != "python2" {
		t.Errorf("rich or-dep: %v", p.Depends[2])
	}
	if !p.ProvidesFile("/usr/bin/jq") {
		t.Error("file list missing")
	}
	found := false
	for _, k := range p.ProvideKeys() {
		if k == "/usr/bin/jq" {
			found = true
		}
	}
	if !found {
		t.Error("file paths must be provide keys")
	}
}
