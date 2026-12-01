package version

import "testing"

type tc struct {
	a, b string
	want int
}

func run(t *testing.T, s Scheme, cases []tc) {
	t.Helper()
	for _, c := range cases {
		if got := s.Compare(c.a, c.b); got != c.want {
			t.Errorf("%s: cmp(%q,%q)=%d want %d", s.Name(), c.a, c.b, got, c.want)
		}
		if got := s.Compare(c.b, c.a); got != -c.want {
			t.Errorf("%s: cmp(%q,%q)=%d want %d (reverse)", s.Name(), c.b, c.a, got, -c.want)
		}
	}
}

func TestDpkg(t *testing.T) {
	run(t, Dpkg{}, []tc{
		{"1.0", "1.0", 0}, {"1.0", "1.1", -1}, {"1.0-1", "1.0-2", -1},
		{"1:0.9", "2.0", 1}, {"1.0~rc1", "1.0", -1}, {"1.0~~", "1.0~", -1},
		{"1.0a", "1.0", 1}, {"1.0+b1", "1.0", 1}, {"2.30-1", "2.4-1", 1},
		{"0:1.0", "1.0", 0}, {"1.0-1ubuntu1", "1.0-1", 1}, {"1.002", "1.2", 0},
		{"7.6p2-4", "7.6-0", 1}, {"1.18.36:5.4", "1.18.36:5.5", -1},
	})
}

func TestRPM(t *testing.T) {
	run(t, RPM{}, []tc{
		{"1.0", "1.0", 0}, {"1.0", "2.0", -1}, {"2.0.1", "2.0", 1}, {"2.0.1a", "2.0.1", 1},
		{"5.5p1", "5.5p2", -1}, {"5.6p1", "5.5p2", 1}, {"10xyz", "10.1xyz", -1},
		{"xyz10", "xyz10.1", -1}, {"1.0~rc1", "1.0", -1}, {"1.0~rc1", "1.0~rc2", -1},
		{"1.0^", "1.0", 1}, {"1.0^git1", "1.0.1", -1}, {"1:1.0", "2.0", 1},
		{"1.0-1.fc45", "1.0-2.fc45", -1}, {"1.0-1", "1.0", 0}, {"a", "1", -1},
		{"1.0010", "1.9", 1}, {"1.05", "1.5", 0}, {"2_0", "2.0", 0},
	})
}

func TestAlpm(t *testing.T) {
	run(t, Alpm{}, []tc{
		{"1.5.0", "1.5.0", 0}, {"1.5.1", "1.5.0", 1}, {"1.5.0-1", "1.5.0-2", -1},
		{"1.5.0-1", "1.5.0", 0}, {"1:1.0", "2.0", 1}, {"1.5a", "1.5", -1},
		{"1.5", "1.5.b", -1}, {"1.0", "1.0.1", -1}, {"1.0rc1", "1.0", -1},
		{"1.0a", "1.0alpha", -1}, {"1.1", "1.1.0", -1}, {"1.5b-1", "1.5-1", -1},
	})
}

func TestAPK(t *testing.T) {
	run(t, APK{}, []tc{
		{"1.0", "1.0", 0}, {"1.0-r1", "1.0-r0", 1}, {"1.0_rc1", "1.0", -1},
		{"1.0_alpha1", "1.0_beta1", -1}, {"1.0_p1", "1.0", 1}, {"1.0a", "1.0", 1},
		{"1.0", "1.0.1", -1}, {"1.10", "1.9", 1}, {"2.0_git20200101", "2.0", 1},
		{"1.2_rc1", "1.2.1", -1}, {"3.4.0-r10", "3.4.0-r9", 1},
	})
}

func TestXBPS(t *testing.T) {
	run(t, XBPS{}, []tc{
		{"1.0_1", "1.0_1", 0}, {"1.0_2", "1.0_1", 1}, {"1.1_1", "1.0_9", 1},
		{"1.0rc1_1", "1.0_1", -1}, {"1.0a_1", "1.0_1", 1}, {"2.10_1", "2.9_1", 1},
	})
}

func TestSatisfied(t *testing.T) {
	cases := []struct {
		s        Scheme
		have, op string
		want     string
		ok       bool
	}{
		{Dpkg{}, "2.36-9", ">=", "2.34", true},
		{Dpkg{}, "2.36-9", "<<", "2.36", false},
		{RPM{}, "1.2-3.fc45", "=", "1.2", true},
		{RPM{}, "1.2-3.fc45", "=", "1.2-4", false},
		{Alpm{}, "3.2.1-1", ">=", "3.2", true},
		{APK{}, "1.2.3-r1", "=", "1.2.3", true},
		{APK{}, "1.2.3-r1", "~", "1.2", true},
		{APK{}, "1.20.0-r0", "~", "1.2", false},
		{APK{}, "1.2-r4", "~", "1.2", true},
	}
	for _, c := range cases {
		if got := Satisfied(c.s, c.have, NormalizeOp(c.op), c.want); got != c.ok {
			t.Errorf("%s %s %s %s = %v", c.s.Name(), c.have, c.op, c.want, got)
		}
	}
}

func TestParseAtom(t *testing.T) {
	cases := map[string]Constraint{
		"libc6 (>= 2.34)":   {Name: "libc6", Op: GE, Version: "2.34"},
		"python3:any":       {Name: "python3", Arch: "any"},
		"glibc>=2.38":       {Name: "glibc", Op: GE, Version: "2.38"},
		"so:libc.musl.so.1": {Name: "so:libc.musl.so.1"},
		"foo = 1.0-2":       {Name: "foo", Op: EQ, Version: "1.0-2"},
		"perl(Foo::Bar)":    {Name: "perl(Foo::Bar)"},
		"zlib>=1.2.13_1":    {Name: "zlib", Op: GE, Version: "1.2.13_1"},
		"libfoo (<< 3:1.0)": {Name: "libfoo", Op: LT, Version: "3:1.0"},
	}
	for in, want := range cases {
		if got := ParseAtom(in); got != want {
			t.Errorf("ParseAtom(%q)=%+v want %+v", in, got, want)
		}
	}
}
