package rpm

import (
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/pkg"
)

func parseFile(t *testing.T, path string, fn func(r interface{ Read([]byte) (int, error) }) ([]*pkg.Package, error)) ([]*pkg.Package, time.Duration) {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, _ := archive.Decompress(f)
	start := time.Now()
	ps, err := fn(r)
	if err != nil {
		t.Fatal(err)
	}
	return ps, time.Since(start)
}

// TestFastParserMatches compares the fast scanner with encoding/xml on real
// metadata (set LPM_PRIMARY to a primary.xml.* file).
func TestFastParserMatches(t *testing.T) {
	p := os.Getenv("LPM_PRIMARY")
	if p == "" {
		t.Skip("set LPM_PRIMARY")
	}
	arches := map[string]bool{"x86_64": true, "noarch": true, "aarch64": true}
	slow, ds := parseFile(t, p, func(r interface{ Read([]byte) (int, error) }) ([]*pkg.Package, error) {
		return parsePrimaryStd(r, arches)
	})
	fast, df := parseFile(t, p, func(r interface{ Read([]byte) (int, error) }) ([]*pkg.Package, error) {
		return parsePrimaryFast(r, arches)
	})
	t.Logf("encoding/xml: %d pkgs in %s; scanner: %d pkgs in %s", len(slow), ds, len(fast), df)
	if len(slow) != len(fast) {
		t.Fatalf("count mismatch")
	}
	for i := range slow {
		if !reflect.DeepEqual(slow[i], fast[i]) {
			t.Fatalf("package %d differs:\n%+v\n%+v", i, *slow[i], *fast[i])
		}
	}
}

func TestScannerEdgeCases(t *testing.T) {
	doc := `<?xml version="1.0"?><!-- c > c --><metadata xmlns:rpm="x"><package type="rpm">` +
		`<name>a&amp;b</name><arch>noarch</arch><version epoch="0" ver="1" rel="2"/>` +
		`<summary><![CDATA[x <y>]]></summary><format><rpm:requires>` +
		`<rpm:entry name="(foo &gt;= 1 or bar)"/><rpm:entry name='q>r'/></rpm:requires></format></package></metadata>`
	ps, err := parsePrimaryFast(strings.NewReader(doc), nil)
	if err != nil || len(ps) != 1 {
		t.Fatalf("%v %v", ps, err)
	}
	p := ps[0]
	if p.Name != "a&b" || p.Description != "x <y>" || p.Version != "1-2" {
		t.Fatalf("%+v", p)
	}
	if len(p.Depends) != 2 || len(p.Depends[0]) != 2 || p.Depends[1][0].Name != "q>r" {
		t.Fatalf("deps %v", p.Depends)
	}
}
