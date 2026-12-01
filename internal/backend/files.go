package backend

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/pkg"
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

// CommandsPath is where a source's command index is cached.
func CommandsPath(p config.Paths, src string) string {
	return filepath.Join(p.IndexDir(), src+".cmds")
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
	for _, p := range ix.Packages {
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
	for k := range c {
		sort.Strings(c[k])
	}
	return pkg.SaveGob(CommandsPath(p, src), c)
}

// LoadCommands reads a command index (nil if missing).
func LoadCommands(p config.Paths, src string) Commands {
	f, err := os.Open(CommandsPath(p, src))
	if err != nil {
		return nil
	}
	defer f.Close()
	var c Commands
	if err := gobDecode(f, &c); err != nil {
		return nil
	}
	return c
}
