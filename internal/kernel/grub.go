package kernel

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// GRUB: grub.cfg on Linux From Scratch is written by hand, so lpm never
// rewrites it. lpm's kernels get their menu entries in a file of their own
// (grub_file, /boot/grub/lpm-kernels.cfg), which grub.cfg reads with one line
// (HookLine) the user adds, or lpm adds on request after a backup. An entry
// is a copy of grub.cfg's default entry with the kernel and initramfs paths
// of the new release (so search/root/insmod lines and the command line stay
// what the user wrote), or with the command line from the settings.

// MenuEntry is one menuentry of a GRUB configuration.
type MenuEntry struct {
	Title  string
	ID     string   // --id
	Keep   []string // header options carried into copies (--unrestricted, --users X)
	Body   []string // the lines between the braces, trimmed
	Image  string   // the linux line's kernel path, without a (device) prefix
	Args   []string // the kernel command line
	Initrd []string // the initrd line's paths
	Index  string   // position for "set default": "2" or "3>0" in a submenu
	Path   string   // title path: "Title" or "Submenu>Title"
	File   string   // which file it is in
}

// Release is the kernel release the entry boots ("" if its kernel file is not
// named vmlinuz-REL or similar).
func (e *MenuEntry) Release() string { return ReleaseOfImage(e.Image) }

// ReleaseOfImage takes the release from a kernel file name (vmlinuz-REL).
func ReleaseOfImage(img string) string {
	b := path.Base(img)
	for _, p := range []string{"vmlinuz-", "vmlinux-", "bzImage-", "kernel-", "linux-"} {
		if r, ok := strings.CutPrefix(b, p); ok {
			return r
		}
	}
	return ""
}

// Menu is a parsed grub.cfg, with the entries of lpm's file where grub.cfg
// sources it.
type Menu struct {
	Entries []*MenuEntry
	Default string // the value of the last top-level "set default=" ("" = none)
	Hooked  bool   // grub.cfg reads lpm's file
}

// splitWords splits a GRUB command line into words, honouring '...', "..."
// and backslashes.
func splitWords(s string) []string {
	var out []string
	var b strings.Builder
	in := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			in = true
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				b.WriteString(s[i+1:])
				i = len(s)
			} else {
				b.WriteString(s[i+1 : i+1+j])
				i += j + 1
			}
		case c == '"':
			in = true
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte(`$"\`, s[i+1]) >= 0 {
					i++
				}
				b.WriteByte(s[i])
			}
		case c == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
			in = true
		case c == ' ' || c == '\t':
			if in || b.Len() > 0 {
				out = append(out, b.String())
				b.Reset()
				in = false
			}
		default:
			b.WriteByte(c)
			in = true
		}
	}
	if in || b.Len() > 0 {
		out = append(out, b.String())
	}
	return out
}

// GrubQuote quotes a word for GRUB.
func GrubQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-+=/:,@%()") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// braces returns the change in block depth of a line: { and } outside
// quotes and ${...}.
func braces(s string) int {
	d := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return d
		case c == '\\':
			i++
		case c == '\'':
			if j := strings.IndexByte(s[i+1:], '\''); j >= 0 {
				i += j + 1
			}
		case c == '"':
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case c == '$' && i+1 < len(s) && s[i+1] == '{':
			if j := strings.IndexByte(s[i:], '}'); j >= 0 {
				i += j
			}
		case c == '{':
			d++
		case c == '}':
			d--
		}
	}
	return d
}

// device is the "(hd0,1)" prefix of a GRUB path ("" when it has none).
func device(p string) string { return p[:len(p)-len(stripDev(p))] }

// blocks returns the change in nesting of a line: braces plus if/fi,
// for/done, while/done, until/done.
func blocks(s string) int {
	d := braces(s)
	for _, part := range strings.Split(s, ";") {
		w := splitWords(strings.TrimSpace(part))
		if len(w) == 0 {
			continue
		}
		switch w[0] {
		case "if", "for", "while", "until":
			d++
		case "fi", "done":
			d--
		}
	}
	return d
}

func stripDev(p string) string {
	if strings.HasPrefix(p, "(") {
		if i := strings.IndexByte(p, ')'); i > 0 {
			return p[i+1:]
		}
	}
	return p
}

// parseHeader reads "menuentry 'Title' --id x --class y {".
func parseHeader(line string) (title, id string, keep []string) {
	w := splitWords(strings.TrimSuffix(strings.TrimSpace(line), "{"))
	if len(w) < 2 {
		return "", "", nil
	}
	title = w[1]
	for i := 2; i < len(w); i++ {
		switch {
		case w[i] == "--id" && i+1 < len(w):
			id = w[i+1]
			i++
		case strings.HasPrefix(w[i], "--id="):
			id = strings.TrimPrefix(w[i], "--id=")
		case w[i] == "$menuentry_id_option" && i+1 < len(w):
			id = w[i+1]
			i++
		case w[i] == "--unrestricted":
			keep = append(keep, w[i])
		case w[i] == "--users" && i+1 < len(w):
			keep = append(keep, w[i], w[i+1])
			i++
		case (w[i] == "--class" || w[i] == "--hotkey") && i+1 < len(w):
			i++
		}
	}
	return title, id, keep
}

func isHookLine(t, name string) bool {
	return strings.Contains(t, "source") && strings.Contains(t, name)
}

// ParseMenu reads grub.cfg; where it sources lpmName (the base name of lpm's
// file), the entries of lpmText are spliced in, as GRUB would show them.
func ParseMenu(cfg, lpmName, lpmText string) *Menu {
	m := &Menu{}
	top := 0
	m.parse(cfg, "grub.cfg", lpmName, lpmText, &top)
	return m
}

func (m *Menu) parse(text, file, lpmName, lpmText string, top *int) {
	lines := strings.Split(text, "\n")
	depth := 0
	var sub *struct {
		title string
		index int
		n     int
		depth int
	}
	for i := 0; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		w := splitWords(t)
		if sub != nil && depth == sub.depth {
			sub = nil
		}
		switch {
		case len(w) > 0 && w[0] == "menuentry" && strings.HasSuffix(t, "{"):
			e := &MenuEntry{File: file}
			e.Title, e.ID, e.Keep = parseHeader(t)
			d := 1
			for i++; i < len(lines); i++ {
				s := strings.TrimSpace(lines[i])
				d += braces(s)
				if d <= 0 {
					break
				}
				if s == "" {
					continue
				}
				e.Body = append(e.Body, s)
				f := splitWords(s)
				if len(f) >= 2 && (f[0] == "linux" || f[0] == "linuxefi" || f[0] == "linux16") && e.Image == "" {
					e.Image = stripDev(f[1])
					e.Args = f[2:]
				}
				if len(f) >= 2 && (f[0] == "initrd" || f[0] == "initrdefi" || f[0] == "initrd16") && e.Initrd == nil {
					for _, p := range f[1:] {
						e.Initrd = append(e.Initrd, stripDev(p))
					}
				}
			}
			if sub != nil {
				e.Index = fmt.Sprintf("%d>%d", sub.index, sub.n)
				e.Path = sub.title + ">" + e.Title
				sub.n++
			} else {
				e.Index = strconv.Itoa(*top)
				e.Path = e.Title
				*top++
			}
			m.Entries = append(m.Entries, e)
		case len(w) > 0 && w[0] == "submenu" && strings.HasSuffix(t, "{") && sub == nil:
			title, _, _ := parseHeader(t)
			sub = &struct {
				title string
				index int
				n     int
				depth int
			}{title, *top, 0, depth}
			*top++
			depth++
		default:
			if lpmName != "" && file == "grub.cfg" && isHookLine(t, lpmName) {
				m.Hooked = true
				m.parse(lpmText, lpmName, "", "", top)
			}
			if depth == 0 && len(w) >= 1 {
				a := w[0]
				if a == "set" && len(w) >= 2 {
					a = w[1]
				}
				if v, ok := strings.CutPrefix(a, "default="); ok {
					m.Default = v
				}
			}
			depth += blocks(t)
			if depth < 0 {
				depth = 0
			}
		}
	}
}

// DefaultEntry returns the entry GRUB boots by default. grubenv is the text
// of grubenv (for saved_entry), "" if there is none.
func (m *Menu) DefaultEntry(grubenv string) (*MenuEntry, error) {
	v := m.Default
	if v == "saved" || strings.Contains(v, "saved_entry") {
		v = ""
		for _, l := range strings.Split(grubenv, "\n") {
			if s, ok := strings.CutPrefix(strings.TrimSpace(l), "saved_entry="); ok {
				v = s
			}
		}
	} else if strings.Contains(v, "$") {
		return nil, fmt.Errorf("the default entry is chosen at boot (default=%s)", m.Default)
	}
	if v == "" {
		v = "0"
	}
	for _, e := range m.Entries {
		if e.Index == v || e.ID == v || e.Path == v || (e.Title == v && !strings.Contains(e.Index, ">")) {
			return e, nil
		}
	}
	return nil, fmt.Errorf("no menu entry matches the default %q", v)
}

// Find returns the entries that boot a release.
func (m *Menu) Find(rel string) []*MenuEntry {
	var out []*MenuEntry
	for _, e := range m.Entries {
		if e.Release() == rel {
			out = append(out, e)
		}
	}
	return out
}

// EntryID is the --id of lpm's entry for a release.
func EntryID(rel string) string { return "lpm-" + rel }

// NewEntry makes the menu entry of release rel from tmpl (usually grub.cfg's
// default entry): its lines with the kernel and initramfs file names of the
// new release, and the command line cmdline when it is not empty. initrd
// says whether the release has an initramfs (its file name, without the
// directory); "" drops the initrd line. Without a template the entry loads
// bootDir-relative paths (bootPrefix: "" when /boot is a partition of its
// own, else "/boot").
func NewEntry(tmpl *MenuEntry, rel, title, cmdline, initrd, bootPrefix string) (string, error) {
	var body []string
	img := bootPrefix + "/vmlinuz-" + rel
	switch {
	case tmpl != nil:
		old := tmpl.Release()
		imgDir := path.Dir(tmpl.Image)
		img = path.Join(imgDir, "vmlinuz-"+rel)
		if old != "" && strings.Contains(path.Base(tmpl.Image), old) {
			img = path.Join(imgDir, strings.Replace(path.Base(tmpl.Image), old, rel, 1))
		}
		sawLinux := false
		for _, l := range tmpl.Body {
			f := splitWords(l)
			switch {
			case len(f) >= 2 && (f[0] == "linux" || f[0] == "linuxefi" || f[0] == "linux16"):
				args := f[2:]
				if cmdline != "" {
					args = splitWords(cmdline)
				}
				body = append(body, linuxLine(f[0], device(f[1])+img, args))
				sawLinux = true
			case len(f) >= 1 && (f[0] == "initrd" || f[0] == "initrdefi" || f[0] == "initrd16"):
				if initrd == "" {
					continue
				}
				var ps []string
				replaced := false
				for _, p := range f[1:] {
					if old != "" && strings.Contains(path.Base(p), old) {
						p = device(p) + path.Join(path.Dir(stripDev(p)), strings.Replace(path.Base(p), old, rel, 1))
						replaced = true
					}
					ps = append(ps, p)
				}
				if !replaced { // an initramfs not named after the release: the last one is the kernel's
					p := ps[len(ps)-1]
					ps[len(ps)-1] = device(p) + path.Join(path.Dir(stripDev(p)), initrd)
				}
				q := make([]string, len(ps))
				for i, p := range ps {
					q[i] = GrubQuote(p)
				}
				body = append(body, f[0]+" "+strings.Join(q, " "))
			case len(f) >= 1 && f[0] == "echo" && old != "":
				body = append(body, strings.ReplaceAll(l, old, rel))
			default:
				body = append(body, l)
			}
		}
		if !sawLinux {
			return "", errors.New("the template entry has no linux line")
		}
		if initrd != "" && tmpl.Initrd == nil {
			body = append(body, "initrd "+GrubQuote(path.Join(imgDir, initrd)))
		}
	default:
		if cmdline == "" {
			return "", errors.New("no default entry in grub.cfg to copy the kernel command line from: set cmdline in kernel.toml")
		}
		body = append(body, linuxLine("linux", img, splitWords(cmdline)))
		if initrd != "" {
			body = append(body, "initrd "+GrubQuote(bootPrefix+"/"+initrd))
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "menuentry %s --id %s", GrubQuote(title), GrubQuote(EntryID(rel)))
	if tmpl != nil {
		for _, k := range tmpl.Keep {
			b.WriteString(" " + GrubQuote(k))
		}
	}
	b.WriteString(" {\n")
	for _, l := range body {
		b.WriteString("\t" + l + "\n")
	}
	b.WriteString("}\n")
	return b.String(), nil
}

func linuxLine(cmd, img string, args []string) string {
	q := []string{cmd, GrubQuote(img)}
	for _, a := range args {
		q = append(q, GrubQuote(a))
	}
	return strings.Join(q, " ")
}

// EntryTitle names a new entry after the template's title, with the old
// release replaced ("Linux From Scratch 13.1 - Dinit (7.3.8-luks-next)").
func EntryTitle(tmpl *MenuEntry, rel, osName string) string {
	if tmpl != nil {
		if old := tmpl.Release(); old != "" && strings.Contains(tmpl.Title, old) {
			return strings.ReplaceAll(tmpl.Title, old, rel)
		}
	}
	if osName == "" {
		osName = "Linux"
	}
	return osName + " (" + rel + ")"
}

// GrubFile is the text of lpm's file with entries (newest first).
func GrubFile(entries []string) string {
	var b strings.Builder
	b.WriteString("# Kernels installed by lpm kernel. Written by lpm: do not edit; lpm kernel\n")
	b.WriteString("# install/remove/clean rewrite it. grub.cfg reads it with the line that\n")
	b.WriteString("# `lpm kernel grub` shows.\n")
	if len(entries) > 0 {
		b.WriteString(TryBlock)
	}
	for _, e := range entries {
		b.WriteString("\n" + strings.TrimRight(e, "\n") + "\n")
	}
	return b.String()
}

// HookLine is the line grub.cfg needs to read lpm's file name (in the
// directory of grub.cfg).
func HookLine(name string) string {
	return fmt.Sprintf(`if [ -f "${config_directory}/%[1]s" ]; then source "${config_directory}/%[1]s"; elif [ -f "${prefix}/%[1]s" ]; then source "${prefix}/%[1]s"; fi`, name)
}

// AddHook appends HookLine to grub.cfg text.
func AddHook(cfg, name string) string {
	if !strings.HasSuffix(cfg, "\n") && cfg != "" {
		cfg += "\n"
	}
	return cfg + "\n# kernels installed by lpm (lpm kernel)\n" + HookLine(name) + "\n"
}

// SetDefault makes value the default entry of grub.cfg text: the one
// top-level "set default=" line is changed, or, when there is none, one is
// added before the first menu entry. Several default lines, or one that
// takes the default from a variable, are left to the user.
func SetDefault(cfg, value string) (string, error) {
	lines := strings.Split(cfg, "\n")
	var at []int
	first := -1
	depth := 0
	for i, l := range lines {
		t := strings.TrimSpace(l)
		w := splitWords(t)
		if len(w) > 0 && (w[0] == "menuentry" || w[0] == "submenu") && first < 0 && depth == 0 {
			first = i
		}
		if len(w) >= 1 {
			a := w[0]
			if a == "set" && len(w) >= 2 {
				a = w[1]
			}
			if strings.HasPrefix(a, "default=") {
				if depth > 0 {
					return "", fmt.Errorf("grub.cfg sets the default inside a block (line %d); change it by hand", i+1)
				}
				at = append(at, i)
			}
		}
		if !strings.HasPrefix(t, "#") {
			depth += blocks(t)
		}
	}
	line := "set default=" + GrubQuote(value)
	switch len(at) {
	case 0:
		if first < 0 {
			return "", errors.New("grub.cfg has no menu entries")
		}
		lines = append(lines[:first], append([]string{line, ""}, lines[first:]...)...)
	case 1:
		w := splitWords(strings.TrimSpace(lines[at[0]]))
		v := ""
		for _, x := range w {
			if s, ok := strings.CutPrefix(x, "default="); ok {
				v = s
			}
		}
		if strings.Contains(v, "$") || v == "saved" {
			return "", fmt.Errorf("grub.cfg takes the default from a variable (line %d: %s); use grub-set-default or change it by hand", at[0]+1, strings.TrimSpace(lines[at[0]]))
		}
		indent := lines[at[0]][:len(lines[at[0]])-len(strings.TrimLeft(lines[at[0]], " \t"))]
		lines[at[0]] = indent + line
	default:
		return "", fmt.Errorf("grub.cfg sets the default %d times; change it by hand", len(at))
	}
	return strings.Join(lines, "\n"), nil
}

// ScriptCheck validates GRUB script text with grub-script-check when it is
// installed (ran is false when it is not).
func ScriptCheck(text string) (ran bool, err error) {
	bin, lerr := exec.LookPath("grub-script-check")
	if lerr != nil {
		for _, p := range []string{"/usr/bin/grub-script-check", "/usr/sbin/grub-script-check", "/usr/local/bin/grub-script-check"} {
			if fi, e := os.Stat(p); e == nil && !fi.IsDir() {
				bin = p
			}
		}
		if bin == "" {
			return false, nil
		}
	}
	f, err := os.CreateTemp("", "lpm-grub-*.cfg")
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return false, err
	}
	f.Close()
	var out bytes.Buffer
	cmd := exec.Command(bin, f.Name())
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return true, fmt.Errorf("grub-script-check: %v: %s", err, strings.TrimSpace(out.String()))
	}
	return true, nil
}

// HookedName reports whether grub.cfg text reads the file name.
func HookedName(cfg, name string) bool {
	for _, l := range strings.Split(cfg, "\n") {
		t := strings.TrimSpace(l)
		if !strings.HasPrefix(t, "#") && isHookLine(t, name) {
			return true
		}
	}
	return false
}

// SameDir reports whether lpm's file is next to grub.cfg (HookLine finds it
// only there).
func SameDir(grubCfg, grubFile string) bool {
	return filepath.Clean(filepath.Dir(grubCfg)) == filepath.Clean(filepath.Dir(grubFile))
}

// TryBlock boots the entry lpm kernel try put in grubenv once: GRUB reads
// lpm_next, makes it the default and clears it in grubenv before booting,
// so a kernel that does not come up is not booted again.
const TryBlock = `
# lpm kernel try: boot lpm_next (grubenv) once
if [ -s "${prefix}/grubenv" ]; then
  load_env lpm_next
  if [ -n "${lpm_next}" ]; then
    set default="${lpm_next}"
    set lpm_next=
    save_env lpm_next
  fi
fi
`

// EnvSize is the size of a GRUB environment block (grubenv).
const EnvSize = 1024

const envHeader = "# GRUB Environment Block\n# WARNING: Do not edit this file by tools other than grub-editenv!!!\n"

// EnvGet returns a variable of a grubenv block.
func EnvGet(env, key string) string {
	for _, l := range strings.Split(env, "\n") {
		if k, v, ok := strings.Cut(l, "="); ok && !strings.HasPrefix(l, "#") && k == key {
			return v
		}
	}
	return ""
}

// EnvSet returns grubenv text with key set to value ("" removes it), as
// grub-editenv writes it: the variables, padded with '#' to EnvSize bytes.
func EnvSet(env, key, value string) (string, error) {
	if strings.ContainsAny(key, "=\n\\#") || key == "" || strings.ContainsAny(value, "\n\\") {
		return "", fmt.Errorf("grubenv: %q=%q cannot be written", key, value)
	}
	var vars []string
	for _, l := range strings.Split(env, "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if k, _, ok := strings.Cut(l, "="); ok && k != key {
			vars = append(vars, l)
		}
	}
	if value != "" {
		vars = append(vars, key+"="+value)
	}
	out := envHeader
	for _, v := range vars {
		out += v + "\n"
	}
	if len(out) > EnvSize {
		return "", fmt.Errorf("grubenv: the variables do not fit in %d bytes", EnvSize)
	}
	return out + strings.Repeat("#", EnvSize-len(out)), nil
}

// RemoveEntries removes grub.cfg's top-level menu entries whose linux line
// boots rel and returns their titles. An entry for rel inside a submenu is
// left to the user (error).
func RemoveEntries(cfg, rel string) (string, []string, error) {
	lines := strings.Split(cfg, "\n")
	var out, titles []string
	boots := func(block []string) bool {
		for _, l := range block {
			f := strings.Fields(l)
			if len(f) >= 2 && f[0] == "linux" && path.Base(f[1]) == "vmlinuz-"+rel {
				return true
			}
		}
		return false
	}
	depth := 0
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		trim := strings.TrimSpace(l)
		if depth == 0 && strings.HasPrefix(trim, "menuentry") {
			// the entry: up to its closing brace
			block := []string{l}
			d := strings.Count(l, "{") - strings.Count(l, "}")
			j := i
			for d > 0 && j+1 < len(lines) {
				j++
				block = append(block, lines[j])
				d += strings.Count(lines[j], "{") - strings.Count(lines[j], "}")
			}
			if d != 0 {
				return cfg, nil, errors.New("grub.cfg: a menu entry is not closed")
			}
			if boots(block) {
				titles = append(titles, entryTitle(trim))
				i = j
				// and one blank line after it
				if i+1 < len(lines) && strings.TrimSpace(lines[i+1]) == "" {
					i++
				}
				continue
			}
			out = append(out, block...)
			i = j
			continue
		}
		if depth > 0 && strings.HasPrefix(trim, "linux") {
			if f := strings.Fields(trim); len(f) >= 2 && path.Base(f[1]) == "vmlinuz-"+rel {
				return cfg, nil, fmt.Errorf("grub.cfg boots %s inside a submenu: remove that entry by hand", rel)
			}
		}
		depth += strings.Count(l, "{") - strings.Count(l, "}")
		out = append(out, l)
	}
	return strings.Join(out, "\n"), titles, nil
}

// entryTitle is the quoted title of a menuentry line.
func entryTitle(line string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(line, "menuentry"))
	if rest != "" && (rest[0] == '"' || rest[0] == '\'') {
		if j := strings.IndexByte(rest[1:], rest[0]); j >= 0 {
			return rest[1 : j+1]
		}
	}
	return rest
}
