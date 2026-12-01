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

func TestStallDetection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		select { // then go silent
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer srv.Close()
	c := New()
	c.Retries = 0
	c.StallTimeout = 300 * time.Millisecond
	start := time.Now()
	_, err := c.Fetch(context.Background(), []string{srv.URL + "/x"}, filepath.Join(t.TempDir(), "x"), Opts{})
	if !errors.Is(err, ErrStalled) {
		t.Fatalf("want ErrStalled, got %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("stall not detected promptly: %s", d)
	}
}

func TestFetchMirrorFallbackAndChecksum(t *testing.T) {
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("hello")) }))
	defer good.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", 500) }))
	defer bad.Close()
	c := New()
	c.Retries = 0
	dest := filepath.Join(t.TempDir(), "f")
	sum := "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if _, err := c.Fetch(context.Background(), []string{bad.URL, good.URL}, dest, Opts{Checksum: sum}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); string(b) != "hello" {
		t.Fatalf("%q", b)
	}
	changed, err := c.Fetch(context.Background(), []string{bad.URL}, dest, Opts{Checksum: sum})
	if err != nil || changed {
		t.Fatalf("cached file with matching checksum should be reused: %v %v", changed, err)
	}
	if _, err := c.Fetch(context.Background(), []string{good.URL}, dest+"2", Opts{Checksum: "sha256:00"}); err == nil {
		t.Fatal("checksum mismatch accepted")
	}
}
