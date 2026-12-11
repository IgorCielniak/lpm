package kernel

import (
	"bufio"
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Configuration: a base .config, the user's fragments on top (lines like
// CONFIG_X=y and "# CONFIG_Y is not set", as scripts/kconfig/merge_config.sh
// takes them), then make olddefconfig. lpm merges in Go, the way
// merge_config.sh -m does (later assignments win), and checks afterwards that
// olddefconfig kept every requested value, as merge_config.sh warns.

// Assign is one requested value: "y", "m", "n" (is not set) or a raw value
// as .config writes it ("\"-luks\"", "1000", "0x10").
type Assign struct {
	Sym   string // without CONFIG_
	Value string
	From  string // file:line, for messages
}

// Fragment is a parsed fragment file.
type Fragment struct {
	Path    string
	Assigns []Assign
}

var (
	assignRE = regexp.MustCompile(`^CONFIG_([A-Za-z0-9_]+)=(.*)$`)
	notSetRE = regexp.MustCompile(`^# CONFIG_([A-Za-z0-9_]+) is not set$`)
)

// ParseFragment reads a fragment; anything but assignments, "is not set"
// lines, comments and blank lines is an error.
func ParseFragment(path string, data []byte) (*Fragment, error) {
	f := &Fragment{Path: path}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		from := fmt.Sprintf("%s:%d", path, n)
		if m := assignRE.FindStringSubmatch(line); m != nil {
			v := strings.TrimSpace(m[2])
			if v == "" {
				return nil, fmt.Errorf("%s: CONFIG_%s has no value", from, m[1])
			}
			f.Assigns = append(f.Assigns, Assign{Sym: m[1], Value: v, From: from})
			continue
		}
		if m := notSetRE.FindStringSubmatch(line); m != nil {
			f.Assigns = append(f.Assigns, Assign{Sym: m[1], Value: "n", From: from})
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		return nil, fmt.Errorf("%s: not a kernel option (CONFIG_X=y or # CONFIG_X is not set): %s", from, line)
	}
	if len(f.Assigns) == 0 {
		return nil, fmt.Errorf("%s: no options", path)
	}
	return f, nil
}

// QuoteString is a string option's value as .config writes it.
func QuoteString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// LocalVersionAssign sets CONFIG_LOCALVERSION.
func LocalVersionAssign(lv string) Assign {
	return Assign{Sym: "LOCALVERSION", Value: QuoteString(lv), From: "--localversion"}
}

// Flatten joins the assignments of fragments in order; a later one replaces
// an earlier one of the same symbol. notes says which were redefined.
func Flatten(frags []*Fragment, extra ...Assign) (out []Assign, notes []string) {
	idx := map[string]int{}
	add := func(a Assign) {
		if i, ok := idx[a.Sym]; ok {
			if out[i].Value != a.Value {
				notes = append(notes, fmt.Sprintf("CONFIG_%s=%s (%s) is redefined as %s by %s", a.Sym, out[i].Value, out[i].From, a.Value, a.From))
			}
			out[i] = a
			return
		}
		idx[a.Sym] = len(out)
		out = append(out, a)
	}
	for _, f := range frags {
		for _, a := range f.Assigns {
			add(a)
		}
	}
	for _, a := range extra {
		add(a)
	}
	return out, notes
}

func line(a Assign) string {
	if a.Value == "n" {
		return "# CONFIG_" + a.Sym + " is not set"
	}
	return "CONFIG_" + a.Sym + "=" + a.Value
}

// Merge applies assignments to a .config: existing lines of a symbol are
// replaced in place, new symbols are appended.
func Merge(base []byte, assigns []Assign) []byte {
	want := map[string]Assign{}
	for _, a := range assigns {
		want[a.Sym] = a
	}
	done := map[string]bool{}
	var b strings.Builder
	sc := bufio.NewScanner(bytes.NewReader(base))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		l := sc.Text()
		t := strings.TrimSpace(l)
		sym := ""
		if m := assignRE.FindStringSubmatch(t); m != nil {
			sym = m[1]
		} else if m := notSetRE.FindStringSubmatch(t); m != nil {
			sym = m[1]
		}
		if a, ok := want[sym]; ok && sym != "" {
			if !done[sym] {
				b.WriteString(line(a) + "\n")
				done[sym] = true
			}
			continue
		}
		b.WriteString(l + "\n")
	}
	var added []string
	for _, a := range assigns {
		if !done[a.Sym] {
			added = append(added, line(a))
			done[a.Sym] = true
		}
	}
	if len(added) > 0 {
		b.WriteString("# lpm kernel: from the fragments\n")
		for _, l := range added {
			b.WriteString(l + "\n")
		}
	}
	return []byte(b.String())
}

// Values reads a .config into symbol → value ("n" for "is not set").
func Values(data []byte) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		t := strings.TrimSpace(sc.Text())
		if m := assignRE.FindStringSubmatch(t); m != nil {
			out[m[1]] = m[2]
		} else if m := notSetRE.FindStringSubmatch(t); m != nil {
			out[m[1]] = "n"
		}
	}
	return out
}

// StringValue unquotes a string option's value.
func StringValue(v string) string {
	if s, err := strconv.Unquote(v); err == nil {
		return s
	}
	return strings.Trim(v, `"`)
}

// Unmet lists requested values the final configuration does not have
// (olddefconfig drops what the dependencies do not allow). A symbol absent
// from the final configuration counts as not set.
func Unmet(final map[string]string, assigns []Assign) []string {
	var out []string
	for _, a := range assigns {
		got, ok := final[a.Sym]
		if !ok {
			got = "n"
		}
		if got == a.Value || (a.Value != "n" && StringValue(got) == StringValue(a.Value) && strings.HasPrefix(a.Value, `"`)) {
			continue
		}
		shown := got
		if shown == "n" {
			shown = "not set"
		}
		want := a.Value
		if want == "n" {
			want = "not set"
		}
		out = append(out, fmt.Sprintf("CONFIG_%s: asked for %s (%s), the configuration has %s", a.Sym, want, a.From, shown))
	}
	return out
}

// Change is one difference between two configurations.
type Change struct {
	Sym, From, To string // "" = absent
}

func (c Change) String() string {
	show := func(v string) string {
		switch v {
		case "":
			return "(absent)"
		case "n":
			return "n"
		}
		return v
	}
	switch {
	case c.From == "":
		return fmt.Sprintf("+%s %s", c.Sym, show(c.To))
	case c.To == "":
		return fmt.Sprintf("-%s %s", c.Sym, show(c.From))
	}
	return fmt.Sprintf(" %s %s -> %s", c.Sym, show(c.From), show(c.To))
}

// Diff compares two configurations the way scripts/diffconfig does: symbols
// removed, added and changed, each group sorted by name. A symbol that is
// absent on one side and "not set" on the other is not a change.
func Diff(base, final map[string]string) []Change {
	var removed, added, changed []Change
	for s, v := range base {
		w, ok := final[s]
		switch {
		case !ok && v != "n":
			removed = append(removed, Change{s, v, ""})
		case ok && w != v:
			changed = append(changed, Change{s, v, w})
		}
	}
	for s, w := range final {
		if _, ok := base[s]; !ok && w != "n" {
			added = append(added, Change{s, "", w})
		}
	}
	for _, l := range [][]Change{removed, added, changed} {
		sort.Slice(l, func(i, j int) bool { return l[i].Sym < l[j].Sym })
	}
	return append(append(removed, added...), changed...)
}
