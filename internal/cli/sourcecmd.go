package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/IgorCielniak/lpm/internal/arch"
	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/export"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	register(&command{Name: "source", Dry: dryRefused, DrySub: map[string]dryMode{"": readOnly, "list": readOnly, "ls": readOnly}, Lock: true,
		Args: "[list | add | remove | enable | disable | priority | set] <name> ...",
		Help: `Manage package sources (edits lpm.toml in place, keeping comments)

  lpm source add bookworm --from debian --suite bookworm --priority 55
        a copy of a configured or built-in source with overrides
  lpm source add myrepo --backend deb --url https://example.org/debian --suite stable \
        [--components main,contrib] [--flavor debian] [--arch A] [--verify strict|hash|none] [--keys k.asc]
  lpm source remove <name> [--force]   refuses while the source has a store, unless --force
                                       (then only the configuration is removed)
  lpm source enable|disable <name>
  lpm source priority <name> [N]       show or set the priority (higher wins)
  lpm source set <name> key=value...   url, mirrors, suite, components, arch, flavor, emulator,
                                       priority, runtime, verify, metalink, keys
  lpm source list                      same as lpm sources

Add options: --suite, --components a,b, --priority N, --url, --flavor, --arch, --verify, --keys,
--disabled. Run lpm update <name> afterwards.`,
		Run: cmdSource})
	register(&command{Name: "mirrors", DryFor: Unless(readOnly, "rank"), Lock: true, Args: "<source> [--rank] [--timeout 5s]",
		Help: `Measure the latency of a source's URL and mirrors

Each base URL is asked for a small metadata file of the repository. --rank writes the
order back to lpm.toml, fastest first (unreachable ones last).`,
		Run: cmdMirrors})
	for _, f := range []string{"from", "verify", "timeout", "mirrors", "runtime"} {
		valueFlags[f] = true
	}
}

var reservedSources = map[string]bool{"native": true, "program": true, "github": true, "gitlab": true,
	"codeberg": true, "git": true, "dir": true, "http": true, "https": true, "file": true,
	"aur": true, "flatpak": true, "appimage": true}

func validSourceName(n string) error {
	if n == "" || reservedSources[n] {
		return fmt.Errorf("%q cannot be used as a source name", n)
	}
	for _, c := range n {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return fmt.Errorf("source name %q: use letters, digits, '-', '_' and '.'", n)
		}
	}
	return nil
}

func cmdSource(a *App) error {
	sub, args := "list", []string(nil)
	if len(a.Opts.Pos) > 0 {
		sub, args = a.Opts.Pos[0], a.Opts.Pos[1:]
	}
	need := func() (*config.Source, error) {
		if len(args) == 0 {
			return nil, fmt.Errorf("usage: lpm source %s <name>", sub)
		}
		s := a.Cfg.Source(args[0])
		if s == nil {
			return nil, fmt.Errorf("unknown source %q (see `lpm sources`)", args[0])
		}
		return s, nil
	}
	switch sub {
	case "list", "ls":
		a.Opts.Pos = []string{"list"}
		return cmdSources(a)
	case "add":
		return a.sourceAdd(args)
	case "remove", "rm":
		s, err := need()
		if err != nil {
			return err
		}
		return a.sourceRemove(s)
	case "enable", "disable":
		s, err := need()
		if err != nil {
			return err
		}
		if s.Enabled == (sub == "enable") {
			ui.Info("%s is already %sd", s.Name, sub)
			return nil
		}
		if sub == "enable" && s.ArchName() == "" {
			ui.Warn("%s does not publish packages for %s", s.Name, arch.Host())
		}
		if err := a.Cfg.Edit(func(e *config.Editor) error {
			return e.SetSource(s.Name, "enabled", config.Literal(sub == "enable"))
		}); err != nil {
			return err
		}
		ui.Info("%s %sd", s.Name, sub)
		return nil
	case "priority", "prio":
		s, err := need()
		if err != nil {
			return err
		}
		if len(args) < 2 {
			fmt.Println(s.Priority)
			return nil
		}
		n, err := strconv.Atoi(args[1])
		if err != nil {
			return fmt.Errorf("priority must be an integer, got %q", args[1])
		}
		return a.Cfg.Edit(func(e *config.Editor) error { return e.SetSource(s.Name, "priority", config.Literal(n)) })
	case "set":
		s, err := need()
		if err != nil {
			return err
		}
		if len(args) < 2 {
			return fmt.Errorf("usage: lpm source set %s key=value...", s.Name)
		}
		return a.Cfg.Edit(func(e *config.Editor) error {
			for _, kv := range args[1:] {
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					return fmt.Errorf("expected key=value, got %q", kv)
				}
				lit, err := sourceLiteral(k, v)
				if err != nil {
					return err
				}
				if lit == "" {
					if err := e.UnsetSource(s.Name, k); err != nil {
						return err
					}
				} else if err := e.SetSource(s.Name, k, lit); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return fmt.Errorf("unknown source subcommand %q (list, add, remove, enable, disable, priority, set)", sub)
}

// sourceLiteral validates key=value for a [[source]] block; "" means remove
// the key (empty optional value).
func sourceLiteral(k, v string) (string, error) {
	list := func() []string {
		var out []string
		for _, x := range strings.Split(v, ",") {
			if x = strings.TrimSpace(x); x != "" {
				out = append(out, x)
			}
		}
		return out
	}
	switch k {
	case "url", "flavor":
		if v == "" {
			return "", fmt.Errorf("%s cannot be empty", k)
		}
		return config.Literal(v), nil
	case "suite", "arch", "metalink":
		if v == "" {
			return "", nil
		}
		return config.Literal(v), nil
	case "components", "mirrors", "keys", "hosts":
		if len(list()) == 0 {
			return "", nil
		}
		return config.Literal(list()), nil
	case "priority":
		n, err := strconv.Atoi(v)
		if err != nil {
			return "", fmt.Errorf("priority must be an integer, got %q", v)
		}
		return config.Literal(n), nil
	case "enabled":
		return config.LookupSetting("offline").Literal(v) // any bool
	case "runtime":
		return oneOf(k, v, "auto", "bwrap", "proot", "direct", "host")
	case "emulator":
		return oneOf(k, v, "auto", "qemu", "box64")
	case "verify":
		return oneOf(k, v, "strict", "hash", "none")
	}
	return "", fmt.Errorf("unknown source key %q", k)
}

func oneOf(k, v string, choices ...string) (string, error) {
	for _, c := range choices {
		if c == v {
			return config.Literal(v), nil
		}
	}
	return "", fmt.Errorf("%s: expected one of %s, got %q", k, strings.Join(choices, ", "), v)
}

func (a *App) sourceAdd(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: lpm source add <name> --from <source> [...] | --backend B --url U [...]")
	}
	name := args[0]
	if err := validSourceName(name); err != nil {
		return err
	}
	if a.Cfg.Source(name) != nil {
		return fmt.Errorf("source %s already exists", name)
	}
	var s *config.Source
	if from := a.Opts.Value("from"); from != "" {
		base := a.Cfg.Source(from)
		if base == nil {
			for _, d := range config.DefaultSources(arch.Host(), a.Cfg.Paths.Termux) {
				if d.Name == from {
					base = d
				}
			}
		}
		if base == nil {
			return fmt.Errorf("unknown source %q to copy (configured or built-in)", from)
		}
		c := *base
		c.Mirrors = append([]string(nil), base.Mirrors...)
		c.Components = append([]string(nil), base.Components...)
		c.Hosts = append([]string(nil), base.Hosts...)
		c.Keys = append([]string(nil), base.Keys...)
		if c.Flavor == "" {
			c.Flavor = base.Name
		}
		s = &c
		if b := a.Opts.Value("backend"); b != "" && b != s.Backend {
			return fmt.Errorf("--backend %s conflicts with %s's backend %s", b, from, s.Backend)
		}
	} else {
		s = &config.Source{Backend: a.Opts.Value("backend"), URL: a.Opts.Value("url"), Priority: 50,
			Runtime: "auto", Verify: "strict"}
		if _, err := backend.Get(s.Backend); err != nil || s.URL == "" {
			return fmt.Errorf("use --from <source>, or --backend (one of %s) and --url", strings.Join(backend.Names(), ", "))
		}
	}
	s.Name, s.Enabled = name, !a.Opts.Bool("disabled")
	if v := a.Opts.Value("url"); v != "" {
		s.URL = v
		s.Mirrors, s.Metalink = nil, "" // the copied mirrors belong to the other URL
	}
	if v := a.Opts.Value("suite"); v != "" {
		s.Suite = v
	}
	if v := a.Opts.Value("flavor"); v != "" {
		s.Flavor = v
	}
	if v := a.Opts.Value("arch"); v != "" {
		s.Arch = v
	}
	if v := a.Opts.Value("components"); v != "" {
		s.Components = strings.Split(v, ",")
	}
	if v := a.Opts.Value("mirrors"); v != "" {
		s.Mirrors = strings.Split(v, ",")
	}
	if v := a.Opts.Value("runtime"); v != "" {
		if _, err := oneOf("runtime", v, "auto", "bwrap", "proot", "direct", "host"); err != nil {
			return err
		}
		s.Runtime = v
	}
	if v := a.Opts.Value("verify"); v != "" {
		if _, err := oneOf("verify", v, "strict", "hash", "none"); err != nil {
			return err
		}
		s.Verify = v
	}
	if a.Opts.Bool("insecure") {
		s.Verify = "hash"
	}
	if v := a.Opts.Value("priority"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("--priority must be an integer, got %q", v)
		}
		s.Priority = n
	}
	if k := a.Opts.Value("keys"); k != "" {
		s.Keys = nil
		for _, f := range strings.Split(k, ",") {
			abs, err := filepath.Abs(f)
			if err != nil {
				return err
			}
			if _, err := os.Stat(abs); err != nil {
				return fmt.Errorf("key file: %w", err)
			}
			s.Keys = append(s.Keys, abs)
		}
	}
	if s.Flavor == "" {
		s.Flavor = s.Name
	}
	if err := a.Cfg.Edit(func(e *config.Editor) error { e.AddSource(s); return nil }); err != nil {
		return err
	}
	ui.Info("added %s (%s %s); run `lpm update %s`", s.Name, s.Backend, s.Expand(s.URL, "{repo}"), s.Name)
	return nil
}

func (a *App) sourceRemove(s *config.Source) error {
	hasStore := store.Exists(a.Cfg.Paths, s.Name)
	if hasStore && !a.Opts.Bool("force", "f") {
		return fmt.Errorf("source %s has a store; run `lpm destroy %s` first (or --force to remove only the configuration)", s.Name, s.Name)
	}
	if err := a.Cfg.Edit(func(e *config.Editor) error { return e.RemoveSource(s.Name) }); err != nil {
		return err
	}
	// cached metadata of the source
	os.RemoveAll(filepath.Join(a.Cfg.Paths.HTTPCacheDir(), s.Name))
	if m, _ := filepath.Glob(filepath.Join(a.Cfg.Paths.IndexDir(), s.Name+".*")); len(m) > 0 {
		for _, f := range m {
			os.Remove(f)
		}
	}
	ui.Info("removed source %s", s.Name)
	if hasStore {
		if rm := export.RemoveShims(a.Global, a.Cfg.Paths, s.Name, ""); len(rm) > 0 {
			ui.Info("removed %d exported command(s) that ran in it", len(rm))
		}
		export.RemoveDesktop(a.Global, s.Name, "")
		ui.Warn("its store is kept in %s; to delete it re-add the source and run `lpm destroy %s`, or remove the directory",
			a.Cfg.Paths.StoreDir(s.Name), s.Name)
		return a.saveGlobal()
	}
	return nil
}

// ---------------------------------------------------------------- mirrors

// probeURL returns a small metadata file under base for a latency check.
func probeURL(s *config.Source, base string) string {
	repo := ""
	if len(s.Components) > 0 {
		repo = s.Expand(s.Components[0], "")
	}
	switch s.Backend {
	case "apk":
		return s.Expand(base, repo) + "/" + s.Suite + "/" + repo + "/" + s.ArchName() + "/APKINDEX.tar.gz"
	case "deb":
		if s.Suite == "" {
			return s.Expand(base, "") + "/InRelease"
		}
		return s.Expand(base, "") + "/dists/" + s.Suite + "/InRelease"
	case "pacman":
		return s.Expand(base, repo) + "/" + repo + ".db"
	case "rpm":
		return s.Expand(base, repo) + "/repodata/repomd.xml"
	case "xbps":
		b := s.Expand(base, repo)
		if repo != "" {
			b += "/" + repo
		}
		a := s.ArchName()
		if s.Flavor == "void-musl" && !strings.HasSuffix(a, "-musl") {
			a += "-musl"
		}
		return b + "/" + a + "-repodata"
	case "gentoo":
		return s.Expand(base, "") + "/Packages"
	}
	return s.Expand(base, repo)
}

type probe struct {
	base, url string
	dur       time.Duration
	err       error
}

// probeAll measures every URL concurrently (time to response headers).
func probeAll(ctx context.Context, client *http.Client, s *config.Source, timeout time.Duration) []probe {
	bases := s.BaseURLs()
	out := make([]probe, len(bases))
	var wg sync.WaitGroup
	for i, b := range bases {
		out[i] = probe{base: b, url: probeURL(s, b)}
		wg.Add(1)
		go func(p *probe) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			start := time.Now()
			status, err := head(ctx, client, p.url)
			p.dur = time.Since(start)
			switch {
			case err != nil:
				p.err = shortNetErr(err)
				if ctx.Err() != nil {
					p.err = fmt.Errorf("timed out after %s", timeout)
				}
			case status/100 != 2 && status/100 != 3:
				p.err = fmt.Errorf("HTTP %d", status)
			}
		}(&out[i])
	}
	wg.Wait()
	return out
}

// shortNetErr drops the request line from a transport error.
func shortNetErr(err error) error {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return errors.New("unknown host")
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		err = op.Err
	}
	return err
}

// head sends a HEAD request (servers that refuse HEAD get a one-byte GET).
func head(ctx context.Context, client *http.Client, url string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "lpm/"+Version)
	// fresh connections, so every mirror pays for its own handshake
	req.Close = true
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented {
		req, _ = http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		req.Header.Set("User-Agent", "lpm/"+Version)
		req.Header.Set("Range", "bytes=0-0")
		req.Close = true
		if resp, err = client.Do(req); err != nil {
			return 0, err
		}
		resp.Body.Close()
	}
	return resp.StatusCode, nil
}

// rankProbes orders reachable URLs by latency, unreachable ones last (in
// their original order).
func rankProbes(ps []probe) []probe {
	out := append([]probe(nil), ps...)
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].err == nil) != (out[j].err == nil) {
			return out[i].err == nil
		}
		return out[i].err == nil && out[i].dur < out[j].dur
	})
	return out
}

func cmdMirrors(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm mirrors <source> [--rank]")
	}
	s := a.Cfg.Source(a.Opts.Pos[0])
	if s == nil {
		return fmt.Errorf("unknown source %q (see `lpm sources`)", a.Opts.Pos[0])
	}
	if err := a.offline("measure mirrors"); err != nil {
		return err
	}
	timeout := 5 * time.Second
	if v := a.Opts.Value("timeout"); v != "" {
		d, err := config.ParseDuration(v)
		if err != nil || d <= 0 {
			return fmt.Errorf("--timeout: bad duration %q", v)
		}
		timeout = d
	}
	ps := probeAll(a.Ctx, a.Env.Fetch.HTTP, s, timeout)
	ranked := rankProbes(ps)
	w := ui.Table(os.Stdout)
	fmt.Fprintf(w, "%s\t%s\t%s\n", ui.Bold("#"), ui.Bold("LATENCY"), ui.Bold("URL"))
	for i, p := range ranked {
		lat := p.dur.Round(time.Millisecond).String()
		if p.err != nil {
			lat = ui.Red(p.err.Error())
		}
		mark := ""
		if p.base == s.URL {
			mark = ui.Dim(" (primary)")
		}
		fmt.Fprintf(w, "%d\t%s\t%s%s\n", i+1, lat, s.Expand(p.base, "{repo}"), mark)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if s.Metalink != "" {
		ui.Info("%s also picks mirrors from its metalink at sync time", s.Name)
	}
	if !a.Opts.Bool("rank") {
		return nil
	}
	if ranked[0].err != nil {
		return errors.New("no URL answered; configuration left unchanged")
	}
	order := make([]string, len(ranked))
	for i, p := range ranked {
		order[i] = p.base
	}
	if strings.Join(order, "\n") == strings.Join(s.BaseURLs(), "\n") {
		ui.Info("%s: order unchanged", s.Name)
		return nil
	}
	if err := a.Cfg.Edit(func(e *config.Editor) error {
		if err := e.SetSource(s.Name, "url", config.Literal(order[0])); err != nil {
			return err
		}
		if len(order) > 1 {
			return e.SetSource(s.Name, "mirrors", config.Literal(order[1:]))
		}
		return nil
	}); err != nil {
		return err
	}
	ui.Info("%s now uses %s first", s.Name, s.Expand(order[0], "{repo}"))
	return nil
}
