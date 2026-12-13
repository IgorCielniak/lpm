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

const lfsPage = `<html><p>Version 13.1-systemd</p><body>
<h1 class="title"><a id="chapter-materials" name="x"></a>Chapter 3. Packages and Patches</h1>
<h2 class="title"><a id="ch-materials-packages" name="x"></a>3.2. All Packages</h2>
<dl><dt>Gzip (1.14)</dt><dd><p>Download: <a class="ulink" href=
"https://ftp.gnu.org/gnu/gzip/gzip-1.14.tar.xz">x</a></p><p>MD5 sum: <code class=
"literal">0123456789abcdef0123456789abcdef</code></p></dd>
<dt>Tcl (8.6.16)</dt><dd><p>Download: <a class="ulink" href="https://x/tcl8.6.16-src.tar.gz">x</a></p>
<p>MD5 sum: <code class="literal">fedcba9876543210fedcba9876543210</code></p></dd></dl>
<h2 class="title"><a id="ch-materials-patches" name="x"></a>3.3. Needed Patches</h2>
<dl><dt>Gzip Fix</dt><dd><p>Download: <a class="ulink" href="https://x/patches/gzip-1.14-fix-1.patch">x</a></p>
<p>MD5 sum: <code class="literal">00000000000000000000000000000000</code></p></dd></dl>
<h1 class="title"><a id="chapter-building-system" name="x"></a>Chapter 8. Installing Basic System Software</h1>
<h2 class="title"><a id="ch-system-gzip" name="x"></a>8.30.&#160;Gzip-1.14</h2>
<div class="package"><p>The Gzip package contains programs for compressing files.</p></div>
<div class="installation">
<pre class="userinput"><kbd class="command">patch -Np1 -i ../gzip-1.14-fix-1.patch</kbd></pre>
<pre class="userinput"><kbd class="command">./configure --prefix=/usr</kbd></pre>
<pre class="userinput"><kbd class="command">make</kbd></pre>
<p>To test the results, issue:</p>
<pre class="userinput"><kbd class="command">make check</kbd></pre>
<p>The test suite is known to fail on some tests.</p>
<p>Install the package:</p>
<pre class="userinput"><kbd class="command">make install</kbd></pre>
<pre class="userinput"><kbd class="command">mv -v /usr/bin/gzip /bin</kbd></pre>
</div>
<div class="content"><strong class="segtitle">Installed programs:</strong> <span class="segbody">gunzip, gzip, and zcat</span>
<strong class="segtitle">Installed libraries:</strong> <span class="segbody">ld-linux-x86-64.so.2, libc.{a,so}, libdl.{a,so.2},
libgz.so, libz_nonshared.a, /usr/lib/gz/plugin.so, and libfoo.so (symlink to libbar.so)</span>
<strong class="segtitle">Installed directories:</strong> <span class="segbody">/usr/{include,share}/gz, /usr/share/doc/gzip-1.14, and None</span></div>
<h2 class="title"><a id="ch-tools-gzip" name="x"></a>6.8. Gzip-1.14</h2>
<pre class="userinput"><kbd class="command">./configure --prefix=/usr --host=$LFS_TGT</kbd></pre>
</body></html>`

func TestParseLFS(t *testing.T) {
	b, err := ParseLFS(lfsPage)
	if err != nil {
		t.Fatal(err)
	}
	if b.Kind != "lfs" || len(b.Pkgs) != 1 {
		t.Fatalf("kind %q, %d packages (only chapter 8's): %v", b.Kind, len(b.Pkgs), b.Pkgs)
	}
	p := b.Pkgs["gzip"]
	if p == nil || p.Version != "1.14" || p.URL != "https://ftp.gnu.org/gnu/gzip/gzip-1.14.tar.xz" || p.MD5 != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("gzip: %+v", p)
	}
	if p.Name != "Gzip" {
		t.Errorf("name %q (without the section number)", p.Name)
	}
	if f, err := b.Find("gzip"); err != nil || f != p {
		t.Errorf("Find by name: %v", err)
	}
	if len(p.Extra) != 1 || !strings.HasSuffix(p.Extra[0], "gzip-1.14-fix-1.patch") {
		t.Errorf("patches %v", p.Extra)
	}
	if strings.Join(p.Programs, " ") != "gunzip gzip zcat" {
		t.Errorf("lower-case lists: programs %v", p.Programs)
	}
	if got := strings.Join(p.Libraries, " "); got != "ld-linux-x86-64.so.2 libc.a libc.so libdl.a libdl.so.2 libgz.so libz_nonshared.a libfoo.so" {
		t.Errorf("libraries (brace forms, static, versioned, notes): %q", got)
	}
	if got := strings.Join(p.Directories, " "); got != "/usr/include/gz /usr/share/gz /usr/share/doc/gzip-1.14" {
		t.Errorf("directories: %q", got)
	}
	if got := strings.Join(p.Paths, " "); got != "/usr/lib/gz/plugin.so" {
		t.Errorf("paths: %q", got)
	}
	build, install := p.SplitInstall(true)
	if strings.Join(build, "|") != "patch -Np1 -i ../gzip-1.14-fix-1.patch|./configure --prefix=/usr|make" ||
		strings.Join(install, "|") != "make install|mv -v /usr/bin/gzip /bin" {
		t.Errorf("split: build %q install %q", build, install)
	}
	copyOnly := &Package{Steps: []Step{{Cmd: "cp -v services protocols /etc"}, {Cmd: "make check", Test: true}}}
	// a step with text to fill in stays (groff's configure: the recipe must not lack it)
	groff := &Package{Steps: []Step{{Cmd: "PAGE=<paper_size> ./configure --prefix=/usr", Placeholder: true}, {Cmd: "make -j1"}, {Cmd: "make install"}}}
	if build, _ := groff.SplitInstall(true); strings.Join(build, "|") != "PAGE=<paper_size> ./configure --prefix=/usr|make -j1" {
		t.Errorf("a step with text to fill in: %q", build)
	}
	if build, install := copyOnly.SplitInstall(true); len(build) != 0 || strings.Join(install, "|") != "cp -v services protocols /etc" {
		t.Errorf("an LFS page with no install step (Iana-Etc): build %q install %q", build, install)
	}
	if build, install := copyOnly.SplitInstall(false); len(install) != 0 || len(build) != 1 {
		t.Errorf("a BLFS page without root steps installs nothing: build %q install %q", build, install)
	}
	if _, err := ParseLFS(page); err == nil { // the BLFS test page has no chapter 3
		t.Error("parsed a BLFS page as LFS")
	}
}

func TestRealLFSBook(t *testing.T) {
	f := os.Getenv("LPM_LFS_BOOK")
	if f == "" {
		t.Skip("LPM_LFS_BOOK not set")
	}
	data, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseLFS(string(data))
	if err != nil {
		t.Fatal(err)
	}
	noURL := 0
	for id, p := range b.Pkgs {
		if p.URL == "" {
			noURL++
			t.Logf("no download: %s %s", id, p.Version)
		}
	}
	t.Logf("%s: %d packages, %d without a download", b.Release, len(b.Pkgs), noURL)
	for _, id := range []string{"gzip", "coreutils", "glibc", "python", "bash", "tcl"} {
		if p := b.Pkgs[id]; p != nil {
			bu, in := p.SplitInstall(true)
			t.Logf("%s %s %s extra=%v build=%d install=%d", id, p.Version, p.URL, p.Extra, len(bu), len(in))
		} else {
			t.Errorf("no %s", id)
		}
	}
}

// TestTestSteps: a block is a test by the paragraph right before it (notes
// left out) or by its command; a build fix that only mentions tests stays.
func TestTestSteps(t *testing.T) {
	pg := `<html><p>Version 13.1</p><body>
<h1 class="title"><a id="x" name="x"></a>Chapter 9. General Libraries</h1>
<h2 class="title"><a id="pkg" name="pkg"></a>pkg-1.0</h2>
<div class="package"><p>Download MD5 sum: 0123456789abcdef0123456789abcdef</p></div>
<div class="installation">
<p>First, remove a hard dependency on Catch2, which is only used if you are running the unit tests:</p>
<pre class="userinput"><kbd class="command">sed -i '/catch2/d' meson.build</kbd></pre>
<p>Install pkg by running the following commands:</p>
<div class="admon note"><h3>Note</h3><p>If you intend to run the tests, append LDFLAGS.</p></div>
<pre class="userinput"><kbd class="command">./configure --prefix=/usr</kbd></pre>
<p>Skip down to install if not running the test suite. To prepare the tests, let tester write:</p>
<pre class="userinput"><kbd class="command">chown -R tester .</kbd></pre>
<p>To test the results, issue:</p>
<pre class="userinput"><kbd class="command">make check</kbd></pre>
<p>It is recommended to shut down the server during the tests:</p>
<pre class="userinput"><kbd class="command">killall httpd</kbd></pre>
<p>The test suite uses diff. Some tests are known to fail.</p>
<p>Before running tests, build a support program:</p>
<pre class="userinput"><kbd class="command">make fssum</kbd></pre>
<p>Now, remove tests that are known to fail. As root:</p>
<pre class="userinput"><kbd class="command">rm -rf tests/x</kbd></pre>
<p>To test the results, issue (as the root user):</p>
<pre class="root"><kbd class="command">pushd tests; ./cli-tests.sh; popd</kbd></pre>
<div class="admon note"><h3>Note</h3><p>On 32-bit x86, configure with:</p>
<pre class="userinput"><kbd class="command">ABI=32 ./configure ...</kbd></pre></div>
<p>Now run the suite:</p>
<pre class="userinput"><kbd class="command">touch /etc/fstab
chown -R tester .
su tester -c "make -k check"</kbd></pre>
<p>Check the results:</p>
<pre class="userinput"><kbd class="command">grep '^FAIL:' $(find -name '*.log')</kbd></pre>
<p>Remove the temporary group:</p>
<pre class="root"><kbd class="command">groupdel dummy</kbd></pre>
<p>Install the package as the root user:</p>
<pre class="root"><kbd class="command">make install</kbd></pre>
<p>If the tests of the server are wanted, install as the root user:</p>
<pre class="root"><kbd class="command">make install-tests</kbd></pre>
</div></body></html>`
	b, err := Parse(pg)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"sed -i '/catch2/d' meson.build": false, "./configure --prefix=/usr": false, "chown -R tester .": true,
		"make check": true, "killall httpd": true, "make install": false,
		// btrfs-progs: the root block "To test the results" is a test (it makes loop devices);
		// a root block after a looser mention of tests is not
		"make fssum": true, "rm -rf tests/x": true, "pushd tests; ./cli-tests.sh; popd": true, "make install-tests": false,
		// a test command on any line of a block; a test suite's cleanup
		"touch /etc/fstab\nchown -R tester .\nsu tester -c \"make -k check\"": true, "groupdel dummy": true,
		"grep '^FAIL:' $(find -name '*.log')": true}
	notWanted := "ABI=32 ./configure ..." // a command in a note box: an alternative, not a step
	for _, s := range b.Pkgs["pkg"].Steps {
		if s.Cmd == notWanted {
			t.Errorf("a command from a note box is a step: %q", s.Cmd)
			continue
		}
		if w, ok := want[s.Cmd]; !ok || w != s.Test {
			t.Errorf("%q: test %v, want %v", s.Cmd, s.Test, w)
		}
		delete(want, s.Cmd)
	}
	if len(want) > 0 {
		t.Errorf("steps not found: %v", want)
	}
}

func TestExpandBraces(t *testing.T) {
	for in, want := range map[string]string{
		"libc.{a,so}":          "libc.a libc.so",
		"/usr/{include,lib}/x": "/usr/include/x /usr/lib/x",
		"a{b,c}d{e,f}":         "abde abdf acde acdf",
		"x{a,{b,c}}":           "xa xb xc",
		"plain":                "plain",
		"broken{a,b":           "broken{a,b",
	} {
		if got := strings.Join(ExpandBraces(in), " "); got != want {
			t.Errorf("ExpandBraces(%q) = %q, want %q", in, got, want)
		}
	}
}
