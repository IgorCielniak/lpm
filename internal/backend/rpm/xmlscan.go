package rpm

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strconv"
	"unicode/utf8"

	"github.com/IgorCielniak/getod/internal/pkg"
)

// scanner is a minimal streaming XML pull tokenizer for machine-generated
// repository metadata. It handles elements, attributes, character data,
// entities, comments, processing instructions and CDATA; it does not
// validate. It is ~10x faster than encoding/xml.
type scanner struct {
	r       *bufio.Reader
	kind    int // tStart, tEnd, tText
	name    []byte
	attrs   [][2][]byte
	selfEnd bool
	text    []byte
	tag     []byte
	pending bool // synthesize an end token after a self-closing start
}

const (
	tStart = iota + 1
	tEnd
	tText
)

func newScanner(r io.Reader) *scanner {
	return &scanner{r: bufio.NewReaderSize(r, 1<<20)}
}

// readUntil returns bytes up to and including delim (copied when the
// buffer had to grow).
func (s *scanner) readUntil(delim byte, dst []byte) ([]byte, error) {
	dst = dst[:0]
	for {
		b, err := s.r.ReadSlice(delim)
		dst = append(dst, b...)
		if err == bufio.ErrBufferFull {
			continue
		}
		return dst, err
	}
}

func (s *scanner) next() error {
	if s.pending {
		s.pending = false
		s.kind = tEnd
		return nil
	}
	for {
		c, err := s.r.ReadByte()
		if err != nil {
			return err
		}
		if c != '<' {
			s.r.UnreadByte()
			t, err := s.readUntil('<', s.text)
			if err == io.EOF {
				return io.EOF
			}
			if err != nil {
				return err
			}
			s.r.UnreadByte()
			s.text = unescape(t[:len(t)-1])
			s.kind = tText
			return nil
		}
		// tag
		t, err := s.readUntil('>', s.tag)
		if err != nil {
			return errors.New("xml: unterminated tag")
		}
		// '>' may appear inside quoted attribute values
		for quotesOpen(t) {
			more, err := s.readUntil('>', nil)
			if err != nil {
				return errors.New("xml: unterminated attribute")
			}
			t = append(t, more...)
		}
		s.tag = t
		t = t[:len(t)-1]
		switch {
		case bytes.HasPrefix(t, []byte("!--")):
			for !bytes.HasSuffix(t, []byte("--")) {
				more, err := s.readUntil('>', nil)
				if err != nil {
					return err
				}
				t = append(append(t, '>'), more[:len(more)-1]...)
			}
			continue
		case bytes.HasPrefix(t, []byte("![CDATA[")):
			for !bytes.HasSuffix(t, []byte("]]")) {
				more, err := s.readUntil('>', nil)
				if err != nil {
					return err
				}
				t = append(append(t, '>'), more[:len(more)-1]...)
			}
			s.text = append(s.text[:0], t[8:len(t)-2]...)
			s.kind = tText
			return nil
		case len(t) > 0 && (t[0] == '?' || t[0] == '!'):
			continue
		case len(t) > 0 && t[0] == '/':
			s.kind = tEnd
			s.name = bytes.TrimSpace(t[1:])
			return nil
		}
		s.kind = tStart
		s.selfEnd = len(t) > 0 && t[len(t)-1] == '/'
		if s.selfEnd {
			t = t[:len(t)-1]
			s.pending = true
		}
		i := 0
		for i < len(t) && !isSpace(t[i]) {
			i++
		}
		s.name = t[:i]
		s.attrs = s.attrs[:0]
		for i < len(t) {
			for i < len(t) && isSpace(t[i]) {
				i++
			}
			ks := i
			for i < len(t) && t[i] != '=' && !isSpace(t[i]) {
				i++
			}
			key := t[ks:i]
			for i < len(t) && (isSpace(t[i]) || t[i] == '=') {
				i++
			}
			if i >= len(t) {
				break
			}
			q := t[i]
			if q != '"' && q != '\'' {
				break
			}
			i++
			vs := i
			for i < len(t) && t[i] != q {
				i++
			}
			s.attrs = append(s.attrs, [2][]byte{key, unescape(t[vs:i])})
			i++
		}
		return nil
	}
}

// local returns the element name without namespace prefix and the prefix.
func (s *scanner) local() (prefix, local string) {
	if i := bytes.IndexByte(s.name, ':'); i >= 0 {
		return string(s.name[:i]), string(s.name[i+1:])
	}
	return "", string(s.name)
}

func (s *scanner) attr(name string) string {
	for _, a := range s.attrs {
		k := a[0]
		if i := bytes.IndexByte(k, ':'); i >= 0 {
			k = k[i+1:]
		}
		if string(k) == name {
			return string(a[1])
		}
	}
	return ""
}

func quotesOpen(t []byte) bool {
	var q byte
	for _, c := range t {
		if q == 0 && (c == '"' || c == '\'') {
			q = c
		} else if c == q {
			q = 0
		}
	}
	return q != 0
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// unescape decodes XML entities in place when possible.
func unescape(b []byte) []byte {
	i := bytes.IndexByte(b, '&')
	if i < 0 {
		return b
	}
	out := make([]byte, 0, len(b))
	out = append(out, b[:i]...)
	for i < len(b) {
		c := b[i]
		if c != '&' {
			out = append(out, c)
			i++
			continue
		}
		j := bytes.IndexByte(b[i:], ';')
		if j < 0 {
			out = append(out, b[i:]...)
			break
		}
		ent := string(b[i+1 : i+j])
		switch ent {
		case "amp":
			out = append(out, '&')
		case "lt":
			out = append(out, '<')
		case "gt":
			out = append(out, '>')
		case "quot":
			out = append(out, '"')
		case "apos":
			out = append(out, '\'')
		default:
			var n int64 = -1
			if len(ent) > 1 && ent[0] == '#' {
				if ent[1] == 'x' || ent[1] == 'X' {
					n, _ = strconv.ParseInt(ent[2:], 16, 32)
				} else {
					n, _ = strconv.ParseInt(ent[1:], 10, 32)
				}
			}
			if n >= 0 {
				out = utf8.AppendRune(out, rune(n))
			} else {
				out = append(out, b[i:i+j+1]...)
			}
		}
		i += j + 1
	}
	return out
}

// parsePrimaryFast is ParsePrimary on top of scanner.
func parsePrimaryFast(r io.Reader, arches map[string]bool) ([]*pkg.Package, error) {
	s := newScanner(r)
	var out []*pkg.Package
	var x *xPkg
	var text *string
	var list *[]xEntry
	for {
		err := s.next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		switch s.kind {
		case tStart:
			prefix, name := s.local()
			if x == nil {
				if name == "package" {
					x = &xPkg{}
				}
				continue
			}
			text = nil
			if prefix == "" {
				switch name {
				case "name":
					text = &x.Name
				case "arch":
					text = &x.Arch
				case "summary":
					text = &x.Summary
				case "url":
					text = &x.URL
				case "packager":
					text = &x.Packager
				case "checksum":
					x.Checksum.Type = s.attr("type")
					text = &x.Checksum.Value
				case "version":
					x.Version.Epoch, x.Version.Ver, x.Version.Rel = s.attr("epoch"), s.attr("ver"), s.attr("rel")
				case "size":
					x.Size.Package, _ = strconv.ParseInt(s.attr("package"), 10, 64)
					x.Size.Installed, _ = strconv.ParseInt(s.attr("installed"), 10, 64)
				case "location":
					x.Location.Href = s.attr("href")
				case "file":
					x.Format.Files = append(x.Format.Files, "")
					text = &x.Format.Files[len(x.Format.Files)-1]
				}
				continue
			}
			switch name {
			case "license":
				text = &x.Format.License
			case "group":
				text = &x.Format.Group
			case "sourcerpm":
				text = &x.Format.SourceRPM
			case "provides":
				list = &x.Format.Provides
			case "requires":
				list = &x.Format.Requires
			case "conflicts":
				list = &x.Format.Conflicts
			case "obsoletes":
				list = &x.Format.Obsoletes
			case "recommends", "suggests", "supplements", "enhances":
				list = nil
			case "entry":
				if list != nil {
					*list = append(*list, xEntry{Name: s.attr("name"), Flags: s.attr("flags"),
						Epoch: s.attr("epoch"), Ver: s.attr("ver"), Rel: s.attr("rel")})
				}
			}
		case tText:
			if text != nil {
				*text += string(s.text)
			}
		case tEnd:
			if x == nil {
				continue
			}
			text = nil
			_, name := s.local()
			switch name {
			case "provides", "requires", "conflicts", "obsoletes", "recommends", "suggests", "supplements", "enhances":
				list = nil
			case "package":
				if arches == nil || arches[x.Arch] {
					out = append(out, xpkgToPkg(x))
				}
				x = nil
			}
		}
	}
}
