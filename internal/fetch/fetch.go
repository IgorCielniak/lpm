// Package fetch downloads files with caching, retries, mirror fallback,
// checksum verification and parallelism.
package fetch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/IgorCielniak/lpm/internal/verify"
)

// Version is sent in the User-Agent.
var Version = "dev"

// ErrNotFound is returned when every URL answered 404.
var ErrNotFound = errors.New("not found")

// Client is a caching downloader.
type Client struct {
	HTTP     *http.Client
	Retries  int
	Progress *Progress
	// StallTimeout aborts a transfer that receives no data for this long
	// (it is then retried / failed over like any other error).
	StallTimeout time.Duration
	// Offline forbids network access: only already-cached files are used.
	Offline bool
}

// ErrStalled is returned when a transfer stops making progress.
var ErrStalled = errors.New("transfer stalled")

// watchdog cancels a request when no progress is reported for d.
type watchdog struct {
	last   atomic.Int64
	cancel context.CancelFunc
	done   chan struct{}
	fired  atomic.Bool
}

func startWatchdog(ctx context.Context, d time.Duration) (context.Context, *watchdog) {
	ctx, cancel := context.WithCancel(ctx)
	w := &watchdog{cancel: cancel, done: make(chan struct{})}
	w.last.Store(time.Now().UnixNano())
	go func() {
		t := time.NewTicker(d / 4)
		defer t.Stop()
		for {
			select {
			case <-w.done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				if time.Since(time.Unix(0, w.last.Load())) > d {
					w.fired.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	return ctx, w
}

func (w *watchdog) Write(p []byte) (int, error) {
	w.last.Store(time.Now().UnixNano())
	return len(p), nil
}

func (w *watchdog) stop() {
	close(w.done)
	w.cancel()
}

// wrap turns a cancellation caused by the watchdog into ErrStalled.
func (w *watchdog) wrap(url string, err error) error {
	if err != nil && w.fired.Load() {
		return fmt.Errorf("GET %s: %w", url, ErrStalled)
	}
	return err
}

// New creates a client.
func New() *Client {
	setupResolver()
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConnsPerHost = 8
	tr.ResponseHeaderTimeout = 60 * time.Second
	return &Client{
		HTTP:         &http.Client{Transport: tr, Timeout: 0},
		Retries:      3,
		StallTimeout: 30 * time.Second,
	}
}

// Opts tune one download.
type Opts struct {
	Checksum    string // "sha256:hex" — verified after download; also used to skip re-downloads
	Size        int64  // expected size (progress only)
	Conditional bool   // send If-None-Match / If-Modified-Since using a sidecar file
	Label       string // shown in progress output
}

// Job is a download in a batch.
type Job struct {
	URLs []string
	Dest string
	Opts
}

type meta struct {
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
	URL          string `json:"url"`
}

// Fetch downloads the first working URL to dest. It returns changed=false if
// the cached copy was still valid.
func (c *Client) Fetch(ctx context.Context, urls []string, dest string, o Opts) (changed bool, err error) {
	if o.Checksum != "" {
		if _, err := os.Stat(dest); err == nil && verify.File(dest, o.Checksum) == nil {
			if c.Progress != nil {
				c.Progress.Done(o.Size)
			}
			return false, nil
		}
	}
	if c.Offline {
		return false, c.offlineCached(urls, dest, o)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return false, err
	}
	var lastErr error
	notFound := 0
	for _, u := range urls {
		for attempt := 0; attempt <= c.Retries; attempt++ {
			if attempt > 0 {
				select {
				case <-ctx.Done():
					return false, ctx.Err()
				case <-time.After(time.Duration(attempt*attempt) * 500 * time.Millisecond):
				}
			}
			changed, err = c.fetchOne(ctx, u, dest, o)
			if err == nil {
				return changed, nil
			}
			lastErr = err
			if errors.Is(err, ErrNotFound) {
				notFound++
				break
			}
			var ce *checksumErr
			if errors.As(err, &ce) || ctx.Err() != nil {
				break
			}
		}
	}
	if notFound == len(urls) {
		return false, fmt.Errorf("%s: %w", urls[0], ErrNotFound)
	}
	return false, lastErr
}

type checksumErr struct{ error }

// refreshHops counts meta refreshes followed for one download.
type refreshHops struct{}

// htmlName reports whether a URL names a web page (a download of one is
// not a page instead of the file).
func htmlName(u string) bool {
	if p, err := neturl.Parse(u); err == nil {
		u = p.Path
	}
	u = strings.ToLower(u)
	return strings.HasSuffix(u, ".html") || strings.HasSuffix(u, ".htm") || strings.HasSuffix(u, "/") || path.Ext(u) == ""
}

var metaRefreshRE = regexp.MustCompile(`(?i)<meta[^>]+http-equiv=["']?refresh["']?[^>]*content=["'][^"']*?url=([^"']+)["']`)

// metaRefresh is the URL a page's <meta http-equiv="refresh"> goes to
// (resolved against base), or "".
func metaRefresh(page []byte, base *neturl.URL) string {
	m := metaRefreshRE.FindSubmatch(page)
	if m == nil {
		return ""
	}
	ref, err := neturl.Parse(html.UnescapeString(strings.TrimSpace(string(m[1]))))
	if err != nil || base == nil {
		return ""
	}
	return base.ResolveReference(ref).String()
}

func (c *Client) fetchOne(ctx context.Context, url, dest string, o Opts) (changed bool, err error) {
	var wd *watchdog
	if c.StallTimeout > 0 {
		ctx, wd = startWatchdog(ctx, c.StallTimeout)
		defer wd.stop()
		defer func() { err = wd.wrap(url, err) }()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", "lpm/"+Version)
	metaPath := dest + ".meta"
	if o.Conditional {
		if _, err := os.Stat(dest); err == nil {
			var m meta
			if b, err := os.ReadFile(metaPath); err == nil && json.Unmarshal(b, &m) == nil && m.URL == url {
				if m.ETag != "" {
					req.Header.Set("If-None-Match", m.ETag)
				}
				if m.LastModified != "" {
					req.Header.Set("If-Modified-Since", m.LastModified)
				}
			}
		}
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotModified:
		return false, nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return false, ErrNotFound
	case resp.StatusCode/100 != 2:
		return false, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	// a page instead of the file: SourceForge sends HTTP/2 clients to its
	// "your download will start" page, whose meta refresh names the file
	if ct := resp.Header.Get("Content-Type"); strings.HasPrefix(ct, "text/html") && !htmlName(url) {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		next := metaRefresh(b, resp.Request.URL)
		hops, _ := ctx.Value(refreshHops{}).(int)
		if next == "" || hops >= 2 {
			return false, &checksumErr{fmt.Errorf("GET %s: a web page (%s) instead of the file", url, ct)} // not retried: the same page again
		}
		return c.fetchOne(context.WithValue(ctx, refreshHops{}, hops+1), next, dest, o)
	}
	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return false, err
	}
	var w io.Writer = f
	if c.Progress != nil {
		w = io.MultiWriter(f, c.Progress)
	}
	if wd != nil {
		w = io.MultiWriter(w, wd)
	}
	n, err := io.Copy(w, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		if c.Progress != nil {
			c.Progress.Add(-n)
		}
		return false, fmt.Errorf("GET %s: %w", url, err)
	}
	if o.Checksum != "" {
		if err := verify.File(tmp, o.Checksum); err != nil {
			os.Remove(tmp)
			return false, &checksumErr{err}
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		return false, err
	}
	if o.Conditional {
		m := meta{ETag: resp.Header.Get("ETag"), LastModified: resp.Header.Get("Last-Modified"), URL: url}
		b, _ := json.Marshal(m)
		_ = os.WriteFile(metaPath, b, 0o644)
	}
	return true, nil
}

// FetchAll runs jobs with the given parallelism; all errors are joined.
func (c *Client) FetchAll(ctx context.Context, jobs []Job, parallel int) error {
	if parallel < 1 {
		parallel = 1
	}
	sem := make(chan struct{}, parallel)
	var mu sync.Mutex
	var errs []error
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		sem <- struct{}{}
		go func(j Job) {
			defer wg.Done()
			defer func() { <-sem }()
			if _, err := c.Fetch(ctx, j.URLs, j.Dest, j.Opts); err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}(j)
	}
	wg.Wait()
	return errors.Join(errs...)
}

// GetBytes downloads a small resource into memory (no cache).
func (c *Client) GetBytes(ctx context.Context, urls []string) ([]byte, error) {
	if c.Offline && len(urls) > 0 {
		return nil, offlineErr(urls[0])
	}
	var lastErr error
	nf := 0
	for _, u := range urls {
		rctx := ctx
		var wd *watchdog
		if c.StallTimeout > 0 {
			rctx, wd = startWatchdog(ctx, c.StallTimeout)
		}
		req, err := http.NewRequestWithContext(rctx, http.MethodGet, u, nil)
		if err != nil {
			if wd != nil {
				wd.stop()
			}
			return nil, err
		}
		req.Header.Set("User-Agent", "lpm/"+Version)
		resp, err := c.HTTP.Do(req)
		if err != nil {
			if wd != nil {
				err = wd.wrap(u, err)
				wd.stop()
			}
			lastErr = err
			continue
		}
		var body io.Reader = resp.Body
		if wd != nil {
			body = io.TeeReader(resp.Body, wd)
		}
		b, err := io.ReadAll(body)
		resp.Body.Close()
		if wd != nil {
			err = wd.wrap(u, err)
			wd.stop()
		}
		if resp.StatusCode == 404 {
			nf++
			lastErr = fmt.Errorf("%s: %w", u, ErrNotFound)
			continue
		}
		if resp.StatusCode/100 != 2 {
			lastErr = fmt.Errorf("GET %s: %s", u, resp.Status)
			continue
		}
		if err != nil {
			lastErr = err
			continue
		}
		return b, nil
	}
	if nf == len(urls) && lastErr != nil {
		return nil, lastErr
	}
	return nil, lastErr
}

// ---------------------------------------------------------------- progress

// Progress prints aggregate download progress to stderr.
type Progress struct {
	total, done atomic.Int64
	files       atomic.Int64
	label       string
	stop        chan struct{}
	wg          sync.WaitGroup
	out         io.Writer
}

// NewProgress starts a progress printer if out is a terminal.
func NewProgress(label string, total int64, out *os.File) *Progress {
	p := &Progress{label: label, stop: make(chan struct{}), out: out}
	p.total.Store(total)
	if fi, err := out.Stat(); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return p
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		t := time.NewTicker(150 * time.Millisecond)
		defer t.Stop()
		start := time.Now()
		for {
			select {
			case <-p.stop:
				p.render(start, true)
				return
			case <-t.C:
				p.render(start, false)
			}
		}
	}()
	return p
}

func (p *Progress) Write(b []byte) (int, error) { p.done.Add(int64(len(b))); return len(b), nil }

// Add adjusts the byte counter.
func (p *Progress) Add(n int64) { p.done.Add(n) }

// Done counts a cached file as complete.
func (p *Progress) Done(n int64) { p.done.Add(n) }

func (p *Progress) render(start time.Time, final bool) {
	d, t := p.done.Load(), p.total.Load()
	el := time.Since(start).Seconds()
	speed := ""
	if el > 0.3 {
		speed = HumanSize(int64(float64(d)/el)) + "/s"
	}
	bar := ""
	if t > 0 {
		pct := float64(d) / float64(t)
		if pct > 1 {
			pct = 1
		}
		w := 24
		fill := int(pct * float64(w))
		bar = fmt.Sprintf("[%s%s] %3.0f%% ", strings.Repeat("#", fill), strings.Repeat("-", w-fill), pct*100)
		fmt.Fprintf(p.out, "\r\033[K%s %s%s / %s %s", p.label, bar, HumanSize(d), HumanSize(t), speed)
	} else {
		fmt.Fprintf(p.out, "\r\033[K%s %s %s", p.label, HumanSize(d), speed)
	}
	if final {
		fmt.Fprint(p.out, "\n")
	}
}

// Finish stops the printer.
func (p *Progress) Finish() {
	select {
	case <-p.stop:
	default:
		close(p.stop)
	}
	p.wg.Wait()
}

// HumanSize formats bytes.
func HumanSize(n int64) string {
	const u = 1024
	if n < u {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(u), 0
	for m := n / u; m >= u; m /= u {
		div *= u
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// ---------------------------------------------------------------- DNS

var resolverOnce sync.Once

// setupResolver installs a pure-Go resolver with explicit nameservers when
// /etc/resolv.conf is missing (Android/Termux): Go's built-in resolver would
// otherwise try [::1]:53 and fail.
func setupResolver() {
	resolverOnce.Do(func() {
		if _, err := os.Stat("/etc/resolv.conf"); err == nil {
			return
		}
		servers := []string{}
		for _, f := range []string{os.Getenv("PREFIX") + "/etc/resolv.conf", "/data/data/com.termux/files/usr/etc/resolv.conf"} {
			if b, err := os.ReadFile(f); err == nil {
				for _, line := range strings.Split(string(b), "\n") {
					fs := strings.Fields(line)
					if len(fs) >= 2 && fs[0] == "nameserver" {
						servers = append(servers, net.JoinHostPort(fs[1], "53"))
					}
				}
				break
			}
		}
		if len(servers) == 0 {
			servers = []string{"1.1.1.1:53", "8.8.8.8:53"}
		}
		var idx atomic.Int64
		net.DefaultResolver = &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				d := net.Dialer{Timeout: 5 * time.Second}
				s := servers[int(idx.Add(1))%len(servers)]
				return d.DialContext(ctx, network, s)
			},
		}
	})
}

// Get fetches a URL with extra request headers (APIs); 404 → ErrNotFound.
func (c *Client) Get(ctx context.Context, url string, headers map[string]string) ([]byte, error) {
	if c.Offline {
		return nil, offlineErr(url)
	}
	rctx := ctx
	var wd *watchdog
	if c.StallTimeout > 0 {
		rctx, wd = startWatchdog(ctx, c.StallTimeout)
		defer wd.stop()
	}
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "lpm/"+Version)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		if wd != nil {
			err = wd.wrap(url, err)
		}
		return nil, err
	}
	defer resp.Body.Close()
	var body io.Reader = resp.Body
	if wd != nil {
		body = io.TeeReader(resp.Body, wd)
	}
	b, err := io.ReadAll(io.LimitReader(body, 64<<20))
	if wd != nil {
		err = wd.wrap(url, err)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, fmt.Errorf("%s: %w", url, ErrNotFound)
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests:
		return nil, fmt.Errorf("GET %s: %s (API rate limit? log in with `gh auth login`, or set GITHUB_TOKEN)", url, resp.Status)
	case resp.StatusCode/100 != 2:
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return b, err
}
