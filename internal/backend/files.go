package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/pkg"
)

// FileLister is implemented by backends whose repositories publish file
// lists (Debian/Ubuntu/Termux Contents, pacman .files, rpm filelists).
type FileLister interface {
	// SyncFiles downloads the file lists (use env.FetchMeta) and returns the
	// local files ScanFiles will read.
	SyncFiles(ctx context.Context, env *Env, src *config.Source) ([]string, error)
	// ScanFiles streams (package, absolute path) pairs; fn returns false to stop.
	ScanFiles(src *config.Source, files []string, fn func(pkg, path string) bool) error
}

// FileListsPath records which downloaded file lists belong to a source.
func FileListsPath(p config.Paths, src string) string {
	return filepath.Join(p.IndexDir(), src+".files.json")
}

// SaveFileLists / LoadFileLists persist the list of downloaded file lists.
func SaveFileLists(p config.Paths, src string, files []string) error {
	b, _ := json.Marshal(files)
	return os.WriteFile(FileListsPath(p, src), b, 0o644)
}

func LoadFileLists(p config.Paths, src string) ([]string, bool) {
	b, err := os.ReadFile(FileListsPath(p, src))
	if err != nil {
		return nil, false
	}
	var files []string
	if json.Unmarshal(b, &files) != nil {
		return nil, false
	}
	return files, true
}

// Commands maps a command name to the packages providing it.
type Commands map[string][]string

// CommandsPath is where a source's command index is cached: sorted lines
// "command\tpkg pkg…", binary-searched in place by LookupCommand.
func CommandsPath(p config.Paths, src string) string {
	return filepath.Join(p.IndexDir(), src+".cmdx")
}

var cmdDirs = []string{"usr/bin/", "bin/", "usr/sbin/", "sbin/", "usr/games/", "usr/local/bin/",
	"data/data/com.termux/files/usr/bin/"}

// CommandOf returns the command name if path is an executable location.
func CommandOf(path string) string {
	path = strings.TrimPrefix(path, "/")
	for _, d := range cmdDirs {
		if strings.HasPrefix(path, d) {
			rest := path[len(d):]
			if rest != "" && !strings.Contains(rest, "/") {
				return rest
			}
		}
	}
	return ""
}

// Add records that pkgName provides cmd.
func (c Commands) Add(cmd, pkgName string) {
	for _, x := range c[cmd] {
		if x == pkgName {
			return
		}
	}
	c[cmd] = append(c[cmd], pkgName)
}

// IndexCommands derives commands from index metadata: file lists in the
// index (rpm primary carries the bin directories) and apk "cmd:" provides.
func IndexCommands(ix *pkg.Index) Commands {
	c := Commands{}
	for _, p := range ix.All() {
		for _, f := range p.Files {
			if cmd := CommandOf(f); cmd != "" {
				c.Add(cmd, p.Name)
			}
		}
		for _, pr := range p.Provides {
			if strings.HasPrefix(pr.Name, "cmd:") {
				c.Add(strings.TrimPrefix(pr.Name, "cmd:"), p.Name)
			}
		}
	}
	return c
}

// SaveCommands writes the command index.
func SaveCommands(p config.Paths, src string, c Commands) error {
	cmds := make([]string, 0, len(c))
	for k := range c {
		if k != "" && !strings.ContainsAny(k, "\t\n") {
			cmds = append(cmds, k)
		}
	}
	sort.Strings(cmds)
	var b strings.Builder
	for _, k := range cmds {
		pk := append([]string(nil), c[k]...)
		sort.Strings(pk)
		b.WriteString(k)
		b.WriteByte('\t')
		b.WriteString(strings.Join(pk, " "))
		b.WriteByte('\n')
	}
	path := CommandsPath(p, src)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return err
	}
	os.Remove(filepath.Join(p.IndexDir(), src+".cmds")) // older gob format
	return os.Rename(tmp, path)
}

// HasCommands reports whether a command index exists for src.
func HasCommands(p config.Paths, src string) bool {
	_, err := os.Stat(CommandsPath(p, src))
	return err == nil
}

// LookupCommand returns the packages of src shipping cmd; ok is false when
// there is no command index.
func LookupCommand(p config.Paths, src, cmd string) (pkgs []string, ok bool) {
	data, err := os.ReadFile(CommandsPath(p, src))
	if err != nil {
		return nil, false
	}
	if rest, found := lookupLine(data, cmd); found {
		return strings.Fields(string(rest)), true
	}
	return nil, true
}

// lookupLine binary-searches sorted "key\tvalue\n" lines for key.
func lookupLine(data []byte, key string) ([]byte, bool) {
	lo, hi := 0, len(data)
	for lo < hi {
		mid := (lo + hi) / 2
		start := bytes.LastIndexByte(data[:mid], '\n') + 1
		if start < lo {
			start = lo
		}
		end := bytes.IndexByte(data[start:], '\n')
		if end < 0 {
			end = len(data)
		} else {
			end += start
		}
		line := data[start:end]
		k, v, _ := bytes.Cut(line, []byte{'\t'})
		switch c := strings.Compare(key, string(k)); {
		case c == 0:
			return v, true
		case c < 0:
			hi = start
		default:
			lo = end + 1
		}
	}
	return nil, false
}

// LoadCommands reads a whole command index (nil if missing).
func LoadCommands(p config.Paths, src string) Commands {
	data, err := os.ReadFile(CommandsPath(p, src))
	if err != nil {
		return nil
	}
	c := Commands{}
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(line, "\t"); ok {
			c[k] = strings.Fields(v)
		}
	}
	return c
}
