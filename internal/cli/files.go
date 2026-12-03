package cli

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/IgorCielniak/getod/internal/backend"
	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/ui"
)

func init() {
	register(&command{name: "provides", aliases: []string{"whatprovides", "file"}, args: "<command | /path | pattern> [-s source]",
		help: `Find which packages provide a command or a file, installed or not

  getod provides rg              packages shipping a command named rg
  getod provides /usr/bin/rg     exact path
  getod provides bin/rg          path suffix
  getod provides '*/libssl.so*'  glob over full paths

Commands are looked up in an index built during update (from file lists, rpm
metadata, and the cmd: provides of Alpine and Void). Paths need the repositories'
file lists: run 'getod update --files' once (Debian, Ubuntu, Termux, Arch, Arch Linux
ARM, Fedora and openSUSE publish them; Alpine and Void don't).`,
		run: cmdProvides})
}

// syncFiles refreshes a source's file lists (if wanted) and its command
// index. ix may be nil (index unchanged); it is loaded when needed.
func (a *App) syncFiles(env *backend.Env, s *config.Source, ix *pkg.Index, indexChanged bool) (string, error) {
	b, err := backend.Get(s.Backend)
	if err != nil {
		return "", err
	}
	fl, isLister := b.(backend.FileLister)
	_, have := backend.LoadFileLists(a.Cfg.Paths, s.Name)
	want := a.Opts.Bool("files")
	if !isLister || (!want && !have) {
		if want && !isLister {
			return "no file lists published", nil
		}
		return "", nil
	}
	fenv := *env
	fenv.Force = a.Opts.Bool("force", "f")
	files, err := fl.SyncFiles(a.Ctx, &fenv, s)
	if err != nil {
		return "", fmt.Errorf("file lists: %w", err)
	}
	if !indexChanged && fenv.Unchanged() && have && backend.HasCommands(a.Cfg.Paths, s.Name) {
		return "file lists up to date", nil
	}
	if ix == nil {
		if ix, err = backend.LoadIndex(a.Cfg.Paths, s.Name); err != nil {
			return "", err
		}
	}
	cmds := backend.IndexCommands(ix)
	err = fl.ScanFiles(s, files, func(p, f string) bool {
		if c := backend.CommandOf(f); c != "" {
			cmds.Add(c, p)
		}
		return true
	})
	if err != nil {
		return "", fmt.Errorf("file lists: %w", err)
	}
	if err := backend.SaveCommands(a.Cfg.Paths, s.Name, cmds); err != nil {
		return "", err
	}
	if err := backend.SaveFileLists(a.Cfg.Paths, s.Name, files); err != nil {
		return "", err
	}
	return fmt.Sprintf("file lists: %d commands", len(cmds)), nil
}

type provHit struct{ src, pkg, path string }

func cmdProvides(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: getod provides <command | /path | pattern>")
	}
	q := a.Opts.Pos[0]
	srcs, err := a.syncedSources()
	if err != nil {
		return err
	}
	var hits []provHit
	var noLists []string
	if !strings.ContainsAny(q, "/*?[") {
		for _, s := range srcs {
			for _, p := range a.commandProviders(s, q) {
				hits = append(hits, provHit{s.Name, p, ""})
			}
		}
	} else {
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, s := range srcs {
			files, ok := backend.LoadFileLists(a.Cfg.Paths, s.Name)
			b, _ := backend.Get(s.Backend)
			fl, isLister := b.(backend.FileLister)
			if !ok || !isLister {
				noLists = append(noLists, s.Name)
				continue
			}
			wg.Add(1)
			go func(s *config.Source) {
				defer wg.Done()
				match := pathMatcher(q)
				var local []provHit
				err := fl.ScanFiles(s, files, func(p, f string) bool {
					if match(f) {
						local = append(local, provHit{s.Name, p, f})
					}
					return len(local) < 2000
				})
				if err != nil {
					ui.Warn("%s: %v", s.Name, err)
				}
				mu.Lock()
				hits = append(hits, local...)
				mu.Unlock()
			}(s)
		}
		wg.Wait()
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].src != hits[j].src {
			return a.priority(hits[i].src) > a.priority(hits[j].src)
		}
		if hits[i].pkg != hits[j].pkg {
			return hits[i].pkg < hits[j].pkg
		}
		return hits[i].path < hits[j].path
	})
	uniq := hits[:0]
	for i, h := range hits {
		if i == 0 || h != hits[i-1] {
			uniq = append(uniq, h)
		}
	}
	hits = uniq
	w := ui.Table(os.Stdout)
	for _, h := range hits {
		fmt.Fprintf(w, "%s\t%s\n", ui.Magenta(h.src+"/")+ui.Bold(h.pkg), h.path)
	}
	w.Flush()
	if len(noLists) > 0 && strings.ContainsAny(q, "/*?[") && (len(hits) == 0 || a.Env.Verbose) {
		fmt.Fprintln(os.Stderr, ui.Dim("no file lists for "+strings.Join(noLists, ", ")+" (run `getod update --files`; Alpine and Void publish none)"))
	}
	if len(hits) == 0 {
		return &exitError{code: 1}
	}
	return nil
}

func (a *App) priority(src string) int {
	if s := a.Cfg.Source(src); s != nil {
		return s.Priority
	}
	return 0
}

// pathMatcher builds a matcher: "/abs/path" exact, a glob ("*", "?", "[…]";
// "*" also crosses "/") over the full path, anything else a path suffix.
func pathMatcher(q string) func(string) bool {
	switch {
	case strings.ContainsAny(q, "*?["):
		if !strings.HasPrefix(q, "/") && !strings.HasPrefix(q, "*") {
			q = "*/" + q
		}
		re, err := regexp.Compile("^" + globToRegexp(q) + "$")
		if err != nil {
			return func(string) bool { return false }
		}
		// prefilter on the longest literal run: regexp over ~20M paths is slow
		lit := longestLiteral(q)
		return func(f string) bool { return strings.Contains(f, lit) && re.MatchString(f) }
	case strings.HasPrefix(q, "/"):
		return func(f string) bool { return f == q }
	}
	suffix := "/" + strings.TrimPrefix(q, "/")
	return func(f string) bool { return strings.HasSuffix(f, suffix) }
}

func longestLiteral(g string) string {
	best, cur := "", ""
	for i := 0; i < len(g); i++ {
		switch g[i] {
		case '*', '?':
			cur = ""
		case '[':
			if j := strings.IndexByte(g[i:], ']'); j >= 0 {
				i += j
			}
			cur = ""
		default:
			cur += string(g[i])
			if len(cur) > len(best) {
				best = cur
			}
		}
	}
	return best
}

func globToRegexp(g string) string {
	var b strings.Builder
	for i := 0; i < len(g); i++ {
		switch c := g[i]; c {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			j := strings.IndexByte(g[i:], ']')
			if j < 0 {
				b.WriteString(`\[`)
				continue
			}
			class := g[i+1 : i+j]
			if strings.HasPrefix(class, "!") {
				class = "^" + class[1:]
			}
			b.WriteString("[" + class + "]")
			i += j
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String()
}

// commandProviders returns packages of s that ship command cmd.
func (a *App) commandProviders(s *config.Source, cmd string) []string {
	if pkgs, ok := backend.LookupCommand(a.Cfg.Paths, s.Name, cmd); ok {
		return pkgs
	}
	// no command index yet (older getod): build it once from the package index
	ix, err := backend.LoadIndex(a.Cfg.Paths, s.Name)
	if err != nil {
		return nil
	}
	c := backend.IndexCommands(ix)
	backend.SaveCommands(a.Cfg.Paths, s.Name, c)
	return c[cmd]
}

// commandHint suggests packages shipping a command named name.
func (a *App) commandHint(name string, srcs []*config.Source) string {
	var hits []string
	for _, s := range srcs {
		for _, p := range a.commandProviders(s, name) {
			hits = append(hits, s.Name+":"+p)
		}
		if len(hits) >= 6 {
			break
		}
	}
	if len(hits) == 0 {
		return ""
	}
	return fmt.Sprintf("the command %q is provided by %s", name, strings.Join(hits, ", "))
}
