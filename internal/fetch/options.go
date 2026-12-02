package fetch

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"
)

// ErrOffline is returned for any network access in offline mode.
var ErrOffline = errors.New("offline mode: network access is disabled (drop --offline or set offline = false)")

func offlineErr(u string) error { return fmt.Errorf("%s: %w", u, ErrOffline) }

// offlineCached accepts dest when it is already in the cache (Fetch has
// verified checksummed files before calling this).
func (c *Client) offlineCached(urls []string, dest string, o Opts) error {
	u := ""
	if len(urls) > 0 {
		u = urls[0]
	}
	if o.Checksum == "" {
		if fi, err := os.Stat(dest); err == nil && fi.Mode().IsRegular() {
			return nil
		}
	}
	return fmt.Errorf("%s: not in the cache: %w", u, ErrOffline)
}

// SetProxy routes every request through proxy (http://, https://, socks5://).
// An empty string keeps the environment's proxy variables.
func (c *Client) SetProxy(proxy string) error {
	if proxy == "" {
		return nil
	}
	u, err := url.Parse(proxy)
	if err != nil || u.Host == "" {
		return fmt.Errorf("bad proxy URL %q", proxy)
	}
	tr, ok := c.HTTP.Transport.(*http.Transport)
	if !ok {
		return errors.New("proxy: unsupported transport")
	}
	tr.Proxy = http.ProxyURL(u)
	return nil
}

// SetTimeout bounds connecting, the TLS handshake, waiting for response
// headers and stalls in the middle of a transfer. Long downloads that keep
// receiving data are never cut off.
func (c *Client) SetTimeout(d time.Duration) {
	if d <= 0 {
		return
	}
	if tr, ok := c.HTTP.Transport.(*http.Transport); ok {
		tr.DialContext = (&net.Dialer{Timeout: d, KeepAlive: 30 * time.Second}).DialContext
		tr.TLSHandshakeTimeout = d
		tr.ResponseHeaderTimeout = d
	}
	c.StallTimeout = d
}
