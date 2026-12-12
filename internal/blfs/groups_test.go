package blfs

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const groupPage = `<html><p>Version 13.1-systemd</p><body>
<h1 class="title"><a id="x" name="x"></a>Chapter 24. X Window System Environment</h1>
<div class="titlepage"><div><div><h2 class="title">
  <a id="xorg7-lib" name="xorg7-lib"></a>Xorg Libraries
</h2></div></div></div>
<div class="sect1"><div class="package">
<p>Download (HTTP): <a class="ulink" href="https://www.x.org/pub/individual/lib/">x</a></p>
<p class="required"><a class="xref" href="#fontconfig">Fontconfig</a></p>
<pre class="userinput"><kbd class="command">cat &gt; lib-7.md5 &lt;&lt; "EOF"
6ad67d4858814ac24e618b8072900664  xtrans-1.6.0.tar.xz
b617a053d2003cc81309f4e13d01379c  libXt-1.3.1.tar.xz
ea8149187a26e9df6dbd94a60b3d8da0  libXtst-1.2.5.tar.xz
11111111111111111111111111111111  libXmu-1.3.1.tar.xz
22222222222222222222222222222222  libpciaccess-0.19.tar.xz
#33333333333333333333333333333333  libXcommented-1.0.tar.xz
EOF</kbd></pre>
</div>
<div class="installation">
<pre class="userinput"><kbd class="command">bash -e</kbd></pre>
<pre class="userinput"><kbd class="command">for package in $(grep -v '^#' ../lib-7.md5 | awk '{print $2}')
do
  packagedir=${package%.tar.?z*}
  tar -xf $package
  pushd $packagedir
  docdir="--docdir=$XORG_PREFIX/share/doc/$packagedir"
  case $packagedir in
    libXt-[0-9]* )
      ./configure $XORG_CONFIG $docdir --with-appdefaultdir=/etc/X11/app-defaults
    ;;

    libpciaccess* | libxkbfile* )
      meson setup --prefix=$XORG_PREFIX --buildtype=release build
    ;;

    * )
      ./configure $XORG_CONFIG $docdir
    ;;
  esac
  make
  as_root make install
  popd
  rm -rf $packagedir
  as_root /sbin/ldconfig
done</kbd></pre>
<pre class="userinput"><kbd class="command">exit</kbd></pre>
<pre class="root"><kbd class="command">rm -f $XORG_PREFIX/bin/xkeystone</kbd></pre>
</div>
<div class="content">
<strong>Installed Programs:</strong> <span class="segbody">cxpm and sxpm</span>
<strong>Installed Libraries:</strong> <span class="segbody">libXt.so, libXtst.so, libXmu.so, libXmuu.so, libpciaccess.so and libXss.so</span>
</div></div>
<div class="titlepage"><div><div><h2 class="title">
  <a id="xorg7-input-driver" name="xorg7-input-driver"></a>Xorg Input Drivers
</h2></div></div></div>
<div class="sect1"><div class="package"><h3 class="sect2">Introduction to Xorg Input Drivers</h3><p>Intro.</p></div>
<div class="sect2"><h3 class="sect2">
  <a id="libevdev" name="libevdev"></a>libevdev 1.13.6
</h3>
<div class="package"><p>Download (HTTP): <a class="ulink" href="https://www.freedesktop.org/software/libevdev/libevdev-1.13.6.tar.xz">x</a></p>
<p>Download MD5 sum: 4202ff132e3efe95fe9ca2c4f8f119f7</p></div>
<div class="installation"><pre class="userinput"><kbd class="command">./configure $XORG_CONFIG &amp;&amp; make</kbd></pre>
<pre class="root"><kbd class="command">make install</kbd></pre></div>
<div class="content"><strong>Installed Libraries:</strong> <span class="segbody">libevdev.so</span></div>
</div>
<div class="sect2"><h3 class="sect2">
  <a id="xorg-evdev-driver" name="xorg-evdev-driver"></a>Xorg Evdev Driver-2.11.0
</h3>
<div class="package"><p>Download (HTTP): <a class="ulink" href="https://www.x.org/pub/individual/driver/xf86-input-evdev-2.11.0.tar.xz">x</a></p>
<p>Download MD5 sum: faa89be0ef86aebd6fd0a03eed23839c</p></div>
<div class="installation"><pre class="userinput"><kbd class="command">./configure $XORG_CONFIG &amp;&amp; make</kbd></pre>
<pre class="root"><kbd class="command">make install</kbd></pre></div>
</div>
</div>
</body></html>`

// TestParseGroups: pages of several packages are split into them. A list
// of downloads built in a loop: each file a package with its version,
// download and MD5, the loop's body for it (its case branch only; lpm's own
// unpacking and ldconfig left out), the page's programs and libraries by
// name, the rest kept by the page. Sections with their own download: each
// a package ("libevdev 1.13.6" too).
func TestParseGroups(t *testing.T) {
	b, err := Parse(groupPage)
	if err != nil {
		t.Fatal(err)
	}
	g := b.Pkgs["xorg7-lib"]
	if g == nil || strings.Join(g.Parts, " ") != "xtrans libxt libxtst libxmu libpciaccess" {
		t.Fatalf("parts: %+v", g)
	}
	xt := b.Pkgs["libxt"]
	if xt.Name != "libXt" || xt.Version != "1.3.1" || xt.URL != "https://www.x.org/pub/individual/lib/libXt-1.3.1.tar.xz" ||
		xt.MD5 != "b617a053d2003cc81309f4e13d01379c" || xt.Group != "xorg7-lib" || strings.Join(xt.Required, " ") != "fontconfig" {
		t.Errorf("libxt: %+v", xt)
	}
	if strings.Join(xt.Libraries, " ") != "libXt.so" || strings.Join(b.Pkgs["libxtst"].Libraries, " ") != "libXtst.so" ||
		strings.Join(b.Pkgs["libxmu"].Libraries, " ") != "libXmu.so libXmuu.so" {
		t.Errorf("libraries: libXt %v, libXtst %v, libXmu %v", xt.Libraries, b.Pkgs["libxtst"].Libraries, b.Pkgs["libxmu"].Libraries)
	}
	if strings.Join(g.Libraries, " ") != "libXss.so" || strings.Join(g.Programs, " ") != "cxpm sxpm" {
		t.Errorf("the page keeps what no part is named after: %v %v", g.Libraries, g.Programs)
	}
	if len(xt.Steps) != 2 || xt.Steps[0].Root || !xt.Steps[1].Root || xt.Steps[1].Cmd != AsRootInstall {
		t.Fatalf("libxt steps: %+v", xt.Steps)
	}
	s := xt.Steps[0].Cmd
	for _, want := range []string{"package=libXt-1.3.1.tar.xz\n", "packagedir=${package%.tar.?z*}", "--with-appdefaultdir=/etc/X11/app-defaults", "as_root make install", "as_root() {"} {
		if !strings.Contains(s, want) {
			t.Errorf("libxt's steps lack %q:\n%s", want, s)
		}
	}
	for _, not := range []string{"tar -xf", "pushd", "popd", "rm -rf", "ldconfig", "case ", "esac", "meson", "./configure $XORG_CONFIG $docdir\n"} {
		if strings.Contains(s, not) {
			t.Errorf("libxt's steps have %q:\n%s", not, s)
		}
	}
	if p := b.Pkgs["libpciaccess"].Steps[0].Cmd; !strings.Contains(p, "meson setup") || strings.Contains(p, "./configure") {
		t.Errorf("libpciaccess: its own branch:\n%s", p)
	}
	if p := b.Pkgs["libxtst"].Steps[0].Cmd; !strings.Contains(p, "./configure $XORG_CONFIG $docdir") || strings.Contains(p, "appdefault") {
		t.Errorf("libxtst: the * branch:\n%s", p)
	}
	if len(xt.After) != 1 || !strings.Contains(xt.After[0].Cmd, "xkeystone") {
		t.Errorf("after: %+v", xt.After)
	}
	if b.Pkgs["libxcommented"] != nil {
		t.Error("a commented line became a package")
	}

	in := b.Pkgs["xorg7-input-driver"]
	if in == nil || strings.Join(in.Parts, " ") != "libevdev xorg-evdev-driver" || in.URL != "" {
		t.Fatalf("input drivers: %+v", in)
	}
	ev := b.Pkgs["libevdev"]
	if ev.Name != "libevdev" || ev.Version != "1.13.6" || ev.MD5 != "4202ff132e3efe95fe9ca2c4f8f119f7" || ev.Group != "xorg7-input-driver" ||
		strings.Join(ev.Libraries, " ") != "libevdev.so" || len(ev.Steps) != 2 {
		t.Errorf("libevdev: %+v", ev)
	}
	if d := b.Pkgs["xorg-evdev-driver"]; d.Version != "2.11.0" || len(d.Libraries) != 0 {
		t.Errorf("evdev driver: %+v", d)
	}
}

func TestFileVersion(t *testing.T) {
	for in, want := range map[string]string{"font-adobe-100dpi-1.0.4": "font-adobe-100dpi 1.0.4", "libXt-1.3.1": "libXt 1.3.1",
		"xcb-util-renderutil-0.3.10": "xcb-util-renderutil 0.3.10", "libevent-2.1.13-stable": "libevent 2.1.13-stable"} {
		m := fileVersion(in)
		if m == nil || m[1]+" "+m[2] != want {
			t.Errorf("%s: %v, want %s", in, m, want)
		}
	}
}

// TestPartSteps runs a part's steps: what the book runs as root is
// recorded with its directory by the build, and run by the install step.
func TestPartSteps(t *testing.T) {
	b, err := Parse(groupPage)
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "log")
	for name, body := range map[string]string{"make": `echo "make $* as $ROLE in $PWD" >> ` + log, "configure": `echo "configure $*" >> ` + log} {
		os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755)
	}
	os.Symlink(filepath.Join(bin, "configure"), filepath.Join(src, "configure"))
	run := func(cmd, role string) {
		c := exec.Command("bash", "-ec", cmd)
		c.Dir = src
		c.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "ROLE=" + role, "XORG_PREFIX=/usr", "XORG_CONFIG=--prefix=/usr"}
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	xt := b.Pkgs["libxt"]
	run(xt.Steps[0].Cmd, "user")
	run(xt.Steps[1].Cmd, "root")
	got, _ := os.ReadFile(log)
	want := "configure --prefix=/usr --docdir=/usr/share/doc/libXt-1.3.1 --with-appdefaultdir=/etc/X11/app-defaults\n" +
		"make  as user in " + src + "\n" +
		"make install as root in " + src + "\n"
	if string(got) != want {
		t.Errorf("ran:\n%s\nwant:\n%s", got, want)
	}
}
