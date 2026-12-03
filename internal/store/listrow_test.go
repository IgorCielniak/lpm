package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/getod/internal/config"
)

func TestInstalledList(t *testing.T) {
	p := config.Paths{Data: t.TempDir()}
	dir := p.StoreDir("x")
	os.MkdirAll(dir, 0o755)
	if _, ok := InstalledList(p, "x"); ok {
		t.Fatal("missing file must report !ok")
	}
	data := "a\t1.0\te\t1700000000\nb\t2.0\td\nc\t3.0\n\n"
	os.WriteFile(filepath.Join(dir, "installed.tsv"), []byte(data), 0o644)
	rows, ok := InstalledList(p, "x")
	if !ok || len(rows) != 3 {
		t.Fatalf("rows %v ok %v", rows, ok)
	}
	if r := rows[0]; r.Name != "a" || r.Version != "1.0" || !r.Explicit || r.Time.Unix() != 1700000000 {
		t.Fatalf("a: %+v", r)
	}
	if r := rows[1]; r.Name != "b" || r.Explicit || !r.Time.IsZero() {
		t.Fatalf("b: %+v", r)
	}
	if r := rows[2]; r.Version != "3.0" {
		t.Fatalf("c: %+v", r)
	}
	if v := InstalledVersions(p, "x"); v["a"] != "1.0" || v["b"] != "2.0" {
		t.Fatalf("versions %v", v)
	}
}
