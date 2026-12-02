package fetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOffline(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Write([]byte("data"))
	}))
	defer srv.Close()
	ctx := context.Background()
	c := New()
	c.Offline = true
	dest := filepath.Join(t.TempDir(), "f")
	if _, err := c.Fetch(ctx, []string{srv.URL + "/f"}, dest, Opts{}); !errors.Is(err, ErrOffline) {
		t.Fatalf("uncached fetch: %v", err)
	}
	if _, err := c.GetBytes(ctx, []string{srv.URL}); !errors.Is(err, ErrOffline) {
		t.Fatalf("GetBytes: %v", err)
	}
	if _, err := c.Get(ctx, srv.URL, nil); !errors.Is(err, ErrOffline) {
		t.Fatalf("Get: %v", err)
	}
	os.WriteFile(dest, []byte("data"), 0o644)
	if _, err := c.Fetch(ctx, []string{srv.URL + "/f"}, dest, Opts{Conditional: true}); err != nil {
		t.Fatalf("cached fetch: %v", err)
	}
	sum := "sha256:3a6eb0790f39ac87c94f3856b2dd2c5d110e6811602261a9a923d3bb23adc8b7" // "data"
	if _, err := c.Fetch(ctx, []string{srv.URL + "/f"}, dest, Opts{Checksum: sum}); err != nil {
		t.Fatalf("cached checksummed fetch: %v", err)
	}
	if _, err := c.Fetch(ctx, []string{srv.URL + "/f"}, dest, Opts{Checksum: "sha256:00"}); !errors.Is(err, ErrOffline) {
		t.Fatalf("bad cached checksum: %v", err)
	}
	if hits != 0 {
		t.Fatalf("offline client made %d requests", hits)
	}
}

func TestProxyAndTimeout(t *testing.T) {
	var sawHost string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawHost = r.URL.Host
		w.Write([]byte("via proxy"))
	}))
	defer proxy.Close()
	c := New()
	if err := c.SetProxy(proxy.URL); err != nil {
		t.Fatal(err)
	}
	c.SetTimeout(5 * time.Second)
	b, err := c.GetBytes(context.Background(), []string{"http://example.invalid/x"})
	if err != nil || string(b) != "via proxy" || sawHost != "example.invalid" {
		t.Fatalf("proxy not used: %q %v %q", b, err, sawHost)
	}
	if c.StallTimeout != 5*time.Second {
		t.Fatal("stall timeout not set")
	}
	if err := c.SetProxy("::bad"); err == nil {
		t.Fatal("bad proxy accepted")
	}
}
