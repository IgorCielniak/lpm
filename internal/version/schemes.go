package version

import "strings"

// ---------------------------------------------------------------- dpkg

// Dpkg implements Debian version comparison (epoch:upstream-revision).
type Dpkg struct{}

func (Dpkg) Name() string { return "dpkg" }

func (Dpkg) Compare(a, b string) int {
	ea, ua, ra := splitDeb(a)
	eb, ub, rb := splitDeb(b)
	if c := cmpNumStr(ea, eb); c != 0 {
		return c
	}
	if c := verrevcmp(ua, ub); c != 0 {
		return c
	}
	return verrevcmp(ra, rb)
}

func splitDeb(v string) (epoch, up, rev string) {
	epoch = "0"
	if i := strings.IndexByte(v, ':'); i >= 0 {
		epoch, v = v[:i], v[i+1:]
	}
	if i := strings.LastIndexByte(v, '-'); i >= 0 {
		return epoch, v[:i], v[i+1:]
	}
	return epoch, v, ""
}

func debOrder(c byte, end bool) int {
	switch {
	case end:
		return 0
	case isDigit(c):
		return 0
	case isAlpha(c):
		return int(c)
	case c == '~':
		return -1
	}
	return int(c) + 256
}

func verrevcmp(a, b string) int {
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		firstDiff := 0
		for (i < len(a) && !isDigit(a[i])) || (j < len(b) && !isDigit(b[j])) {
			ac := debOrder(byteAt(a, i), i >= len(a))
			bc := debOrder(byteAt(b, j), j >= len(b))
			if ac != bc {
				return cmpInt(ac, bc)
			}
			i++
			j++
		}
		for i < len(a) && a[i] == '0' {
			i++
		}
		for j < len(b) && b[j] == '0' {
			j++
		}
		for i < len(a) && isDigit(a[i]) && j < len(b) && isDigit(b[j]) {
			if firstDiff == 0 {
				firstDiff = int(a[i]) - int(b[j])
			}
			i++
			j++
		}
		if i < len(a) && isDigit(a[i]) {
			return 1
		}
		if j < len(b) && isDigit(b[j]) {
			return -1
		}
		if firstDiff != 0 {
			return cmpInt(firstDiff, 0)
		}
	}
	return 0
}

func byteAt(s string, i int) byte {
	if i < len(s) {
		return s[i]
	}
	return 0
}

// ---------------------------------------------------------------- rpm

// RPM implements rpm's EVR comparison including ~ and ^.
type RPM struct{}

func (RPM) Name() string { return "rpm" }

func (RPM) Compare(a, b string) int {
	ea, va, ra := splitEVR(a)
	eb, vb, rb := splitEVR(b)
	if c := cmpNumStr(ea, eb); c != 0 {
		return c
	}
	if c := rpmvercmp(va, vb); c != 0 {
		return c
	}
	if ra == "" || rb == "" {
		return 0
	}
	return rpmvercmp(ra, rb)
}

func splitEVR(v string) (epoch, ver, rel string) {
	epoch = "0"
	if i := strings.IndexByte(v, ':'); i >= 0 {
		epoch, v = v[:i], v[i+1:]
		if epoch == "" {
			epoch = "0"
		}
	}
	if i := strings.LastIndexByte(v, '-'); i >= 0 {
		return epoch, v[:i], v[i+1:]
	}
	return epoch, v, ""
}

func rpmvercmp(a, b string) int {
	if a == b {
		return 0
	}
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		for i < len(a) && !isAlnum(a[i]) && a[i] != '~' && a[i] != '^' {
			i++
		}
		for j < len(b) && !isAlnum(b[j]) && b[j] != '~' && b[j] != '^' {
			j++
		}
		if byteAt(a, i) == '~' || byteAt(b, j) == '~' {
			if byteAt(a, i) != '~' {
				return 1
			}
			if byteAt(b, j) != '~' {
				return -1
			}
			i++
			j++
			continue
		}
		if byteAt(a, i) == '^' || byteAt(b, j) == '^' {
			if i >= len(a) {
				return -1
			}
			if j >= len(b) {
				return 1
			}
			if a[i] != '^' {
				return 1
			}
			if b[j] != '^' {
				return -1
			}
			i++
			j++
			continue
		}
		if i >= len(a) || j >= len(b) {
			break
		}
		si, sj := i, j
		isnum := isDigit(a[i])
		if isnum {
			for i < len(a) && isDigit(a[i]) {
				i++
			}
			for j < len(b) && isDigit(b[j]) {
				j++
			}
		} else {
			for i < len(a) && isAlpha(a[i]) {
				i++
			}
			for j < len(b) && isAlpha(b[j]) {
				j++
			}
		}
		if sj == j {
			if isnum {
				return 1
			}
			return -1
		}
		if isnum {
			if c := cmpNumStr(a[si:i], b[sj:j]); c != 0 {
				return c
			}
		} else if c := strings.Compare(a[si:i], b[sj:j]); c != 0 {
			return c
		}
	}
	if i >= len(a) && j >= len(b) {
		return 0
	}
	if i < len(a) {
		return 1
	}
	return -1
}

// ---------------------------------------------------------------- alpm (pacman)

// Alpm implements pacman's vercmp.
type Alpm struct{}

func (Alpm) Name() string { return "alpm" }

func (Alpm) Compare(a, b string) int {
	if a == b {
		return 0
	}
	ea, va, ra := splitEVR(a)
	eb, vb, rb := splitEVR(b)
	if c := cmpNumStr(ea, eb); c != 0 {
		return c
	}
	if c := alpmvercmp(va, vb); c != 0 {
		return c
	}
	if ra != "" && rb != "" {
		return alpmvercmp(ra, rb)
	}
	return 0
}

func alpmvercmp(a, b string) int {
	if a == b {
		return 0
	}
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		p1, p2 := i, j
		for i < len(a) && !isAlnum(a[i]) {
			i++
		}
		for j < len(b) && !isAlnum(b[j]) {
			j++
		}
		if i >= len(a) || j >= len(b) {
			break
		}
		if i-p1 != j-p2 {
			return cmpInt(i-p1, j-p2)
		}
		si, sj := i, j
		isnum := isDigit(a[i])
		if isnum {
			for i < len(a) && isDigit(a[i]) {
				i++
			}
			for j < len(b) && isDigit(b[j]) {
				j++
			}
		} else {
			for i < len(a) && isAlpha(a[i]) {
				i++
			}
			for j < len(b) && isAlpha(b[j]) {
				j++
			}
		}
		if sj == j {
			if isnum {
				return 1
			}
			return -1
		}
		if isnum {
			if c := cmpNumStr(a[si:i], b[sj:j]); c != 0 {
				return c
			}
		} else if c := strings.Compare(a[si:i], b[sj:j]); c != 0 {
			return cmpInt(c, 0)
		}
	}
	if i >= len(a) && j >= len(b) {
		return 0
	}
	if (i >= len(a) && !isAlpha(byteAt(b, j))) || isAlpha(byteAt(a, i)) {
		return -1
	}
	return 1
}

// ---------------------------------------------------------------- apk

// APK implements Alpine's apk-tools version ordering.
type APK struct{}

func (APK) Name() string { return "apk" }

var apkSuffixRank = map[string]int{
	"alpha": -4, "beta": -3, "pre": -2, "rc": -1,
	"": 0, "cvs": 1, "svn": 2, "git": 3, "hg": 4, "p": 5,
}

type apkVer struct {
	nums   []string
	letter byte
	sufs   [][2]int
	rev    int
}

func parseAPK(v string) apkVer {
	var r apkVer
	if i := strings.LastIndex(v, "-r"); i >= 0 {
		r.rev = atoi(v[i+2:])
		v = v[:i]
	}
	if i := strings.IndexByte(v, '~'); i >= 0 { // commit hash: ignored
		v = v[:i]
	}
	main, sufs, _ := strings.Cut(v, "_")
	parts := strings.Split(main, ".")
	for k, p := range parts {
		if k == len(parts)-1 && len(p) > 0 && isAlpha(p[len(p)-1]) {
			r.letter = p[len(p)-1]
			p = p[:len(p)-1]
		}
		r.nums = append(r.nums, p)
	}
	if sufs != "" {
		for _, s := range strings.Split(sufs, "_") {
			k := 0
			for k < len(s) && isAlpha(s[k]) {
				k++
			}
			rank, ok := apkSuffixRank[s[:k]]
			if !ok {
				rank = 0
			}
			r.sufs = append(r.sufs, [2]int{rank, atoi(s[k:])})
		}
	}
	return r
}

func (APK) Compare(a, b string) int {
	va, vb := parseAPK(a), parseAPK(b)
	n := len(va.nums)
	if len(vb.nums) < n {
		n = len(vb.nums)
	}
	for k := 0; k < n; k++ {
		x, y := va.nums[k], vb.nums[k]
		var c int
		if k > 0 && ((len(x) > 1 && x[0] == '0') || (len(y) > 1 && y[0] == '0')) {
			c = strings.Compare(x, y) // apk compares leading-zero parts lexically
		} else {
			c = cmpNumStr(x, y)
		}
		if c != 0 {
			return c
		}
	}
	if len(va.nums) != len(vb.nums) {
		return cmpInt(len(va.nums), len(vb.nums))
	}
	if va.letter != vb.letter {
		return cmpInt(int(va.letter), int(vb.letter))
	}
	for k := 0; k < len(va.sufs) || k < len(vb.sufs); k++ {
		var x, y [2]int
		if k < len(va.sufs) {
			x = va.sufs[k]
		}
		if k < len(vb.sufs) {
			y = vb.sufs[k]
		}
		if x[0] != y[0] {
			return cmpInt(x[0], y[0])
		}
		if x[1] != y[1] {
			return cmpInt(x[1], y[1])
		}
	}
	return cmpInt(va.rev, vb.rev)
}

// ---------------------------------------------------------------- xbps

// XBPS implements Void's dewey-style comparison of "version_revision".
type XBPS struct{}

func (XBPS) Name() string { return "xbps" }

func deweyTokens(v string) []int {
	var out []int
	for i := 0; i < len(v); {
		c := v[i]
		switch {
		case isDigit(c):
			j := i
			for j < len(v) && isDigit(v[j]) {
				j++
			}
			out = append(out, atoi(v[i:j]))
			i = j
		case isAlpha(c):
			j := i
			for j < len(v) && isAlpha(v[j]) {
				j++
			}
			w := strings.ToLower(v[i:j])
			switch w {
			case "alpha":
				out = append(out, -3)
			case "beta":
				out = append(out, -2)
			case "pre", "rc":
				out = append(out, -1)
			case "pl":
				out = append(out, 0)
			default:
				for k := 0; k < len(w); k++ {
					out = append(out, 0, int(w[k]-'a'+1))
				}
			}
			i = j
		default:
			i++
		}
	}
	return out
}

func (XBPS) Compare(a, b string) int {
	va, ra := splitXbps(a)
	vb, rb := splitXbps(b)
	ta, tb := deweyTokens(va), deweyTokens(vb)
	for k := 0; k < len(ta) || k < len(tb); k++ {
		var x, y int
		if k < len(ta) {
			x = ta[k]
		}
		if k < len(tb) {
			y = tb[k]
		}
		if x != y {
			return cmpInt(x, y)
		}
	}
	return cmpInt(ra, rb)
}

func splitXbps(v string) (string, int) {
	if i := strings.LastIndexByte(v, '_'); i >= 0 {
		return v[:i], atoi(v[i+1:])
	}
	return v, 0
}
