package gentoo

import (
	"archive/tar"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/pkg"
)

func tarOf(t *testing.T, files map[string]string, links map[string]string) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, n := range sortedKeys(files) {
		body := files[n]
		h := &tar.Header{Name: n, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}
		if strings.HasSuffix(n, "/") {
			h.Typeflag, h.Mode, h.Size = tar.TypeDir, 0o755, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	for _, n := range sortedKeys(links) {
		tw.WriteHeader(&tar.Header{Name: n, Typeflag: tar.TypeSymlink, Linkname: links[n], Mode: 0o777})
	}
	tw.Close()
	return b.Bytes()
}

func sortedKeys(m map[string]string) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	for i := range ks {
		for j := i + 1; j < len(ks); j++ {
			if ks[j] < ks[i] {
				ks[i], ks[j] = ks[j], ks[i]
			}
		}
	}
	return ks
}

const testEnv = `declare -x USE="foo bar"
declare -- PV="1.2.3"
declare -- PVR="1.2.3-r1"
declare -- IUSE="+foo baz"
declare -x LC_CTYPE="xx_XX.utf8"
declare -x LANG="xx_XX.utf8"
declare -x ABI="amd64"
declare -x LIBDIR_amd64="lib64"
declare -x CATEGORY="app-misc"
declare -x PF="tool-1.2.3-r1"
pkg_preinst () {
    [[ -f ${ED}${TROOT}/usr/bin/tool && -L ${ED}${TROOT}/usr/bin/t ]] && PRE_SAW=image;
    false || die "a check failed";
    PRE_AFTER_DIE=yes
}
pkg_config () {
    echo "config $EBUILD_PHASE_FUNC" >> "$OUT"
}
pkg_postinst () {
    echo "postinst REPLACING=${REPLACING_VERSIONS}" > "$OUT";
    use foo && echo "use foo" >> "$OUT";
    use baz || echo "no baz" >> "$OUT";
    use !baz && echo "not baz" >> "$OUT";
    in_iuse baz && echo "iuse baz" >> "$OUT";
    has_version app-shells/bash && echo "has bash" >> "$OUT";
    has_version '>=app-shells/bash-5:0' && echo "has bash atom" >> "$OUT";
    has_version dev-libs/nothing || echo "no nothing" >> "$OUT";
    echo "best $(best_version app-shells/bash)" >> "$OUT";
    echo "cut $(ver_cut 1-2) $(ver_cut 3) $(ver_cut 2- 4.5.6)" >> "$OUT";
    echo "rs $(ver_rs 1 _) $(ver_rs 1-2 '' 7.8.9)" >> "$OUT";
    ver_test 1.10 -gt 1.9 && echo "vt gt" >> "$OUT";
    ver_test 2.0 -lt 1.9 || echo "vt not lt" >> "$OUT";
    echo "root=$ROOT eroot=$EROOT" >> "$OUT";
    echo "libdir $(get_libdir) lc=${LC_CTYPE-unset}" >> "$OUT";
    echo "preinst ${PRE_SAW-} ${PRE_AFTER_DIE-} D=${D-unset} phase=$EBUILD_PHASE_FUNC" >> "$OUT";
    elog "logged"
}
pkg_prerm () {
    echo "prerm ${REPLACED_BY_VERSION}" >> "$OUT"
}
`

// buildGPKG writes a GPKG with metadata (bzip2'ed environment) and an image.
func buildGPKG(t *testing.T, dir string) string {
	if _, err := exec.LookPath("bzip2"); err != nil {
		t.Skip("needs bzip2 to build the fixture")
	}
	cmd := exec.Command("bzip2", "-c")
	cmd.Stdin = strings.NewReader(testEnv)
	envBz, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	meta := tarOf(t, map[string]string{
		"metadata/":                "",
		"metadata/CATEGORY":        "app-misc\n",
		"metadata/PF":              "tool-1.2.3-r1\n",
		"metadata/SLOT":            "0\n",
		"metadata/USE":             "foo bar\n",
		"metadata/DEFINED_PHASES":  "compile install preinst postinst prerm config\n",
		"metadata/environment.bz2": string(envBz),
	}, nil)
	image := tarOf(t, map[string]string{
		"image/":                  "",
		"image/usr/":              "",
		"image/usr/bin/":          "",
		"image/usr/bin/tool":      "#!/bin/sh\necho tool\n",
		"image/usr/share/":        "",
		"image/usr/share/tool/":   "",
		"image/usr/share/tool/db": "data",
	}, map[string]string{"image/usr/bin/t": "tool"})
	outer := tarOf(t, map[string]string{
		"tool-1.2.3-r1/gpkg-1":       "gpkg-1",
		"tool-1.2.3-r1/metadata.tar": string(meta),
		"tool-1.2.3-r1/image.tar":    string(image),
	}, nil)
	p := filepath.Join(dir, "tool-1.2.3-r1.gpkg.tar")
	os.WriteFile(p, outer, 0o644)
	return p
}

func TestVDBAndPhases(t *testing.T) {
	dir := t.TempDir()
	file := buildGPKG(t, dir)
	root := filepath.Join(dir, "root")
	ex, err := Backend{}.Extract(nil, nil, &pkg.Package{Name: "app-misc/tool", Version: "1.2.3-r1"}, file, root)
	if err != nil {
		t.Fatal(err)
	}
	vdb := filepath.Join(root, "var/db/pkg/app-misc/tool-1.2.3-r1")
	for _, f := range []string{"CATEGORY", "PF", "SLOT", "USE", "environment.bz2", "CONTENTS", "COUNTER"} {
		if _, err := os.Stat(filepath.Join(vdb, f)); err != nil {
			t.Errorf("vdb lacks %s", f)
		}
	}
	contents, _ := os.ReadFile(filepath.Join(vdb, "CONTENTS"))
	for _, want := range []string{"dir /usr/bin\n", "obj /usr/bin/tool ", "sym /usr/bin/t -> tool ", "obj /usr/share/tool/db 8d777f385d3dfec8815d20f7496026dc "} {
		if !strings.Contains(string(contents), want) {
			t.Errorf("CONTENTS lacks %q:\n%s", want, contents)
		}
	}
	if strings.Contains(string(contents), "var/db/pkg") {
		t.Error("CONTENTS lists the vdb itself")
	}
	owned := map[string]bool{}
	for _, e := range ex.Entries {
		owned[e.Path] = e.Kind == archive.KFile
	}
	if !owned["var/db/pkg/app-misc/tool-1.2.3-r1/CONTENTS"] || !owned["usr/bin/tool"] {
		t.Errorf("entries: %v", ex.Entries)
	}
	if len(ex.Scripts) != 3 || ex.Scripts[0].Phase != "post-install" || ex.Scripts[1].Phase != "pre-remove" || ex.Scripts[2].Phase != "config" {
		t.Fatalf("scripts: %+v", ex.Scripts)
	}

	// run pkg_postinst as lpm would on an upgrade from 1.2.0
	fakeVDB := filepath.Join(dir, "vdb")
	os.MkdirAll(filepath.Join(fakeVDB, "app-shells/bash-5.2_p37"), 0o755)
	// the package's CONTENTS, with paths into the test root (the image for
	// pkg_preinst is made from it)
	os.MkdirAll(filepath.Join(fakeVDB, "app-misc/tool-1.2.3-r1"), 0o755)
	os.WriteFile(filepath.Join(fakeVDB, "app-misc/tool-1.2.3-r1/CONTENTS"), []byte(
		"dir "+root+"/usr\ndir "+root+"/usr/bin\nobj "+root+"/usr/bin/tool 0123 1\nsym "+root+"/usr/bin/t -> tool 1\n"), 0o644)
	out := filepath.Join(dir, "out")
	script := filepath.Join(dir, "postinst")
	os.WriteFile(script, []byte(ex.Scripts[0].Body), 0o755)
	cmd := exec.Command("bash", script, "1.2.0")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "OUT=" + out, "__lpm_vdb=" + fakeVDB, "TROOT=" + root}
	if b, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(b), "* logged") || strings.Contains(string(b), "setlocale") ||
		!strings.Contains(string(b), "a check failed (ignored)") {
		t.Fatalf("pkg_postinst: %v\n%s", err, b)
	}
	got, _ := os.ReadFile(out)
	want := `postinst REPLACING=1.2.0
use foo
no baz
not baz
iuse baz
has bash
has bash atom
no nothing
best app-shells/bash-5.2_p37
cut 1.2 3 5.6
rs 1_2.3 789
vt gt
vt not lt
root=/ eroot=/
libdir lib64 lc=unset
preinst image yes D=unset phase=pkg_postinst
`
	if string(got) != want {
		t.Errorf("pkg_postinst wrote:\n%s\nwant:\n%s", got, want)
	}
	os.WriteFile(script, []byte(ex.Scripts[1].Body), 0o755)
	cmd = exec.Command("bash", script, "1.3.0")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "OUT=" + out}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pkg_prerm: %v\n%s", err, b)
	}
	got, _ = os.ReadFile(out)
	if !strings.HasSuffix(string(got), "prerm 1.3.0\n") {
		t.Errorf("pkg_prerm wrote:\n%s", got)
	}
	os.WriteFile(script, []byte(ex.Scripts[2].Body), 0o755)
	cmd = exec.Command("bash", script)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "OUT=" + out}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pkg_config: %v\n%s", err, b)
	}
	if got, _ = os.ReadFile(out); !strings.HasSuffix(string(got), "config pkg_config\n") {
		t.Errorf("pkg_config wrote:\n%s", got)
	}
}
