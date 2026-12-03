package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Editor changes getod.toml as text so that the user's comments, ordering and
// layout survive: a changed key is rewritten in place (keeping its trailing
// comment), a new key is added at the end of its table, and a removed source
// takes only its own lines with it.
type Editor struct {
	lines []string
}

// NewEditor starts editing src.
func NewEditor(src string) *Editor {
	src = strings.TrimSuffix(src, "\n")
	if src == "" {
		return &Editor{}
	}
	return &Editor{lines: strings.Split(src, "\n")}
}

// String returns the edited text (with a final newline).
func (e *Editor) String() string {
	if len(e.lines) == 0 {
		return ""
	}
	return strings.Join(e.lines, "\n") + "\n"
}

// span is a table: the header line (-1 for the top level) up to end
// (exclusive, the next header or EOF).
type span struct {
	name  string
	array bool
	start int
	end   int
}

// header parses a table header line.
func header(line string) (name string, array, ok bool) {
	t := strings.TrimSpace(stripComment(line))
	switch {
	case strings.HasPrefix(t, "[[") && strings.HasSuffix(t, "]]"):
		return strings.TrimSpace(t[2 : len(t)-2]), true, true
	case strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]"):
		return strings.TrimSpace(t[1 : len(t)-1]), false, true
	}
	return "", false, false
}

// spans splits the document into tables. Multi-line arrays are skipped so
// a "[" line inside one is not taken for a header.
func (e *Editor) spans() []span {
	out := []span{{start: -1}}
	for i := 0; i < len(e.lines); i++ {
		if name, arr, ok := header(e.lines[i]); ok {
			out[len(out)-1].end = i
			out = append(out, span{name: name, array: arr, start: i})
			continue
		}
		if _, _, end, ok := e.keyAt(i); ok {
			i = end - 1
		}
	}
	out[len(out)-1].end = len(e.lines)
	return out
}

// keyAt parses a key line: its key, raw value text and the line after the
// value (multi-line arrays span several lines).
func (e *Editor) keyAt(i int) (key, val string, end int, ok bool) {
	line := strings.TrimSpace(stripComment(e.lines[i]))
	if line == "" || strings.HasPrefix(line, "[") {
		return "", "", 0, false
	}
	eq := strings.IndexByte(line, '=')
	if eq < 0 {
		return "", "", 0, false
	}
	key = strings.Trim(strings.TrimSpace(line[:eq]), `"`)
	val = strings.TrimSpace(line[eq+1:])
	end = i + 1
	for strings.HasPrefix(val, "[") && !balanced(val) && end < len(e.lines) {
		val += " " + strings.TrimSpace(stripComment(e.lines[end]))
		end++
	}
	return key, val, end, true
}

// find returns the line range of key inside sp.
func (e *Editor) find(sp span, key string) (start, end int, ok bool) {
	for i := sp.start + 1; i < sp.end; i++ {
		k, _, end, isKey := e.keyAt(i)
		if !isKey {
			continue
		}
		if k == key {
			return i, end, true
		}
		i = end - 1
	}
	return 0, 0, false
}

func (e *Editor) table(name string) (span, bool) {
	for _, sp := range e.spans() {
		if !sp.array && sp.name == name && sp.start >= 0 {
			return sp, true
		}
	}
	return span{}, false
}

// sourceSpan finds the [[source]] block with the given name.
func (e *Editor) sourceSpan(name string) (span, bool) {
	for _, sp := range e.spans() {
		if !sp.array || sp.name != "source" {
			continue
		}
		if s, _, ok := e.find(sp, "name"); ok {
			_, v, _, _ := e.keyAt(s)
			if x, err := parseValue(v); err == nil && x == name {
				return sp, true
			}
		}
	}
	return span{}, false
}

// replaceLine rewrites "key = old  # comment" with a new value, keeping the
// comment in its column where possible.
func replaceLine(line, lit string) string {
	eq := strings.IndexByte(line, '=')
	rest := line[eq+1:]
	cs := len(stripComment(rest))
	val, comment := rest[:cs], rest[cs:]
	trimmed := strings.TrimLeft(val, " \t")
	lead := val[:len(val)-len(trimmed)]
	if lead == "" {
		lead = " "
	}
	if comment == "" {
		return line[:eq+1] + lead + lit
	}
	pad := len(trimmed) - len(lit)
	if pad < 1 {
		pad = 1
	}
	return line[:eq+1] + lead + lit + strings.Repeat(" ", pad) + comment
}

// setIn sets key in sp to the TOML literal lit.
func (e *Editor) setIn(sp span, key, lit string) {
	if s, end, ok := e.find(sp, key); ok {
		nl := replaceLine(e.lines[s], lit)
		if end-s > 1 { // multi-line array becomes one line
			nl = e.lines[s][:strings.IndexByte(e.lines[s], '=')+1] + " " + lit
		}
		e.lines = append(e.lines[:s], append([]string{nl}, e.lines[end:]...)...)
		return
	}
	// after the table's last key (comments and blank lines that follow it
	// belong to whatever comes next)
	at := sp.start + 1
	for i := sp.start + 1; i < sp.end; i++ {
		if _, _, end, ok := e.keyAt(i); ok {
			at = end
			i = end - 1
		}
	}
	e.insert(at, tomlKey(key)+" = "+lit)
}

func (e *Editor) insert(at int, lines ...string) {
	e.lines = append(e.lines[:at], append(lines, e.lines[at:]...)...)
}

func (e *Editor) unsetIn(sp span, key string) bool {
	s, end, ok := e.find(sp, key)
	if !ok {
		return false
	}
	e.lines = append(e.lines[:s], e.lines[end:]...)
	return true
}

// Set sets key in [table] (created at the end of the file if missing) to a
// TOML literal.
func (e *Editor) Set(table, key, lit string) {
	sp, ok := e.table(table)
	if !ok {
		if n := len(e.lines); n > 0 && strings.TrimSpace(e.lines[n-1]) != "" {
			e.lines = append(e.lines, "")
		}
		e.lines = append(e.lines, "["+table+"]")
		sp = span{name: table, start: len(e.lines) - 1, end: len(e.lines)}
	}
	e.setIn(sp, key, lit)
}

// Unset removes key from [table]; it reports whether the key was there.
func (e *Editor) Unset(table, key string) bool {
	sp, ok := e.table(table)
	return ok && e.unsetIn(sp, key)
}

// SetSource sets key in the [[source]] block named name.
func (e *Editor) SetSource(name, key, lit string) error {
	sp, ok := e.sourceSpan(name)
	if !ok {
		return fmt.Errorf("source %q is not defined in the configuration file", name)
	}
	e.setIn(sp, key, lit)
	return nil
}

// UnsetSource removes key from the [[source]] block named name.
func (e *Editor) UnsetSource(name, key string) error {
	sp, ok := e.sourceSpan(name)
	if !ok {
		return fmt.Errorf("source %q is not defined in the configuration file", name)
	}
	e.unsetIn(sp, key)
	return nil
}

// AddSource appends a [[source]] block in the format Save writes.
func (e *Editor) AddSource(s *Source) {
	var b strings.Builder
	writeSource(&b, s)
	if n := len(e.lines); n > 0 && strings.TrimSpace(e.lines[n-1]) != "" {
		e.lines = append(e.lines, "")
	}
	e.lines = append(e.lines, strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")...)
}

// RemoveSource deletes the [[source]] block named name, with comment lines
// directly above its header.
func (e *Editor) RemoveSource(name string) error {
	sp, ok := e.sourceSpan(name)
	if !ok {
		return fmt.Errorf("source %q is not defined in the configuration file", name)
	}
	comment := func(i int) bool { return strings.HasPrefix(strings.TrimSpace(e.lines[i]), "#") }
	blank := func(i int) bool { return strings.TrimSpace(e.lines[i]) == "" }
	start, end := sp.start, sp.end
	for start > 0 && comment(start-1) {
		start--
	}
	if end < len(e.lines) { // comments right above the next header belong to it
		for end > sp.start+1 && comment(end-1) {
			end--
		}
	}
	e.lines = append(e.lines[:start], e.lines[end:]...)
	// one blank line between the neighbours, none at the end
	for start > 0 && start < len(e.lines) && blank(start-1) && blank(start) {
		e.lines = append(e.lines[:start], e.lines[start+1:]...)
	}
	for n := len(e.lines); n > 0 && blank(n-1); n-- {
		e.lines = e.lines[:n-1]
	}
	return nil
}

// Edit applies fn to the configuration file's text, checks that the result
// still loads and writes it atomically; c is updated from the new text.
func (c *Config) Edit(fn func(e *Editor) error) error {
	path := c.Paths.ConfigFile()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := c.Save(); err != nil {
			return err
		}
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return err
	}
	e := NewEditor(string(data))
	if err := fn(e); err != nil {
		return err
	}
	text := e.String()
	nc := &Config{Paths: c.Paths}
	if err := nc.parse(text); err != nil {
		return fmt.Errorf("the edited configuration would not load: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.WriteFile(tmp, []byte(text), mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	c.Settings, c.Route, c.Sources, c.Prefer = nc.Settings, nc.Route, nc.Sources, nc.Prefer
	return nil
}

// FileSettings returns the keys present in the file's [settings] table (to
// tell explicit values from defaults).
func (c *Config) FileSettings() map[string]bool {
	out := map[string]bool{}
	data, err := os.ReadFile(c.Paths.ConfigFile())
	if err != nil {
		return out
	}
	doc, err := parseTOML(string(data))
	if err != nil {
		return out
	}
	for k := range doc.Tables["settings"] {
		out[k] = true
	}
	return out
}

// Literal formats values for Editor.
func Literal(v any) string {
	switch x := v.(type) {
	case string:
		return tomlString(x)
	case []string:
		return tomlList(x)
	case bool:
		return fmt.Sprint(x)
	case int:
		return fmt.Sprint(x)
	}
	panic(fmt.Sprintf("config.Literal: unsupported %T", v))
}
