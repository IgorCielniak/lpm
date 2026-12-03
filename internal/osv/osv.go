// Package osv queries the OSV.dev vulnerability database
// (https://google.github.io/osv.dev/api/) for installed distribution
// packages.
package osv

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// DefaultBase is the public OSV API.
const DefaultBase = "https://api.osv.dev"

// HTTP is the transport the client needs (fetch.Client implements it).
type HTTP interface {
	Get(ctx context.Context, url string, headers map[string]string) ([]byte, error)
	PostJSON(ctx context.Context, url string, body []byte) ([]byte, error)
}

// Client talks to OSV.
type Client struct {
	HTTP     HTTP
	Base     string // default DefaultBase
	CacheDir string // vulnerability records are cached here ("" = no cache)
	Parallel int    // concurrent record downloads (default 16)
	Batch    int    // queries per querybatch request (default 500; OSV allows 1000)
}

// Query is one package to look up.
type Query struct {
	Name      string `json:"name"`
	Ecosystem string `json:"ecosystem"`
	Version   string `json:"version"`
}

// Vuln is a vulnerability affecting a queried package.
type Vuln struct {
	ID       string   `json:"id"`
	Aliases  []string `json:"aliases,omitempty"`
	Summary  string   `json:"summary"`
	Severity string   `json:"severity,omitempty"` // textual label or CVSS vector, when OSV has one
	Fixed    string   `json:"fixed,omitempty"`    // first version that fixes it in the queried ecosystem ("" = no fix yet)
}

// Result holds the vulnerabilities of one query.
type Result struct {
	Query Query  `json:"query"`
	Vulns []Vuln `json:"vulns"`
}

// Record is the part of an OSV vulnerability record getod uses.
type Record struct {
	ID       string   `json:"id"`
	Summary  string   `json:"summary"`
	Details  string   `json:"details"`
	Aliases  []string `json:"aliases"`
	Upstream []string `json:"upstream"`
	Modified string   `json:"modified"`
	Severity []struct {
		Type  string `json:"type"`
		Score string `json:"score"`
	} `json:"severity"`
	Affected []struct {
		Package struct {
			Name      string `json:"name"`
			Ecosystem string `json:"ecosystem"`
		} `json:"package"`
		Ranges []struct {
			Type   string              `json:"type"`
			Events []map[string]string `json:"events"`
		} `json:"ranges"`
		EcosystemSpecific map[string]any `json:"ecosystem_specific"`
		DatabaseSpecific  map[string]any `json:"database_specific"`
	} `json:"affected"`
	DatabaseSpecific map[string]any `json:"database_specific"`
}

type ref struct {
	ID       string `json:"id"`
	Modified string `json:"modified"`
}

func (c *Client) base() string {
	if c.Base != "" {
		return strings.TrimRight(c.Base, "/")
	}
	return DefaultBase
}

// QueryBatch returns the vulnerability ids affecting each query (same order).
func (c *Client) QueryBatch(ctx context.Context, qs []Query) ([][]ref, error) {
	type pkgQ struct {
		Name      string `json:"name"`
		Ecosystem string `json:"ecosystem"`
	}
	type q struct {
		Package   pkgQ   `json:"package"`
		Version   string `json:"version"`
		PageToken string `json:"page_token,omitempty"`
	}
	out := make([][]ref, len(qs))
	batch := c.Batch
	if batch <= 0 {
		batch = 500
	}
	type pending struct {
		idx   int
		token string
	}
	var todo []pending
	for i := range qs {
		todo = append(todo, pending{idx: i})
	}
	for len(todo) > 0 {
		n := min(batch, len(todo))
		part := todo[:n]
		todo = todo[n:]
		req := struct {
			Queries []q `json:"queries"`
		}{}
		for _, p := range part {
			qq := qs[p.idx]
			req.Queries = append(req.Queries, q{Package: pkgQ{qq.Name, qq.Ecosystem}, Version: qq.Version, PageToken: p.token})
		}
		body, _ := json.Marshal(req)
		b, err := c.HTTP.PostJSON(ctx, c.base()+"/v1/querybatch", body)
		if err != nil {
			return nil, err
		}
		var resp struct {
			Results []struct {
				Vulns         []ref  `json:"vulns"`
				NextPageToken string `json:"next_page_token"`
			} `json:"results"`
		}
		if err := json.Unmarshal(b, &resp); err != nil {
			return nil, fmt.Errorf("osv querybatch: %w", err)
		}
		if len(resp.Results) != len(part) {
			return nil, fmt.Errorf("osv querybatch: %d results for %d queries", len(resp.Results), len(part))
		}
		for i, r := range resp.Results {
			idx := part[i].idx
			out[idx] = append(out[idx], r.Vulns...)
			if r.NextPageToken != "" {
				todo = append(todo, pending{idx: idx, token: r.NextPageToken})
			}
		}
	}
	return out, nil
}

// Record fetches a vulnerability record, from the cache when it is still
// current (modified matches; "" accepts any cached copy).
func (c *Client) Record(ctx context.Context, id, modified string) (*Record, error) {
	cache := ""
	if c.CacheDir != "" && !strings.ContainsAny(id, "/\\") {
		cache = filepath.Join(c.CacheDir, id+".json")
		if b, err := os.ReadFile(cache); err == nil {
			r := &Record{}
			if json.Unmarshal(b, r) == nil && (modified == "" || r.Modified == modified) {
				return r, nil
			}
		}
	}
	b, err := c.HTTP.Get(ctx, c.base()+"/v1/vulns/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	r := &Record{}
	if err := json.Unmarshal(b, r); err != nil {
		return nil, fmt.Errorf("osv %s: %w", id, err)
	}
	if cache != "" {
		if os.MkdirAll(c.CacheDir, 0o755) == nil {
			tmp := cache + ".tmp"
			if os.WriteFile(tmp, b, 0o644) == nil {
				os.Rename(tmp, cache)
			}
		}
	}
	return r, nil
}

// Scan looks up every query and resolves the hits into Vulns. cmp compares
// two versions of the ecosystem (nil: the first listed fix is reported).
// Results are in query order and contain only affected packages.
func (c *Client) Scan(ctx context.Context, qs []Query, cmp func(a, b string) int) ([]Result, error) {
	refs, err := c.QueryBatch(ctx, qs)
	if err != nil {
		return nil, err
	}
	// download each distinct record once, in parallel
	want := map[string]string{}
	for _, l := range refs {
		for _, r := range l {
			want[r.ID] = r.Modified
		}
	}
	ids := make([]string, 0, len(want))
	for id := range want {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	records := make(map[string]*Record, len(ids))
	var mu sync.Mutex
	var wg sync.WaitGroup
	par := c.Parallel
	if par <= 0 {
		par = 16
	}
	sem := make(chan struct{}, par)
	var firstErr error
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r, err := c.Record(ctx, id, want[id])
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			records[id] = r
		}(id)
	}
	wg.Wait()
	if len(records) == 0 && firstErr != nil {
		return nil, firstErr
	}
	var out []Result
	for i, l := range refs {
		if len(l) == 0 {
			continue
		}
		res := Result{Query: qs[i]}
		for _, r := range l {
			rec := records[r.ID]
			if rec == nil {
				res.Vulns = append(res.Vulns, Vuln{ID: r.ID, Summary: "(details unavailable)"})
				continue
			}
			res.Vulns = append(res.Vulns, rec.Vuln(qs[i], cmp))
		}
		sort.Slice(res.Vulns, func(a, b int) bool { return res.Vulns[a].ID < res.Vulns[b].ID })
		out = append(out, res)
	}
	return out, nil
}

// Vuln condenses a record for one queried package.
func (r *Record) Vuln(q Query, cmp func(a, b string) int) Vuln {
	v := Vuln{ID: r.ID, Summary: r.Summary}
	v.Aliases = append(v.Aliases, r.Aliases...)
	for _, u := range r.Upstream {
		if !contains(v.Aliases, u) && u != r.ID {
			v.Aliases = append(v.Aliases, u)
		}
	}
	if v.Summary == "" {
		v.Summary = firstSentence(r.Details)
	}
	v.Severity = label(r.DatabaseSpecific, "severity")
	for _, a := range r.Affected {
		if a.Package.Name != q.Name || !sameEcosystem(a.Package.Ecosystem, q.Ecosystem) {
			continue
		}
		if s := label(a.EcosystemSpecific, "urgency"); s != "" && v.Severity == "" {
			v.Severity = s
		}
		if s := label(a.DatabaseSpecific, "severity"); s != "" && v.Severity == "" {
			v.Severity = s
		}
		for _, rg := range a.Ranges {
			if rg.Type != "ECOSYSTEM" {
				continue
			}
			for _, ev := range rg.Events {
				f := ev["fixed"]
				if f == "" {
					continue
				}
				switch {
				case cmp == nil:
					if v.Fixed == "" {
						v.Fixed = f
					}
				case cmp(f, q.Version) > 0 && (v.Fixed == "" || cmp(f, v.Fixed) < 0):
					v.Fixed = f // the smallest fix newer than what is installed
				}
			}
		}
	}
	if v.Severity == "" {
		for _, s := range r.Severity {
			v.Severity = s.Score
			break
		}
	}
	return v
}

// sameEcosystem matches "Alpine:v3.22" with itself and also a record that
// names the bare ecosystem.
func sameEcosystem(rec, q string) bool {
	if rec == q {
		return true
	}
	base, _, _ := strings.Cut(q, ":")
	return rec == base
}

func label(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func firstSentence(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if i := strings.Index(s, ". "); i > 0 && i < 200 {
		return s[:i+1]
	}
	if len(s) > 200 {
		return s[:197] + "..."
	}
	return s
}

// Ecosystem returns the OSV ecosystem for a distribution flavour and the
// VERSION_ID (and VERSION) from its os-release, or "" when OSV does not
// cover it.
func Ecosystem(flavor, versionID, versionText string) string {
	switch flavor {
	case "debian":
		if v, _, _ := strings.Cut(versionID, "."); v != "" {
			return "Debian:" + v
		}
		return "Debian"
	case "alpine":
		parts := strings.SplitN(versionID, ".", 3)
		if len(parts) >= 2 {
			return "Alpine:v" + parts[0] + "." + parts[1]
		}
		return "Alpine"
	case "ubuntu":
		if versionID == "" {
			return "Ubuntu"
		}
		if strings.Contains(versionText, "LTS") {
			return "Ubuntu:" + versionID + ":LTS"
		}
		return "Ubuntu:" + versionID
	case "opensuse":
		switch {
		case versionID == "" || strings.Contains(strings.ToLower(versionText), "tumbleweed") || len(versionID) == 8:
			return "openSUSE:Tumbleweed" // VERSION_ID is a date snapshot
		default:
			return "openSUSE:Leap " + versionID
		}
	}
	return ""
}

// SourceName returns the name OSV indexes a distribution package under:
// Debian, Ubuntu and Alpine advisories are keyed by the source package.
func SourceName(flavor, name, origin string) string {
	switch flavor {
	case "debian", "ubuntu", "alpine":
		if origin != "" {
			return origin
		}
	}
	return name
}

// SourceVersion strips a Debian binNMU suffix (+bN): advisories carry the
// source version.
func SourceVersion(flavor, v string) string {
	if flavor == "debian" || flavor == "ubuntu" {
		if i := strings.LastIndex(v, "+b"); i > 0 {
			rest := v[i+2:]
			if rest != "" && strings.Trim(rest, "0123456789") == "" {
				return v[:i]
			}
		}
	}
	return v
}
