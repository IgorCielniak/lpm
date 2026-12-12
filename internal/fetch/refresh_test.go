package fetch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMetaRefresh: a download answered with a web page whose meta refresh
// names the file (SourceForge, to HTTP/2 clients) follows it; a page
// without one, or refreshing in a loop, is an error that says so; a URL
// naming a page downloads the page.
func TestMetaRefresh(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := func(body string) { w.Header().Set("Content-Type", "text/html; charset=utf-8"); w.Write([]byte(body)) }
		switch r.URL.Path {
		case "/f.tar.xz":
			page(`<html><head><meta http-equiv="refresh" content="5; url=/real/f.tar.xz?ts=1&amp;use_mirror=x"></head></html>`)
		case "/real/f.tar.xz":
			if r.URL.Query().Get("use_mirror") != "x" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write([]byte("the file"))
		case "/nometa.tar.xz":
			page("<html>no refresh</html>")
		case "/loop.tar.xz":
			page(`<meta http-equiv="refresh" content="0; url=/loop.tar.xz">`)
		case "/index.html":
			page("<html>a page</html>")
		}
	}))
	defer srv.Close()
	c := New()
	dir := t.TempDir()
	get := func(name string) (string, error) {
		dest := filepath.Join(dir, strings.ReplaceAll(name, "/", "_"))
		_, err := c.Fetch(context.Background(), []string{srv.URL + "/" + name}, dest, Opts{})
		b, _ := os.ReadFile(dest)
		return string(b), err
	}
	if b, err := get("f.tar.xz"); err != nil || b != "the file" {
		t.Errorf("through the refresh: %q %v", b, err)
	}
	for _, n := range []string{"nometa.tar.xz", "loop.tar.xz"} {
		if _, err := get(n); err == nil || !strings.Contains(err.Error(), "a web page") {
			t.Errorf("%s: %v", n, err)
		}
	}
	if b, err := get("index.html"); err != nil || b != "<html>a page</html>" {
		t.Errorf("a page asked for: %q %v", b, err)
	}
}
