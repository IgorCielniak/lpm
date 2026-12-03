package config

import (
	"fmt"
	"strconv"
	"strings"
)

// A tiny TOML subset parser: comments, [table], [[array.of.tables]],
// key = "str" | 'str' | """multi-line""" | '''multi-line''' | int | bool |
// [list of scalars]. Enough for lpm.toml without pulling in a dependency.

type tomlDoc struct {
	Tables map[string]map[string]any   // [name]
	Arrays map[string][]map[string]any // [[name]]
}

func parseTOML(src string) (*tomlDoc, error) {
	doc := &tomlDoc{Tables: map[string]map[string]any{"": {}}, Arrays: map[string][]map[string]any{}}
	cur := doc.Tables[""]
	lines := strings.Split(src, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(stripComment(lines[i]))
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "[["):
			if !strings.HasSuffix(line, "]]") {
				return nil, fmt.Errorf("line %d: bad array table header", i+1)
			}
			name := strings.TrimSpace(line[2 : len(line)-2])
			cur = map[string]any{}
			doc.Arrays[name] = append(doc.Arrays[name], cur)
		case strings.HasPrefix(line, "["):
			if !strings.HasSuffix(line, "]") {
				return nil, fmt.Errorf("line %d: bad table header", i+1)
			}
			name := strings.TrimSpace(line[1 : len(line)-1])
			if doc.Tables[name] == nil {
				doc.Tables[name] = map[string]any{}
			}
			cur = doc.Tables[name]
		default:
			eq := strings.IndexByte(line, '=')
			if eq < 0 {
				return nil, fmt.Errorf("line %d: expected key = value", i+1)
			}
			key := strings.Trim(strings.TrimSpace(line[:eq]), `"`)
			val := strings.TrimSpace(line[eq+1:])
			if q := val[:min(3, len(val))]; q == `"""` || q == "'''" {
				// the raw text after = (comments are part of the string)
				raw := lines[i][strings.IndexByte(lines[i], '=')+1:]
				raw = strings.TrimLeft(raw, " \t")[3:]
				body, rest, ok := strings.Cut(raw, q)
				start := i
				if !ok {
					// a newline right after the opening quotes is dropped
					if body = raw; strings.TrimSpace(body) == "" {
						body = ""
					} else {
						body += "\n"
					}
					for !ok {
						if i++; i >= len(lines) {
							return nil, fmt.Errorf("line %d: unterminated %s string", start+1, q)
						}
						var part string
						part, rest, ok = strings.Cut(lines[i], q)
						body += part
						if !ok {
							body += "\n"
						}
					}
				}
				if r := strings.TrimSpace(stripComment(rest)); r != "" {
					return nil, fmt.Errorf("line %d: unexpected %q after string", i+1, r)
				}
				if q == `"""` {
					var err error
					if body, err = unescapeBasic(body); err != nil {
						return nil, fmt.Errorf("line %d: %v", start+1, err)
					}
				}
				cur[key] = body
				continue
			}
			// multi-line arrays
			for strings.HasPrefix(val, "[") && !balanced(val) && i+1 < len(lines) {
				i++
				val += " " + strings.TrimSpace(stripComment(lines[i]))
			}
			v, err := parseValue(val)
			if err != nil {
				return nil, fmt.Errorf("line %d: %v", i+1, err)
			}
			cur[key] = v
		}
	}
	return doc, nil
}

func balanced(s string) bool {
	depth, inStr := 0, byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr != 0 {
			if c == '\\' && inStr == '"' {
				i++
			} else if c == inStr {
				inStr = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			inStr = c
		case '[':
			depth++
		case ']':
			depth--
		}
	}
	return depth == 0
}

func stripComment(s string) string {
	inStr := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr != 0 {
			if c == '\\' && inStr == '"' {
				i++
			} else if c == inStr {
				inStr = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inStr = c
		} else if c == '#' {
			return s[:i]
		}
	}
	return s
}

func parseValue(v string) (any, error) {
	v = strings.TrimSpace(v)
	switch {
	case v == "true":
		return true, nil
	case v == "false":
		return false, nil
	case strings.HasPrefix(v, `"`):
		s, err := strconv.Unquote(v)
		if err != nil {
			return nil, fmt.Errorf("bad string %s", v)
		}
		return s, nil
	case strings.HasPrefix(v, `'`):
		if len(v) < 2 || !strings.HasSuffix(v, `'`) {
			return nil, fmt.Errorf("bad literal string %s", v)
		}
		return v[1 : len(v)-1], nil
	case strings.HasPrefix(v, "["):
		if !strings.HasSuffix(v, "]") {
			return nil, fmt.Errorf("bad array %s", v)
		}
		inner := strings.TrimSpace(v[1 : len(v)-1])
		var out []any
		for _, part := range splitTop(inner) {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			x, err := parseValue(part)
			if err != nil {
				return nil, err
			}
			out = append(out, x)
		}
		return out, nil
	}
	n, err := strconv.ParseInt(strings.ReplaceAll(v, "_", ""), 0, 64)
	if err != nil {
		return nil, fmt.Errorf("unsupported value %q", v)
	}
	return n, nil
}

// unescapeBasic processes the escapes of a """ string.
func unescapeBasic(s string) (string, error) {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\\':
			if i+1 < len(s) {
				b.WriteByte(c)
				i++
				b.WriteByte(s[i])
			}
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	out, err := strconv.Unquote(b.String())
	if err != nil {
		return "", fmt.Errorf("bad escape in string")
	}
	return out, nil
}

// ParseTOML parses the TOML subset lpm reads (see parseTOML) into its
// tables; top-level keys are in the "" table.
func ParseTOML(src string) (map[string]map[string]any, error) {
	d, err := parseTOML(src)
	if err != nil {
		return nil, err
	}
	return d.Tables, nil
}

func splitTop(s string) []string {
	var parts []string
	depth, inStr, start := 0, byte(0), 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr != 0 {
			if c == '\\' && inStr == '"' {
				i++
			} else if c == inStr {
				inStr = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			inStr = c
		case '[':
			depth++
		case ']':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}

// encoding helpers

func tomlString(s string) string { return strconv.Quote(s) }

func tomlList(l []string) string {
	q := make([]string, len(l))
	for i, s := range l {
		q[i] = strconv.Quote(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}
