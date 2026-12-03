package osv

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/IgorCielniak/getod/internal/fetch"
	"github.com/IgorCielniak/getod/internal/version"
)

const rec1 = `{"id":"DEBIAN-CVE-2025-1","modified":"m1","details":"A heap overflow in jq. More text here.",
 "upstream":["CVE-2025-1"],
 "affected":[
  {"package":{"name":"jq","ecosystem":"Debian:12"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"1.6-2.1+deb12u1"}]}]},
  {"package":{"name":"jq","ecosystem":"Debian:13"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"1.7.1-6+deb13u1"}]}],
   "ecosystem_specific":{"urgency":"low"}}]}`

const rec2 = `{"id":"DSA-1-1","modified":"m2","summary":"jq security update","aliases":["CVE-2025-2"],
 "affected":[{"package":{"name":"jq","ecosystem":"Debian:13"},"ranges":[{"type":"ECOSYSTEM","events":[{"introduced":"0"},{"fixed":"1.7.1-5"},{"introduced":"1.7.1-6"},{"fixed":"1.7.1-9"}]}]}]}`

func server(t *testing.T, gets *atomic.Int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/querybatch":
			b, _ := io.ReadAll(r.Body)
			var req struct {
				Queries []struct {
					Package   struct{ Name, Ecosystem string }
					Version   string
					PageToken string `json:"page_token"`
				}
			}
			if err := json.Unmarshal(b, &req); err != nil {
				t.Errorf("bad request: %v", err)
			}
			var res []map[string]any
			for _, q := range req.Queries {
				switch {
				case q.Package.Name == "jq" && q.PageToken == "":
					res = append(res, map[string]any{"vulns": []map[string]string{{"id": "DEBIAN-CVE-2025-1", "modified": "m1"}},
						"next_page_token": "p2"})
				case q.Package.Name == "jq" && q.PageToken == "p2":
					res = append(res, map[string]any{"vulns": []map[string]string{{"id": "DSA-1-1", "modified": "m2"}}})
				default:
					res = append(res, map[string]any{})
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"results": res})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/vulns/"):
			gets.Add(1)
			switch strings.TrimPrefix(r.URL.Path, "/v1/vulns/") {
			case "DEBIAN-CVE-2025-1":
				io.WriteString(w, rec1)
			case "DSA-1-1":
				io.WriteString(w, rec2)
			default:
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestScan(t *testing.T) {
	var gets atomic.Int32
	srv := server(t, &gets)
	defer srv.Close()
	c := &Client{HTTP: fetch.New(), Base: srv.URL, CacheDir: t.TempDir(), Batch: 1}
	qs := []Query{{Name: "zlib", Ecosystem: "Debian:13", Version: "1"}, {Name: "jq", Ecosystem: "Debian:13", Version: "1.7.1-6"}}
	res, err := c.Scan(context.Background(), qs, version.Dpkg{}.Compare)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Query.Name != "jq" || len(res[0].Vulns) != 2 {
		t.Fatalf("unexpected result: %+v", res)
	}
	v := res[0].Vulns[0]
	if v.ID != "DEBIAN-CVE-2025-1" || v.Fixed != "1.7.1-6+deb13u1" || v.Severity != "low" ||
		v.Summary != "A heap overflow in jq." || len(v.Aliases) != 1 || v.Aliases[0] != "CVE-2025-1" {
		t.Errorf("vuln 1: %+v", v)
	}
	if v := res[0].Vulns[1]; v.ID != "DSA-1-1" || v.Fixed != "1.7.1-9" || v.Summary != "jq security update" {
		t.Errorf("vuln 2: %+v", v)
	}
	if gets.Load() != 2 {
		t.Errorf("%d record downloads, want 2", gets.Load())
	}
	// second scan: records come from the cache
	if _, err := c.Scan(context.Background(), qs, version.Dpkg{}.Compare); err != nil {
		t.Fatal(err)
	}
	if gets.Load() != 2 {
		t.Errorf("cache not used: %d downloads", gets.Load())
	}
}

func TestEcosystem(t *testing.T) {
	for _, c := range []struct{ flavor, id, text, want string }{
		{"debian", "13", "13 (trixie)", "Debian:13"},
		{"alpine", "3.22.2", "", "Alpine:v3.22"},
		{"ubuntu", "24.04", "24.04.1 LTS (Noble Numbat)", "Ubuntu:24.04:LTS"},
		{"ubuntu", "25.10", "25.10 (Questing Quokka)", "Ubuntu:25.10"},
		{"opensuse", "20260101", "", "openSUSE:Tumbleweed"},
		{"opensuse", "15.6", "15.6", "openSUSE:Leap 15.6"},
		{"arch", "", "", ""},
		{"fedora", "45", "", ""},
	} {
		if got := Ecosystem(c.flavor, c.id, c.text); got != c.want {
			t.Errorf("Ecosystem(%s,%s) = %q, want %q", c.flavor, c.id, got, c.want)
		}
	}
	if SourceVersion("debian", "1.2-3+b2") != "1.2-3" || SourceVersion("debian", "1.2+bzr4") != "1.2+bzr4" {
		t.Error("SourceVersion")
	}
	if SourceName("debian", "libjq1", "jq") != "jq" || SourceName("opensuse", "curl", "curl-8.0-1.1") != "curl" {
		t.Error("SourceName")
	}
}
