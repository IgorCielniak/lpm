// Package appimage installs AppImages: single-file applications made of an
// ELF runtime followed by a squashfs image. getod keeps the file (mounted with
// FUSE when run) or, when FUSE cannot work, unpacks it once and runs AppRun
// directly, which also starts faster.
package appimage

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Is reports whether path is an AppImage (type 1 or 2): an ELF file with
// the "AI" magic at offset 8.
func Is(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var b [11]byte
	if _, err := io.ReadFull(f, b[:]); err != nil {
		return false
	}
	return string(b[:4]) == "\x7fELF" && b[8] == 'A' && b[9] == 'I' && (b[10] == 1 || b[10] == 2)
}

// Type returns the AppImage type (1 or 2), 0 if not an AppImage.
func Type(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	var b [11]byte
	if _, err := io.ReadFull(f, b[:]); err != nil || b[8] != 'A' || b[9] != 'I' {
		return 0
	}
	return int(b[10])
}

// libDirs are where a host's libfuse.so.2 can live.
var libDirs = []string{"/usr/lib", "/usr/lib64", "/lib", "/lib64", "/usr/lib/x86_64-linux-gnu",
	"/usr/lib/aarch64-linux-gnu", "/usr/lib/arm-linux-gnueabihf", "/lib/x86_64-linux-gnu", "/lib/aarch64-linux-gnu"}

// FUSEWorks reports whether the AppImage can mount itself here: /dev/fuse
// and fusermount must exist, and the classic dynamically linked runtime
// also needs the host's libfuse.so.2 (the newer static runtime does not).
func FUSEWorks(path string) bool {
	if _, err := os.Stat("/dev/fuse"); err != nil {
		return false
	}
	if _, err := exec.LookPath("fusermount"); err != nil {
		if _, err := exec.LookPath("fusermount3"); err != nil {
			return false
		}
	}
	if !dynamic(path) {
		return true
	}
	for _, d := range libDirs {
		if _, err := os.Stat(filepath.Join(d, "libfuse.so.2")); err == nil {
			return true
		}
	}
	return false
}

func dynamic(path string) bool {
	f, err := elf.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			return true
		}
	}
	return false
}

// Extract unpacks the AppImage (or only entries matching pattern, if set)
// into dir/squashfs-root by running its runtime with --appimage-extract,
// which needs no FUSE. It returns the squashfs-root path.
func Extract(ctx context.Context, file, dir, pattern string) (string, error) {
	if Type(file) != 2 {
		return "", errors.New("only type 2 AppImages can be unpacked (this one is type 1)")
	}
	if err := os.Chmod(file, 0o755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	args := []string{"--appimage-extract"}
	if pattern != "" {
		args = append(args, pattern)
	}
	cmd := exec.CommandContext(ctx, file, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "APPIMAGE_EXTRACT_AND_RUN=0")
	var errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = io.Discard, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("--appimage-extract: %v %s", err, strings.TrimSpace(errb.String()))
	}
	root := filepath.Join(dir, "squashfs-root")
	if _, err := os.Stat(root); err != nil {
		return "", errors.New("--appimage-extract produced nothing")
	}
	return root, nil
}

// Meta is what an AppImage says about itself.
type Meta struct {
	Name    string // Name= of the desktop file
	Command string // command name to export
	Desktop []byte // the desktop file
	Icon    string // icon file inside the unpacked tree ("" if none)
}

// ReadMeta reads the desktop file and icon from an unpacked tree. fallback
// names the command when the desktop file does not.
func ReadMeta(root, fallback string) Meta {
	m := Meta{Command: CommandName(fallback)}
	ents, _ := os.ReadDir(root)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".desktop") {
			b, err := os.ReadFile(filepath.Join(root, e.Name()))
			if err != nil {
				continue
			}
			m.Desktop = b
			if v := desktopValue(b, "Name"); v != "" {
				m.Name = v
			}
			if v := desktopValue(b, "Exec"); v != "" {
				if f := strings.Fields(v); len(f) > 0 {
					if c := CommandName(filepath.Base(strings.Trim(f[0], `"`))); c != "" && c != "apprun" {
						m.Command = c
					}
				}
			}
			m.Icon = findIcon(root, desktopValue(b, "Icon"))
			break
		}
	}
	if m.Icon == "" {
		if p, err := filepath.EvalSymlinks(filepath.Join(root, ".DirIcon")); err == nil && strings.HasPrefix(p, root) {
			m.Icon = p
		}
	}
	if m.Name == "" {
		m.Name = fallback
	}
	return m
}

// desktopValue returns key's value from the [Desktop Entry] group.
func desktopValue(b []byte, key string) string {
	in := false
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			in = line == "[Desktop Entry]"
			continue
		}
		if in && strings.HasPrefix(line, key+"=") {
			return strings.TrimPrefix(line, key+"=")
		}
	}
	return ""
}

// findIcon finds the best icon file named name (largest PNG, or SVG).
func findIcon(root, name string) string {
	if name == "" {
		return ""
	}
	if filepath.IsAbs(name) {
		name = filepath.Base(name)
	}
	best, bestScore := "", -1
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		base := d.Name()
		ext := strings.ToLower(filepath.Ext(base))
		if ext != ".png" && ext != ".svg" && ext != ".xpm" {
			return nil
		}
		if stem := strings.TrimSuffix(base, filepath.Ext(base)); stem != name && base != name {
			return nil
		}
		score := 1
		switch ext {
		case ".svg":
			score = 10000
		case ".png":
			if m := sizeRe.FindStringSubmatch(p); m != nil {
				fmt.Sscan(m[1], &score)
			} else {
				score = 64
			}
		}
		if real, err := filepath.EvalSymlinks(p); err == nil && strings.HasPrefix(real, root) && score > bestScore {
			best, bestScore = real, score
		}
		return nil
	})
	return best
}

var sizeRe = regexp.MustCompile(`/(\d+)x\d+/`)

// CommandName turns an application or file name into a command name:
// "Obsidian-1.5.3.AppImage" → "obsidian".
func CommandName(s string) string {
	s = strings.TrimSuffix(strings.TrimSuffix(s, ".AppImage"), ".appimage")
	s = strings.ToLower(s)
	if m := verRe.FindStringIndex(s); m != nil && m[0] > 0 {
		s = s[:m[0]]
	}
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		case r == ' ':
			return '-'
		}
		return -1
	}, s)
	return strings.Trim(s, "-_.")
}

// verRe finds where version / architecture parts of a file name start.
var verRe = regexp.MustCompile(`[-_. ](v?\d|x86[-_]64|amd64|aarch64|arm64|armhf|i[36]86|linux)`)

// ---------------------------------------------------------------- catalog

// App is an entry of the AppImageHub catalog (appimage.github.io).
type App struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Categories  []string `json:"categories"`
	License     string   `json:"license"`
	Links       []struct {
		Type string `json:"type"`
		URL  string `json:"url"`
	} `json:"links"`
}

// Summary is the description as plain text on one line (the catalog
// uses HTML).
func (a *App) Summary() string {
	return strings.Join(strings.Fields(html.UnescapeString(tagRe.ReplaceAllString(a.Description, " "))), " ")
}

var tagRe = regexp.MustCompile(`<[^>]*>`)

// GitHub returns "owner/repo" when the app is released on GitHub.
func (a *App) GitHub() string {
	for _, l := range a.Links {
		if l.Type == "GitHub" && strings.Count(l.URL, "/") == 1 {
			return l.URL
		}
	}
	return ""
}

// Download returns the app's download page, if any.
func (a *App) Download() string {
	for _, l := range a.Links {
		if l.Type == "Download" {
			return l.URL
		}
	}
	return ""
}

// FeedURL is the AppImageHub catalog.
const FeedURL = "https://appimage.github.io/feed.json"

// ParseFeed reads the catalog.
func ParseFeed(b []byte) ([]App, error) {
	var f struct {
		Items []App `json:"items"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("AppImageHub catalog: %w", err)
	}
	return f.Items, nil
}

// Find returns the app named name (case-insensitive; also by command name).
func Find(apps []App, name string) *App {
	for i := range apps {
		if strings.EqualFold(apps[i].Name, name) {
			return &apps[i]
		}
	}
	for i := range apps {
		if CommandName(apps[i].Name) == CommandName(name) {
			return &apps[i]
		}
	}
	return nil
}

// Search returns apps whose name or description contains q, names first.
func Search(apps []App, q string) []App {
	q = strings.ToLower(q)
	var byName, byDesc []App
	for _, a := range apps {
		switch {
		case strings.Contains(strings.ToLower(a.Name), q):
			byName = append(byName, a)
		case strings.Contains(strings.ToLower(a.Description), q):
			byDesc = append(byDesc, a)
		}
	}
	sort.SliceStable(byName, func(i, j int) bool { return len(byName[i].Name) < len(byName[j].Name) })
	return append(byName, byDesc...)
}

// archTokens name each architecture in AppImage file names.
var archTokens = map[string][]string{
	"x86_64":  {"x86_64", "x86-64", "amd64", "x64"},
	"aarch64": {"aarch64", "arm64"},
	"armv7":   {"armhf", "armv7", "arm32"},
	"i686":    {"i386", "i686", "x86.app", "-x86-", "_x86_", "ia32"},
}

// PickAsset chooses the AppImage among release asset names for arch
// ("x86_64", "aarch64", …); an AppImage naming no architecture is assumed
// to be x86_64. It returns -1 if none fits.
func PickAsset(names []string, arch string) int {
	best, bestScore := -1, -1
	for i, n := range names {
		l := strings.ToLower(n)
		if !strings.HasSuffix(l, ".appimage") {
			continue
		}
		named := ""
		for a, toks := range archTokens {
			for _, t := range toks {
				if strings.Contains(l, t) {
					named = a
				}
			}
		}
		score := 0
		switch {
		case named == arch:
			score = 2
		case named == "" && arch == "x86_64":
			score = 1
		default:
			continue
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	return best
}
