package deb

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/IgorCielniak/getod/internal/archive"
	"github.com/IgorCielniak/getod/internal/backend"
	"github.com/IgorCielniak/getod/internal/pkg"
)

func parseSeq(r io.Reader) []*pkg.Package {
	var out []*pkg.Package
	ParseStanzas(r, func(s Stanza) {
		if p := stanzaToPkg(s); p != nil {
			out = append(out, p)
		}
	})
	return out
}

func parseChunked(t *testing.T, r io.Reader, chunk int) []*pkg.Package {
	out, err := backend.ParseChunked(r, []byte("\n\n"), chunk, func(b []byte) ([]*pkg.Package, error) {
		return parseSeq(bytes.NewReader(b)), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestChunkedStanzas(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&b, "Package: p%d\nVersion: 1.%d\nArchitecture: amd64\nDepends: libc6 (>= 2.%d), a | b\nDescription: thing %d\n long text\n .\n more\nFilename: pool/p%d.deb\nSize: %d\n\n", i, i, i, i, i, i)
	}
	doc := b.String()
	want := parseSeq(strings.NewReader(doc))
	if len(want) != 200 {
		t.Fatalf("sequential parsed %d", len(want))
	}
	for _, chunk := range []int{8, 300, 5000, 1 << 20} {
		if got := parseChunked(t, strings.NewReader(doc), chunk); !reflect.DeepEqual(got, want) {
			t.Fatalf("chunk %d: %d vs %d packages", chunk, len(got), len(want))
		}
	}
	// real metadata: GETOD_DEB_PACKAGES=/path/to/Packages.xz
	if p := os.Getenv("GETOD_DEB_PACKAGES"); p != "" {
		open := func() io.Reader {
			f, err := os.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			r, err := archive.Decompress(f)
			if err != nil {
				t.Fatal(err)
			}
			data, _ := io.ReadAll(r)
			return bytes.NewReader(data)
		}
		seq, par := parseSeq(open()), parseChunked(t, open(), 4<<20)
		if len(seq) == 0 || !reflect.DeepEqual(seq, par) {
			t.Fatalf("real metadata differs: %d vs %d", len(seq), len(par))
		}
		t.Logf("%d packages identical", len(seq))
	}
}
