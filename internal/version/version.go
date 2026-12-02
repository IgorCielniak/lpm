// Package version implements the version comparison rules of each
// packaging ecosystem and dependency-constraint matching.
package version

import (
	"strings"
)

// Scheme compares two version strings: -1, 0 or 1.
type Scheme interface {
	Compare(a, b string) int
	Name() string
}

// ForBackend returns the scheme used by a backend.
func ForBackend(b string) Scheme {
	switch b {
	case "deb":
		return Dpkg{}
	case "rpm":
		return RPM{}
	case "pacman":
		return Alpm{}
	case "apk", "gentoo": // Gentoo's PMS ordering matches apk's (_alpha … _p, -rN)
		return APK{}
	case "xbps":
		return XBPS{}
	}
	return Dpkg{}
}

// Op is a relational operator.
type Op string

const (
	Any Op = ""
	EQ  Op = "="
	LT  Op = "<"
	LE  Op = "<="
	GT  Op = ">"
	GE  Op = ">="
	NE  Op = "!="
	Fuz Op = "~" // apk fuzzy: version prefix match
)

// NormalizeOp maps ecosystem spellings to Op.
func NormalizeOp(s string) Op {
	switch strings.TrimSpace(s) {
	case "=", "==":
		return EQ
	case "<<", "<":
		return LT
	case "<=", "=<":
		return LE
	case ">>", ">":
		return GT
	case ">=", "=>":
		return GE
	case "!=":
		return NE
	case "~", "~=":
		return Fuz
	}
	return Any
}

// Constraint is a parsed dependency atom such as "libfoo>=1.2".
type Constraint struct {
	Name    string `json:",omitempty"`
	Op      Op     `json:",omitempty"`
	Version string `json:",omitempty"`
	Arch    string `json:",omitempty"` // deb arch qualifier (":any", ":amd64"), informational
}

func (c Constraint) String() string {
	if c.Op == Any {
		return c.Name
	}
	return c.Name + string(c.Op) + c.Version
}

// Satisfied reports whether version have satisfies op/want under s.
func Satisfied(s Scheme, have string, op Op, want string) bool {
	if op == Any {
		return true
	}
	if have == "" {
		return false
	}
	if op == Fuz {
		// apk "~1.2" matches 1.2, 1.2.x, 1.2-rN, 1.2_suffix — not 1.20
		return have == want || strings.HasPrefix(have, want+".") || strings.HasPrefix(have, want+"-") ||
			strings.HasPrefix(have, want+"_")
	}
	// rpm/alpm: a constraint without release matches any release.
	switch s.(type) {
	case RPM, Alpm:
		if !strings.Contains(want, "-") {
			if i := strings.LastIndexByte(have, '-'); i > 0 {
				have = have[:i]
			}
		}
	case APK:
		if !strings.Contains(want, "-r") {
			if i := strings.LastIndex(have, "-r"); i > 0 {
				have = have[:i]
			}
		}
	}
	c := s.Compare(have, want)
	switch op {
	case EQ:
		return c == 0
	case NE:
		return c != 0
	case LT:
		return c < 0
	case LE:
		return c <= 0
	case GT:
		return c > 0
	case GE:
		return c >= 0
	}
	return false
}

// ParseAtom parses "name", "name>=1.0", "name (>= 1.0)", "name = 1.0".
func ParseAtom(s string) Constraint {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '('); i >= 0 && opStart(s[i+1:]) { // deb / rpm style
		name := strings.TrimSpace(s[:i])
		rest := strings.TrimSuffix(strings.TrimSpace(s[i+1:]), ")")
		rest = strings.TrimSpace(rest)
		j := 0
		for j < len(rest) && strings.ContainsRune("<>=!~", rune(rest[j])) {
			j++
		}
		c := Constraint{Name: name, Op: NormalizeOp(rest[:j]), Version: strings.TrimSpace(rest[j:])}
		return splitArch(c)
	}
	for i := 0; i < len(s); i++ {
		if strings.ContainsRune("<>=!~", rune(s[i])) {
			j := i
			for j < len(s) && strings.ContainsRune("<>=!~", rune(s[j])) {
				j++
			}
			c := Constraint{Name: strings.TrimSpace(s[:i]), Op: NormalizeOp(s[i:j]), Version: strings.TrimSpace(s[j:])}
			return splitArch(c)
		}
	}
	if f := strings.Fields(s); len(f) == 3 { // "name >= 1.0"
		return splitArch(Constraint{Name: f[0], Op: NormalizeOp(f[1]), Version: f[2]})
	}
	return splitArch(Constraint{Name: s})
}

func opStart(s string) bool {
	s = strings.TrimSpace(s)
	return s != "" && strings.ContainsRune("<>=!~", rune(s[0]))
}

var archQualifiers = map[string]bool{
	"any": true, "native": true, "all": true, "amd64": true, "arm64": true, "armhf": true,
	"armel": true, "i386": true, "riscv64": true, "ppc64el": true, "s390x": true,
}

func splitArch(c Constraint) Constraint {
	if i := strings.LastIndexByte(c.Name, ':'); i > 0 && archQualifiers[c.Name[i+1:]] {
		c.Arch = c.Name[i+1:]
		c.Name = c.Name[:i]
	}
	return c
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isAlpha(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isAlnum(c byte) bool { return isDigit(c) || isAlpha(c) }

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// cmpNumStr compares two digit strings numerically without overflow.
func cmpNumStr(a, b string) int {
	a = strings.TrimLeft(a, "0")
	b = strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		return cmpInt(len(a), len(b))
	}
	return cmpInt(strings.Compare(a, b), 0)
}

func atoi(s string) int {
	n := 0
	for i := 0; i < len(s) && isDigit(s[i]); i++ {
		n = n*10 + int(s[i]-'0')
		if n > 1<<30 {
			break
		}
	}
	return n
}
