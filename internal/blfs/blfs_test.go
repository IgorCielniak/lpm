package blfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const page = `<html><head><title>Beyond Linux® From Scratch (systemd Edition)</title><p>Version 13.1-systemd</p></head><body>
<h1 class="title"><a id="general" name="general"></a>Chapter 9. General Libraries</h1>
<div class="titlepage"><div><div><h2 class="title">
                  <a id="libarchive" name="libarchive"></a>libarchive-3.8.9
                </h2></div></div></div>
<div class="sect1" lang="en"><div class="package" lang="en">
<p>Download (HTTP): <a class="ulink" href=
  "https://github.com/libarchive/libarchive/releases/download/v3.8.9/libarchive-3.8.9.tar.xz">x</a></p>
<p>Download MD5 sum: 535e3afec5f61d493f0b1b9e8bcf7539</p>
<h4><a id="i1" name="i1"></a>Additional Downloads</h4>
<ul><li class="listitem"><p>Required patch: <a class="ulink" href="https://www.linuxfromscratch.org/patches/blfs/13.1/libarchive-fix-1.patch">p</a></p></li>
<li class="listitem"><p>Optional documentation: <a class="ulink" href="https://example.org/doc.tar.gz">d</a></p></li></ul>
<h4>libarchive Dependencies</h4>
<p class="required"><a class="xref" href="#libxml2" title="x">libxml2</a> and <a class="ulink" href="https://x.org/">Foo-1.0</a></p>
<p class="optional"><a class="xref" href=
"#lzo" title="LZO-2.10">LZO-2.10</a>, and <a class="xref" href="#nettle">Nettle</a></p>
</div>
<div class="kernel" lang="en"><pre class="screen">File systems ---&gt;
  &lt;*/M&gt; <span class="blue">F</span>USE support                     [FUSE_FS]
  [*]     Something always built in               [SOME_BOOL]
  [ ]     Do not set this                         [DEBUG_THING]</pre>
<pre class="screen">  &lt;*&gt; Only for tests  [TEST_ONLY]</pre></div>
<div class="installation" lang="en">
<pre class="userinput"><kbd class=
              "command">./configure --prefix=/usr --docdir=/usr/share/doc/libarchive-3.8.9 --with-xml2=/usr/lib --disable-static &amp;&amp;
make</kbd></pre>
<p>To test the results, issue:</p>
<pre class="userinput"><kbd class="command">make check</kbd></pre>
<p>Now, as the root user:</p>
<pre class="root"><kbd class="command">make install &amp;&amp;
ln -sfv bsdunzip /usr/bin/unzip</kbd></pre>
<pre class="root"><kbd class="command">usermod -a -G fuse <em class="replaceable"><code>&lt;username&gt;</code></em></kbd></pre>
</div>
<div class="configuration"><pre class="root"><kbd class="command">echo config &gt; /etc/x</kbd></pre></div>
<div class="content"><strong class="segtitle">Installed Programs:</strong>
 <span class="segbody">bsdcat, bsdcpio, and unzip (symlink to bsdunzip)</span></div>
</div>
<div class="titlepage"><h2 class="title"><a id="intro" name="intro"></a>Notes on building</h2></div>
<div class="sect1"><p>no package</p></div>
</body></html>`

func TestParse(t *testing.T) {
	b, err := Parse(page)
	if err != nil {
		t.Fatal(err)
	}
	if b.Release != "13.1-systemd" || len(b.Pkgs) != 1 {
		t.Fatalf("release %q, %d packages", b.Release, len(b.Pkgs))
	}
	p, err := b.Find("libarchive")
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "libarchive" || p.Version != "3.8.9" || p.Chapter != "Chapter 9. General Libraries" ||
		!strings.HasSuffix(p.URL, "/libarchive-3.8.9.tar.xz") || p.MD5 != "535e3afec5f61d493f0b1b9e8bcf7539" {
		t.Errorf("%+v", p)
	}
	if len(p.Extra) != 1 || !strings.HasSuffix(p.Extra[0], "libarchive-fix-1.patch") {
		t.Errorf("extra %v", p.Extra)
	}
	if strings.Join(p.Required, " ") != "libxml2" || strings.Join(p.External, " ") != "Foo-1.0" || strings.Join(p.Optional, " ") != "lzo nettle" {
		t.Errorf("deps %v %v %v", p.Required, p.External, p.Optional)
	}
	if len(p.Kernel) != 2 || p.Kernel[0] != (KernelOpt{"FUSE_FS", true}) || p.Kernel[1] != (KernelOpt{"SOME_BOOL", false}) {
		t.Errorf("kernel %v", p.Kernel)
	}
	if len(p.Steps) != 4 {
		t.Fatalf("steps %+v", p.Steps)
	}
	if s := p.Steps[0]; s.Root || s.Test || !strings.HasPrefix(s.Cmd, "./configure") || !strings.Contains(s.Cmd, "&&\nmake") {
		t.Errorf("step 0 %+v", s)
	}
	if !p.Steps[1].Test || !p.Steps[2].Root || p.Steps[2].Placeholder || !p.Steps[3].Placeholder || p.Steps[3].Cmd != "usermod -a -G fuse <username>" {
		t.Errorf("steps %+v", p.Steps)
	}
	if strings.Join(p.Programs, " ") != "bsdcat bsdcpio unzip" {
		t.Errorf("programs %v", p.Programs)
	}
	if r := b.Search([]string{"general", "ARCHIVE"}); len(r) != 1 {
		t.Errorf("search %v", r)
	}
	f := filepath.Join(t.TempDir(), "ix")
	if err := b.Save(f); err != nil {
		t.Fatal(err)
	}
	if b2, err := Load(f); err != nil || b2.Pkgs["libarchive"].MD5 != p.MD5 {
		t.Errorf("load %v", err)
	}
}

func TestRelocate(t *testing.T) {
	P := "/opt/x/1"
	for in, want := range map[string]string{
		"./configure --prefix=/usr --docdir=/usr/share/doc/x-1 --with-xml2=/usr/lib &&":        "./configure --prefix=/opt/x/1 --docdir=/opt/x/1/share/doc/x-1 --with-xml2=/usr/lib &&",
		"meson setup --prefix=/usr --buildtype=release ..":                                     "meson setup --prefix=/opt/x/1 --buildtype=release ..",
		"cmake -D CMAKE_INSTALL_PREFIX=/usr -D PYTHON_EXECUTABLE=/usr/bin/python3 -G Ninja ..": "cmake -D CMAKE_INSTALL_PREFIX=/opt/x/1 -D PYTHON_EXECUTABLE=/usr/bin/python3 -G Ninja ..",
		"make PREFIX=/usr LIBDIR=/usr/lib install":                                             "make PREFIX=/opt/x/1 LIBDIR=/opt/x/1/lib install",
		"./configure --prefix /usr":                                                            "./configure --prefix /opt/x/1",
		"sed -i 's@/usr/bin/env@x@' foo && ln -sfv bsdunzip /usr/bin/unzip":                    "sed -i 's@/usr/bin/env@x@' foo && ln -sfv bsdunzip /usr/bin/unzip",
		"mv -v /usr/share/doc/x{,-1}":                                                          "mv -v /opt/x/1/share/doc/x{,-1}",
		"--sysconfdir=/etc --localstatedir=/var --libdir=/usr/lib64":                           "--sysconfdir=/etc --localstatedir=/var --libdir=/opt/x/1/lib64",
	} {
		if got := Relocate(in, P); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestRealBook(t *testing.T) {
	f := os.Getenv("LPM_BLFS_BOOK")
	if f == "" {
		t.Skip("LPM_BLFS_BOOK not set")
	}
	data, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Parse(string(data))
	if err != nil {
		t.Fatal(err)
	}
	noURL, root, ph := 0, 0, 0
	for _, p := range b.Pkgs {
		if p.URL == "" {
			noURL++
		}
		for _, s := range p.Steps {
			if s.Root {
				root++
			}
			if s.Placeholder {
				ph++
			}
		}
	}
	t.Logf("release %s: %d packages, %d without a download, %d root steps, %d with placeholders", b.Release, len(b.Pkgs), noURL, root, ph)
	for _, id := range []string{"libarchive", "btrfs-progs", "fuse3", "which", "gtk4", "pavucontrol", "sudo"} {
		p := b.Pkgs[id]
		if p == nil {
			t.Errorf("no %s", id)
			continue
		}
		t.Logf("%s %s %s md5=%s extra=%v req=%v kernel=%v steps=%d programs=%v", p.ID, p.Version, p.URL, p.MD5, p.Extra, p.Required, p.Kernel, len(p.Steps), p.Programs)
	}
}

// TestParseWrappedAnchor: the book wraps long lines, also inside a heading's
// anchor (name=\n "id"); such packages (libblockdev, libxfce4util…) were missing.
func TestParseWrappedAnchor(t *testing.T) {
	pg := `<p>Version 13.1-systemd</p>
<h1 class="title"><a id="general" name=
  "general"></a>Chapter 9. General Libraries</h1>
<div><div><h2 class="title">
                  <a id="libblockdev" name=
                  "libblockdev"></a>libblockdev-3.5.0
                </h2></div></div>
<div class="sect1"><div class="package">
<p>Download (HTTP): <a class="ulink" href=
  "https://github.com/storaged-project/libblockdev/releases/download/3.5.0-1/libblockdev-3.5.0.tar.gz">x</a></p>
<p>Download MD5 sum: 68448042ea0a2073098fc4ae37b01cbf</p></div></div>`
	b, err := Parse(pg)
	if err != nil {
		t.Fatal(err)
	}
	p, err := b.Find("libblockdev")
	if err != nil {
		t.Fatalf("libblockdev not parsed: %v (%d packages)", err, len(b.Pkgs))
	}
	if p.Version != "3.5.0" || p.MD5 != "68448042ea0a2073098fc4ae37b01cbf" || p.Chapter != "Chapter 9. General Libraries" {
		t.Fatalf("parsed %+v", p)
	}
}

// TestParseLibraries: the "Installed Libraries" list gives the lib*.so names
// (Python modules and "None" left out); a page without one has none.
func TestParseLibraries(t *testing.T) {
	pg := `<html><p>Version 13.1</p><body>
<h1 class="title"><a id="x" name="x"></a>Chapter 25. Graphical Libraries</h1>
<h2 class="title"><a id="mesa" name="mesa"></a>Mesa-26.1.7</h2>
<div class="package"><p>Download MD5 sum: 0123456789abcdef0123456789abcdef</p>
<strong class="segtitle">Installed Libraries:</strong>
                    <span class="segbody">libEGL.so, libGL.so, and
                    _mesa.so (Python module)</span></div>
<h2 class="title"><a id="tool" name="tool"></a>tool-1.0</h2>
<div class="package"><p>Download MD5 sum: 0123456789abcdef0123456789abcdee</p>
<strong class="segtitle">Installed Libraries:</strong> <span class="segbody">None</span></div>
</body></html>`
	b, err := Parse(pg)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Pkgs["mesa"].Libraries; strings.Join(got, " ") != "libEGL.so libGL.so" {
		t.Errorf("mesa libraries %v", got)
	}
	if got := b.Pkgs["tool"].Libraries; len(got) != 0 {
		t.Errorf("tool libraries %v, want none", got)
	}
	if b.Stale() {
		t.Error("a fresh parse is stale")
	}
}
