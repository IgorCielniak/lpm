// Package runtime runs programs inside a store root using bubblewrap,
// proot, or directly through the store's dynamic loader.
package runtime

import (
	"bufio"
	"debug/elf"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/IgorCielniak/lpm/internal/archive"
)

// Kind is a runtime implementation.
type Kind string

const (
	Bwrap  Kind = "bwrap"
	Proot  Kind = "proot"
	Direct Kind = "direct"
	Host   Kind = "host"
)

// Spec describes one program execution.
type Spec struct {
	Root    string   // store rootfs
	Argv    []string // program and arguments (program resolved inside root)
	Env     []string // extra environment (KEY=VAL)
	Dir     string   // working directory (default: current; for Isolate a path inside the store)
	AsRoot  bool     // fake root (uid 0) — for maintainer scripts
	Isolate bool     // do not bind $HOME etc. (maintainer scripts)
	Termux  bool     // running on Android
	Stdin   *os.File
	Stdout  *os.File
	Stderr  *os.File
	Exec    bool // replace current process (syscall.Exec) when possible
	// Emulator: how a program of another architecture runs (the source's
	// emulator =): "qemu" (qemu-user: complete, the store's own libraries),
	// "box64" (faster: the host's libraries where it can), "" or "auto" (qemu
	// when installed, else box64 / the kernel's binfmt_misc handler)
	Emulator string
	Timeout  time.Duration // kill the program after this long (0 = no limit)
}

var (
	detectOnce sync.Once
	bwrapPath  string
	bwrapOK    bool
	prootPath  string
)

// ExtraProot can point at a proot binary lpm installed itself.
var ExtraProot string

// ProbeCache is a file remembering whether bwrap works (set by the CLI);
// the probe starts a sandbox, so it runs at most once a day per bwrap binary.
var ProbeCache string

func detect() {
	detectOnce.Do(func() {
		if p, err := exec.LookPath("bwrap"); err == nil {
			bwrapPath = p
			bwrapOK = probeBwrap(p)
		}
		if p, err := exec.LookPath("proot"); err == nil {
			prootPath = p
		} else if ExtraProot != "" {
			if _, err := os.Stat(ExtraProot); err == nil {
				prootPath = ExtraProot
			}
		}
	})
}

// Available returns the usable runtimes in preference order.
func Available() []Kind {
	detect()
	var out []Kind
	if bwrapOK {
		out = append(out, Bwrap)
	}
	if prootPath != "" {
		out = append(out, Proot)
	}
	return append(out, Direct)
}

// Choose resolves "auto" (or an unavailable preference) to a runtime.
func Choose(pref string) (Kind, error) {
	detect()
	switch Kind(pref) {
	case Bwrap:
		if !bwrapOK {
			return "", errors.New("bubblewrap unavailable (not installed or user namespaces disabled)")
		}
		return Bwrap, nil
	case Proot:
		if prootPath == "" {
			return "", errors.New("proot not installed")
		}
		return Proot, nil
	case Direct, Host:
		return Kind(pref), nil
	}
	return Available()[0], nil
}

// ChooseForScripts picks a runtime able to fake root; "" if none.
func ChooseForScripts() Kind {
	detect()
	if bwrapOK {
		return Bwrap
	}
	if prootPath != "" {
		return Proot
	}
	return ""
}

// Info describes detected runtimes (for `lpm doctor`).
func Info() map[string]string {
	detect()
	m := map[string]string{}
	if bwrapPath == "" {
		m["bwrap"] = "not installed"
	} else if !bwrapOK {
		m["bwrap"] = bwrapPath + " (user namespaces unavailable)"
	} else {
		m["bwrap"] = bwrapPath + " (ok)"
	}
	if prootPath == "" {
		m["proot"] = "not installed"
	} else {
		m["proot"] = prootPath + " (ok)"
	}
	return m
}

const storePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// Command builds the exec.Cmd for spec under kind.
func Command(kind Kind, s Spec) (*exec.Cmd, error) {
	if len(s.Argv) == 0 {
		return nil, errors.New("no command")
	}
	dir := s.Dir
	if dir == "" {
		dir, _ = os.Getwd()
	}
	env := baseEnv(s, kind)
	var argv []string
	switch kind {
	case Bwrap:
		argv = bwrapArgs(s, dir)
	case Proot:
		argv = prootArgs(s, dir)
	case Direct, Host:
		return directCmd(s, env, dir)
	default:
		return nil, fmt.Errorf("unknown runtime %q", kind)
	}
	argv = append(argv, s.Argv...)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = pick(s.Stdin, os.Stdin), pick(s.Stdout, os.Stdout), pick(s.Stderr, os.Stderr)
	if rootSandboxed(kind, s) {
		if err := wrapRootSandbox(cmd, s.Root); err != nil {
			return nil, err
		}
	}
	return cmd, nil
}

func pick(f, def *os.File) *os.File {
	if f != nil {
		return f
	}
	return def
}

// baseEnv is the program's environment. In a sandbox (bwrap, proot) the store
// is the whole system, so only an allowlist of the caller's variables passes
// in. The direct and host runtimes do not isolate anything: the program runs
// on the host like any other, so it gets the caller's whole environment
// (HISTFILE, GIT_*, a tool's own settings ...), except the dynamic loader's
// variables, which would load host libraries into a store program. An isolated
// run (maintainer scripts) always gets the minimal one.
func baseEnv(s Spec, kind Kind) []string {
	keep := []string{"HOME", "USER", "LOGNAME", "TERM", "LANG", "LC_ALL", "LC_CTYPE", "LANGUAGE", "DISPLAY",
		"WAYLAND_DISPLAY", "XDG_RUNTIME_DIR", "XDG_SESSION_TYPE", "XDG_CURRENT_DESKTOP", "DBUS_SESSION_BUS_ADDRESS",
		"PULSE_SERVER", "XAUTHORITY", "COLORTERM", "TZ", "EDITOR", "VISUAL", "PAGER", "SSH_AUTH_SOCK", "NO_COLOR",
		"http_proxy", "https_proxy", "no_proxy", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"}
	var env []string
	if !s.Isolate && (kind == Direct || kind == Host) {
		for _, kv := range os.Environ() {
			k, _, _ := strings.Cut(kv, "=")
			if k == "PATH" || k == "LPM_STORE" || strings.HasPrefix(k, "LD_") {
				continue
			}
			env = append(env, kv)
		}
	} else if !s.Isolate {
		for _, k := range keep {
			if v, ok := os.LookupEnv(k); ok {
				env = append(env, k+"="+v)
			}
		}
	} else {
		env = append(env, "HOME=/root", "TERM=dumb", "LANG=C.UTF-8")
		env = append(env, "DEBIAN_FRONTEND=noninteractive", "DPKG_MAINTSCRIPT_NAME=lpm")
	}
	env = fixLocale(s.Root, env)
	if os.Getenv("TZ") == "" {
		if t, err := os.Readlink("/etc/localtime"); err == nil {
			if i := strings.Index(t, "zoneinfo/"); i >= 0 {
				env = append(env, "TZ="+t[i+len("zoneinfo/"):])
			}
		}
	}
	env = append(env, "PATH="+storePath, "LPM_STORE=1")
	return mergeEnv(env, s.Env)
}

// mergeEnv appends extra to env; a key set in extra replaces the inherited
// value (getenv returns the first match, so duplicates would not override).
func mergeEnv(env, extra []string) []string {
	if len(extra) == 0 {
		return env
	}
	set := map[string]bool{}
	for _, kv := range extra {
		k, _, _ := strings.Cut(kv, "=")
		set[k] = true
	}
	out := env[:0:0]
	for _, kv := range env {
		if k, _, _ := strings.Cut(kv, "="); !set[k] {
			out = append(out, kv)
		}
	}
	return append(out, extra...)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func bwrapArgs(s Spec, dir string) []string {
	a := []string{bwrapPath, "--bind", s.Root, "/", "--proc", "/proc", "--ro-bind", "/sys", "/sys", "--die-with-parent"}
	if s.Isolate {
		// maintainer scripts: private minimal /dev and namespaces; when lpm
		// itself runs as root, also drop every capability so a foreign
		// package's script cannot touch host devices or the kernel
		a = append(a, "--dev", "/dev", "--unshare-pid", "--unshare-ipc", "--unshare-uts")
		if os.Geteuid() == 0 {
			a = append(a, "--cap-drop", "ALL")
		}
	} else {
		a = append(a, "--dev-bind", "/dev", "/dev")
	}
	if s.AsRoot && os.Geteuid() != 0 {
		a = append(a, "--unshare-user", "--uid", "0", "--gid", "0")
	}
	hostFiles := []string{"/etc/resolv.conf", "/etc/hosts", "/etc/localtime"}
	if s.Isolate {
		hostFiles = []string{"/etc/resolv.conf"}
	}
	for _, f := range hostFiles {
		if !exists(f) {
			continue
		}
		// a symlink inside the store (possibly dangling) cannot be a mount
		// target; keep the store's own file in that case.
		if isSymlink(filepath.Join(s.Root, f)) {
			continue
		}
		a = append(a, "--ro-bind-try", realOr(f), f)
	}
	if s.Isolate {
		cd := "/"
		if s.Dir != "" {
			cd = s.Dir // inside the store
		}
		a = append(a, "--tmpfs", "/tmp", "--chdir", cd)
		return append(a, "--")
	}
	for _, f := range []string{"/etc/passwd", "/etc/group"} {
		if m := mergedAccounts(s.Root, f); m != "" && !isSymlink(filepath.Join(s.Root, f)) {
			a = append(a, "--ro-bind-try", m, f)
		}
	}
	if exists("/etc/machine-id") && !isSymlink(filepath.Join(s.Root, "etc/machine-id")) {
		a = append(a, "--ro-bind-try", "/etc/machine-id", "/etc/machine-id")
	}
	a = append(a, "--bind", "/tmp", "/tmp")
	home, _ := os.UserHomeDir()
	if home != "" && exists(home) {
		a = append(a, "--bind", home, home)
	}
	if rd := os.Getenv("XDG_RUNTIME_DIR"); rd != "" && exists(rd) {
		a = append(a, "--bind", rd, rd)
	}
	for _, d := range []string{"/run/dbus", "/run/systemd/resolve", "/media", "/mnt", "/run/media", "/srv", "/var/run/dbus"} {
		if exists(d) {
			a = append(a, "--bind-try", d, d)
		}
	}
	for _, d := range []string{"/usr/share/fonts", "/usr/share/icons", "/usr/share/themes"} {
		if exists(d) {
			a = append(a, "--ro-bind-try", d, "/run/host"+d)
		}
	}
	a = append(a, "--ro-bind", "/", "/run/host/root")
	if dir != "" && exists(dir) && !strings.HasPrefix(dir, home) && !strings.HasPrefix(dir, "/tmp") {
		a = append(a, "--bind-try", dir, dir)
	}
	a = append(a, "--chdir", dir, "--")
	return a
}

func realOr(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func prootArgs(s Spec, dir string) []string {
	a := []string{prootPath, "-r", s.Root, "--link2symlink", "--kill-on-exit"}
	if s.AsRoot {
		a = append(a, "-0")
	}
	binds := []string{"/dev", "/proc", "/sys"}
	if s.Isolate && os.Geteuid() == 0 {
		// real root: the root sandbox helper provides a minimal /dev and a
		// private /proc; the host's /sys stays out
		binds = []string{"/dev", "/proc"}
	}
	if !s.Isolate {
		binds = append(binds, "/tmp")
		if home, _ := os.UserHomeDir(); home != "" {
			binds = append(binds, home)
		}
		if rd := os.Getenv("XDG_RUNTIME_DIR"); rd != "" {
			binds = append(binds, rd)
		}
		for _, f := range []string{"/etc/passwd", "/etc/group"} {
			if m := mergedAccounts(s.Root, f); m != "" {
				a = append(a, "-b", m+":"+f)
			}
		}
		if s.Termux {
			binds = append(binds, "/storage", "/sdcard", "/data/data/com.termux", "/system", "/apex", "/linkerconfig/ld.config.txt")
		}
		a = append(a, "-w", dir)
	} else if s.Dir != "" {
		a = append(a, "-w", s.Dir)
	} else {
		a = append(a, "-w", "/")
	}
	for _, f := range []string{"/etc/resolv.conf", "/etc/hosts"} {
		binds = append(binds, f)
	}
	for _, b := range binds {
		if exists(b) {
			a = append(a, "-b", b)
		}
	}
	if s.Termux && !exists("/etc/resolv.conf") {
		// Android has no /etc/resolv.conf: provide Termux's copy if present
		if p := os.Getenv("PREFIX") + "/etc/resolv.conf"; exists(p) {
			a = append(a, "-b", p+":/etc/resolv.conf")
		}
	}
	return a
}

// directCmd runs the program through the store's ELF interpreter with an
// explicit library path. No isolation: absolute paths refer to the host.
func directCmd(s Spec, env []string, dir string) (*exec.Cmd, error) {
	prog, err := Which(s.Root, s.Argv[0])
	if err != nil {
		return nil, err
	}
	argv0, pre := storeArgv0(s.Root, s.Argv[0]), []string(nil)
	if ip, args, ok := storeScriptInterp(s.Root, prog); ok {
		// a script whose interpreter is in the store: the kernel would run the host's
		// (#!/usr/bin/python3 is the host's python here), so the store's runs it. It
		// starts under its real path: Python finds its library from there
		pre = append(args, prog)
		prog, argv0 = ip, ip
	}
	interp, err := ElfInterp(prog)
	var argv []string
	var emuEnv []string
	emulated := false
	if emu, extra, ok := emulatorFor(prog, s.Root, s.Emulator); ok {
		emulated = true
		// a program of another architecture (an x86-64 store on an arm64 phone):
		// its emulator loads it with the store's libraries
		argv, emuEnv = emu, extra
	} else if err == nil && interp != "" {
		ld, err := archive.ResolveAll(s.Root, strings.TrimPrefix(interp, "/"))
		if err != nil {
			return nil, err
		}
		// the program's own search path too (Alpine's perl finds libperl.so in
		// /usr/lib/perl5/core_perl/CORE through it, which is the host's path here)
		dirs := LibDirs(s.Root)
		for _, d := range elfRunpaths(s.Root, prog) {
			if !slices.Contains(dirs, d) {
				dirs = append(dirs, d)
			}
		}
		argv = []string{ld, "--library-path", strings.Join(dirs, ":"), "--argv0", argv0, prog}
	} else {
		argv = []string{prog} // static binary or script
	}
	argv = append(argv, pre...)
	argv = append(argv, s.Argv[1:]...)
	cmd := exec.Command(argv[0], argv[1:]...)
	// PATH is the caller's: the store's programs cannot run by themselves here (they need
	// the store's ELF interpreter, which only this launcher supplies), so its bin
	// directories on PATH would make a shell from the store, or any program that starts
	// others, find store binaries that fail ("required file not found") instead of the
	// host's commands and lpm's exported shims
	hostPath := os.Getenv("PATH")
	if hostPath == "" {
		hostPath = storePath
	}
	var penv []string
	for _, e := range env {
		if strings.HasPrefix(e, "PATH=") {
			e = "PATH=" + hostPath
		}
		penv = append(penv, e)
	}
	extra := append(append(storeOpenSSL(s.Root, penv), storeICU(s.Root, penv)...), storeTessdata(s.Root, penv)...)
	extra = append(extra, storePerl(s.Root, penv)...)
	if !emulated {
		// the plugin is chosen for this machine's CPU: not for an emulated store
		extra = append(extra, storeGGML(s.Root, penv)...)
	}
	cmd.Env = mergeEnv(penv, append(extra, emuEnv...))
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = pick(s.Stdin, os.Stdin), pick(s.Stdout, os.Stdout), pick(s.Stderr, os.Stderr)
	return cmd, nil
}

// storeArgv0: the name a store program starts under: its path in the store,
// keeping the last part as typed (a multi-call program such as busybox goes by
// it). The bare name would be looked up on the host's PATH by programs that
// find their files from where they run (Python's library: python3 started as
// "python3" looked in the host's /usr/lib). The program itself is what Which
// finds; this is only the name.
func storeArgv0(root, cmd string) string {
	if strings.Contains(cmd, "/") {
		if d, err := archive.ResolveAll(root, strings.TrimPrefix(filepath.Dir(cmd), "/")); err == nil {
			return filepath.Join(d, filepath.Base(cmd))
		}
		return cmd
	}
	for _, d := range strings.Split(storePath, ":") {
		dir, err := archive.ResolveAll(root, strings.TrimPrefix(d, "/"))
		if err != nil {
			continue
		}
		p := filepath.Join(dir, cmd)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return cmd
}

// storeOpenSSL: the store's OpenSSL modules (providers such as legacy.so) for
// its programs; OpenSSL looks for them at a built-in absolute path, which here
// is the host's. Nothing if the store has none or the caller chose a directory.
func storeOpenSSL(root string, env []string) []string {
	for _, e := range env {
		if strings.HasPrefix(e, "OPENSSL_MODULES=") {
			return nil
		}
	}
	for _, d := range []string{"usr/lib/ossl-modules", "usr/lib64/ossl-modules", "usr/lib/" + goruntime.GOARCH + "-linux-gnu/ossl-modules"} {
		if p, err := archive.ResolveAll(root, d); err == nil {
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				return []string{"OPENSSL_MODULES=" + p}
			}
		}
	}
	return nil
}

// ICUHostDir is where the host's ICU keeps its data (a variable for the tests).
var ICUHostDir = "/usr/share/icu"

// storeICU: the store's ICU data (usr/share/icu/VERSION/icudt*.dat) for its
// programs; ICU looks for it at a built-in absolute path, the host's, where
// another version's data is (deno crashed without it). ICU_DATA replaces that
// path, so the host's data directories stay in the list for host programs
// started from the store: each ICU version reads only its own file
// (icudt73l.dat, icudt78l.dat). Nothing if the store has none or the caller set it.
func storeICU(root string, env []string) []string {
	for _, e := range env {
		if strings.HasPrefix(e, "ICU_DATA=") {
			return nil
		}
	}
	dataDirs := func(base string) []string {
		var out []string
		ents, _ := os.ReadDir(base)
		for _, e := range ents {
			if m, _ := filepath.Glob(filepath.Join(base, e.Name(), "icudt*.dat")); len(m) > 0 {
				out = append(out, filepath.Join(base, e.Name()))
			}
		}
		return out
	}
	base, err := archive.ResolveAll(root, "usr/share/icu")
	if err != nil {
		return nil
	}
	dirs := dataDirs(base)
	if len(dirs) == 0 {
		return nil
	}
	return []string{"ICU_DATA=" + strings.Join(append(dirs, dataDirs(ICUHostDir)...), ":")}
}

// storeTessdata: the store's Tesseract language data (usr/share/tessdata) for
// its programs; Tesseract looks for it at a built-in absolute path, the host's,
// and failed ("cannot open directory: /usr/share/tessdata/"). Nothing if the
// store has none or the caller set TESSDATA_PREFIX.
func storeTessdata(root string, env []string) []string {
	for _, e := range env {
		if strings.HasPrefix(e, "TESSDATA_PREFIX=") {
			return nil
		}
	}
	dir, err := archive.ResolveAll(root, "usr/share/tessdata")
	if err != nil {
		return nil
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "*.traineddata")); len(m) == 0 {
		return nil
	}
	return []string{"TESSDATA_PREFIX=" + dir}
}

// perlIncDirs are the module directories distributions build into perl's @INC
// (Alpine, Arch, Debian, Fedora), as globs inside the store.
var perlIncDirs = []string{
	"etc/perl",
	"usr/local/lib/perl5/site_perl", "usr/local/share/perl5/site_perl", "usr/local/lib/perl5", "usr/local/share/perl5",
	"usr/local/lib/*/perl/5.*", "usr/local/share/perl/5.*",
	"usr/lib/perl5/vendor_perl", "usr/share/perl5/vendor_perl", "usr/lib/perl5/core_perl", "usr/share/perl5/core_perl",
	"usr/lib/perl5/5.*/site_perl", "usr/lib/perl5/5.*/vendor_perl", "usr/lib/perl5/5.*/core_perl",
	"usr/share/perl5/site_perl",
	"usr/lib/*/perl5/5.*", "usr/share/perl5", "usr/lib/*/perl-base", "usr/lib/*/perl/5.*", "usr/share/perl/5.*",
	"usr/lib64/perl5/vendor_perl", "usr/lib64/perl5", "usr/lib/perl5",
}

// storePerl: the store's Perl modules for its perl (PERL5LIB). perl looks for
// them at built-in absolute paths, the host's here: Alpine's mosh failed ("Can't
// locate warnings.pm in @INC"). Nothing if the store has no perl or the caller
// set PERL5LIB.
func storePerl(root string, env []string) []string {
	for _, e := range env {
		if strings.HasPrefix(e, "PERL5LIB=") {
			return nil
		}
	}
	if _, err := archive.ResolveAll(root, "usr/bin/perl"); err != nil || !exists(filepath.Join(root, "usr/bin/perl")) {
		return nil
	}
	var dirs []string
	for _, pat := range perlIncDirs {
		m, _ := filepath.Glob(filepath.Join(root, pat))
		for _, d := range m {
			if fi, err := os.Stat(d); err == nil && fi.IsDir() && !slices.Contains(dirs, d) {
				dirs = append(dirs, d)
			}
		}
	}
	if len(dirs) == 0 {
		return nil
	}
	return []string{"PERL5LIB=" + strings.Join(dirs, ":")}
}

// CPUInfoPath is where the CPU's features are read (a variable for the tests).
var CPUInfoPath = "/proc/cpuinfo"

// ggmlARM64: ggml's CPU plugin variants for 64-bit ARM Linux and the features
// each needs (ggml's src/CMakeLists.txt), as /proc/cpuinfo names them: asimddp
// dot product, asimdhp half-precision vectors, i8mm 8-bit matrix multiply.
// ggml scores a variant by its features and loads the best one the CPU has.
var ggmlARM64 = map[string][]string{
	"armv8.0_1": nil,
	"armv8.2_1": {"asimddp"},
	"armv8.2_2": {"asimddp", "asimdhp"},
	"armv8.2_3": {"asimddp", "asimdhp", "sve"},
	"armv8.6_1": {"asimddp", "asimdhp", "sve", "i8mm"},
	"armv8.6_2": {"asimddp", "asimdhp", "sve", "i8mm", "sve2"},
	"armv9.2_1": {"asimddp", "asimdhp", "sve", "i8mm", "sme"},
	"armv9.2_2": {"asimddp", "asimdhp", "sve", "i8mm", "sve2", "sme"},
}

// cpuFeatures: the features every core has (on a big.LITTLE CPU a program may
// run on any of them), from the "Features" lines of /proc/cpuinfo.
func cpuFeatures() map[string]bool {
	data, err := os.ReadFile(CPUInfoPath)
	if err != nil {
		return nil
	}
	var all map[string]bool
	for _, line := range strings.Split(string(data), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(k) != "Features" {
			continue
		}
		core := map[string]bool{}
		for _, f := range strings.Fields(v) {
			core[f] = true
		}
		if all == nil {
			all = core
			continue
		}
		for f := range all {
			if !core[f] {
				delete(all, f)
			}
		}
	}
	return all
}

// storeGGML: the store's ggml CPU plugin for its programs. ggml (llama.cpp,
// whisper.cpp) loads its compute plugins from a built-in directory, the host's
// /usr/lib, and from its program's directory, which here is the store
// loader's; it finds none and runs nothing ("no backends are loaded").
// GGML_BACKEND_PATH loads one plugin, so this is the one ggml would pick: the
// variant with the most features, all of which every core has. A store built
// without variants has a single libggml-cpu.so. Nothing if the store has no
// ggml, no variant fits, or the caller set GGML_BACKEND_PATH.
func storeGGML(root string, env []string) []string {
	for _, e := range env {
		if strings.HasPrefix(e, "GGML_BACKEND_PATH=") {
			return nil
		}
	}
	lib, err := archive.ResolveAll(root, "usr/lib")
	if err != nil {
		return nil
	}
	if p := filepath.Join(lib, "libggml-cpu.so"); exists(p) {
		return []string{"GGML_BACKEND_PATH=" + p}
	}
	plugins, _ := filepath.Glob(filepath.Join(lib, "libggml-cpu-*.so"))
	if len(plugins) == 0 {
		return nil
	}
	have := cpuFeatures()
	best, bestN := "", -1
	for _, p := range plugins {
		name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "libggml-cpu-"), ".so")
		need, known := ggmlARM64[name]
		if !known || (have == nil && len(need) > 0) {
			continue
		}
		fits := true
		for _, f := range need {
			fits = fits && have[f]
		}
		if fits && len(need) > bestN {
			best, bestN = p, len(need)
		}
	}
	if best == "" {
		return nil
	}
	return []string{"GGML_BACKEND_PATH=" + best}
}

// storeScriptInterp: for a script (#!), its interpreter inside the store and
// the arguments before the script, as the kernel would pass them (the rest of
// the line is one argument; #!/usr/bin/env NAME looks NAME up in the store).
// ok is false for anything else, and for an interpreter the store lacks.
func storeScriptInterp(root, prog string) (string, []string, bool) {
	f, err := os.Open(prog)
	if err != nil {
		return "", nil, false
	}
	head := make([]byte, 256)
	n, _ := io.ReadFull(f, head)
	f.Close()
	line, _, _ := strings.Cut(string(head[:n]), "\n")
	if !strings.HasPrefix(line, "#!") {
		return "", nil, false
	}
	line = strings.TrimSpace(strings.TrimSuffix(line[2:], "\r"))
	interp, rest, _ := strings.Cut(line, " ")
	rest = strings.TrimSpace(rest)
	var args []string
	if filepath.Base(interp) == "env" {
		fs := strings.Fields(rest)
		for len(fs) > 0 && strings.HasPrefix(fs[0], "-") { // env -S NAME ARGS
			fs = fs[1:]
		}
		if len(fs) == 0 {
			return "", nil, false
		}
		interp, args = fs[0], fs[1:]
	} else if rest != "" {
		args = []string{rest}
	}
	p, err := Which(root, interp)
	if err != nil {
		return "", nil, false
	}
	if fi, err := os.Stat(p); err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
		return "", nil, false
	}
	return p, args, true
}

// BinfmtDir is where the kernel lists its binfmt_misc handlers (tests).
var BinfmtDir = "/proc/sys/fs/binfmt_misc"

// binfmtHandles reports whether an enabled binfmt_misc handler matches the
// file, as the kernel matches it: (bytes at offset & mask) == (magic & mask).
func binfmtHandles(prog string) bool {
	ents, err := os.ReadDir(BinfmtDir)
	if err != nil {
		return false
	}
	var head []byte
	for _, e := range ents {
		if e.Name() == "register" || e.Name() == "status" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(BinfmtDir, e.Name()))
		if err != nil || !strings.HasPrefix(string(b), "enabled") {
			continue
		}
		var off int
		var magic, mask []byte
		for _, l := range strings.Split(string(b), "\n") {
			k, v, _ := strings.Cut(l, " ")
			switch k {
			case "offset":
				fmt.Sscan(v, &off)
			case "magic":
				magic, _ = hex.DecodeString(strings.TrimSpace(v))
			case "mask":
				mask, _ = hex.DecodeString(strings.TrimSpace(v))
			}
		}
		if len(magic) == 0 {
			continue // an extension handler, not a magic one
		}
		if head == nil {
			f, err := os.Open(prog)
			if err != nil {
				return false
			}
			head = make([]byte, 128)
			n, _ := io.ReadFull(f, head)
			f.Close()
			head = head[:n]
		}
		if off+len(magic) > len(head) {
			continue
		}
		ok := true
		for i := range magic {
			m := byte(0xff)
			if i < len(mask) {
				m = mask[i]
			}
			if head[off+i]&m != magic[i]&m {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// elfMachines are the ELF machine numbers of the Go architectures lpm runs on.
var elfMachines = map[string]uint16{"amd64": 62, "arm64": 183, "386": 3, "arm": 40, "riscv64": 243}

// hostMachine is this machine's ELF machine number (a variable for the tests).
var hostMachine = elfMachines[goruntime.GOARCH]

// LookPath finds an emulator (a variable for the tests).
var LookPath = exec.LookPath

// elfMachine reads the machine field of an ELF file (0 if it is none).
func elfMachine(path string) uint16 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	var h [20]byte
	if n, _ := io.ReadFull(f, h[:]); n < 20 || string(h[:4]) != "\x7fELF" {
		return 0
	}
	if h[5] == 2 { // big-endian
		return uint16(h[18])<<8 | uint16(h[19])
	}
	return uint16(h[18]) | uint16(h[19])<<8
}

// emulatorFor is how to run prog when it is built for another architecture
// than this machine's (a store of another architecture, its source's arch =):
// box64 for x86-64 programs (it uses the host's libraries where it can and
// the store's x86-64 ones for the rest), else qemu-user with the store as
// its root for libraries. ok is false for this machine's own programs, for
// files that are not ELF and when no emulator is installed.
func emulatorFor(prog, root, choice string) (argv, env []string, ok bool) {
	m := elfMachine(prog)
	if m == 0 || m == hostMachine {
		return nil, nil, false
	}
	qemuName := map[uint16]string{62: "x86_64", 3: "i386", 183: "aarch64", 40: "arm", 243: "riscv64"}[m]
	libs := strings.Join(LibDirs(root), ":")
	var bins []string
	for _, d := range strings.Split(storePath, ":") {
		bins = append(bins, filepath.Join(root, d))
	}
	boxEnv := append([]string{"BOX64_LD_LIBRARY_PATH=" + libs, "BOX64_PATH=" + strings.Join(bins, ":")}, Box64Defaults()...)
	qemu := func() ([]string, []string, bool) {
		for _, name := range []string{"qemu-" + qemuName + "-static", "qemu-" + qemuName} {
			if q, err := LookPath(name); err == nil && qemuName != "" {
				preloadGuard(root)
				return []string{q, "-L", root, prog}, []string{"QEMU_LD_PREFIX=" + root}, true
			}
		}
		return nil, nil, false
	}
	box := func() ([]string, []string, bool) {
		if m == 62 {
			if b, err := LookPath("box64"); err == nil {
				return []string{b, prog}, boxEnv, true
			}
		}
		return nil, nil, false
	}
	switch choice {
	case "qemu":
		return qemu()
	case "box64":
		if a, e, ok := box(); ok {
			return a, e, true
		}
	default:
		// auto: the kernel's binfmt_misc handler when there is one (lpm-binfmt makes
		// the same choice as below, for every program); else box64 (fast; with the
		// store's own libraries preferred) except for Go programs, which box64
		// cannot run, through qemu-user (the store's whole userland); each the
		// other's fallback
		if binfmtHandles(prog) {
			preloadGuard(root)
			return []string{prog}, append(boxEnv, "QEMU_LD_PREFIX="+root), true
		}
		first, second := box, qemu
		if IsGo(prog) {
			first, second = qemu, box
		}
		if a, e, ok := first(); ok {
			return a, e, true
		}
		return second()
	}
	if binfmtHandles(prog) {
		return []string{prog}, append(boxEnv, "QEMU_LD_PREFIX="+root), true
	}
	return nil, nil, false
}

// Box64Defaults are box64's settings for lpm's programs, unless the caller
// set them: the program's own libraries before box64's translations of the
// host's (a phone's are older or missing: SQLite, curl's), and no banner.
func Box64Defaults() []string {
	var out []string
	for _, kv := range []string{"BOX64_PREFER_EMULATED=1", "BOX64_NOBANNER=1", "BOX64_LOG=0"} {
		k, _, _ := strings.Cut(kv, "=")
		if _, set := os.LookupEnv(k); !set {
			out = append(out, kv)
		}
	}
	return out
}

// IsGo reports whether an ELF program was built by Go: it has Go's build ID
// note (owner "Go", type 4), which box64 users need to know (box64 cannot
// run Go programs: their signal handling and thread storage break it).
func IsGo(path string) bool {
	f, err := elf.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type != elf.PT_NOTE {
			continue
		}
		b := make([]byte, p.Filesz)
		if _, err := p.ReadAt(b, 0); err != nil {
			continue
		}
		for len(b) >= 12 {
			bo := f.ByteOrder
			namesz, descsz, typ := bo.Uint32(b[0:]), bo.Uint32(b[4:]), bo.Uint32(b[8:])
			name := b[12:]
			nameEnd := 12 + (namesz+3)&^3
			if uint32(len(b)) < nameEnd+(descsz+3)&^3 {
				break
			}
			if namesz == 4 && string(name[:3]) == "Go\x00" && typ == 4 {
				return true
			}
			b = b[nameEnd+(descsz+3)&^3:]
		}
	}
	return false
}

// preloadGuard gives a store of another architecture an empty
// etc/ld.so.preload: its loader, under qemu-user, would otherwise read the
// host's (Sailfish preloads ARM libraries there) and complain about each.
func preloadGuard(root string) {
	p := filepath.Join(root, "etc", "ld.so.preload")
	if _, err := os.Lstat(p); err == nil {
		return
	}
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, nil, 0o644)
}

// Which finds cmd in the store's PATH and returns the host path.
func Which(root, cmd string) (string, error) {
	if strings.Contains(cmd, "/") {
		return archive.ResolveAll(root, strings.TrimPrefix(cmd, "/"))
	}
	for _, d := range strings.Split(storePath, ":") {
		r, err := archive.ResolveAll(root, strings.TrimPrefix(d, "/")+"/"+cmd)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(r); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
			return r, nil
		}
	}
	return "", fmt.Errorf("%s: command not found in store", cmd)
}

// LibDirs lists library directories of a store (ld.so.conf + defaults).
func LibDirs(root string) []string {
	var dirs []string
	seen := map[string]bool{}
	add := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" || seen[d] {
			return
		}
		seen[d] = true
		if p, err := archive.ResolveAll(root, strings.TrimPrefix(d, "/")); err == nil {
			if exists(p) {
				dirs = append(dirs, p)
			}
		}
	}
	var readConf func(f string, depth int)
	readConf = func(f string, depth int) {
		if depth > 4 {
			return
		}
		fh, err := os.Open(filepath.Join(root, f))
		if err != nil {
			return
		}
		defer fh.Close()
		sc := bufio.NewScanner(fh)
		for sc.Scan() {
			l := strings.TrimSpace(sc.Text())
			if i := strings.IndexByte(l, '#'); i >= 0 {
				l = strings.TrimSpace(l[:i])
			}
			if strings.HasPrefix(l, "include ") {
				pat := strings.TrimSpace(strings.TrimPrefix(l, "include "))
				matches, _ := filepath.Glob(filepath.Join(root, pat))
				for _, m := range matches {
					rel, _ := filepath.Rel(root, m)
					readConf(rel, depth+1)
				}
			} else if l != "" {
				add(l)
			}
		}
	}
	readConf("etc/ld.so.conf", 0)
	if b, err := os.ReadFile(filepath.Join(root, "etc/ld-musl-"+muslArch()+".path")); err == nil {
		for _, d := range strings.FieldsFunc(string(b), func(r rune) bool { return r == ':' || r == '\n' }) {
			add(d)
		}
	}
	for _, d := range []string{"/lib", "/usr/lib", "/lib64", "/usr/lib64", "/usr/local/lib",
		"/lib/x86_64-linux-gnu", "/usr/lib/x86_64-linux-gnu", "/lib/aarch64-linux-gnu", "/usr/lib/aarch64-linux-gnu",
		"/lib/arm-linux-gnueabihf", "/usr/lib/arm-linux-gnueabihf", "/lib/i386-linux-gnu", "/usr/lib/i386-linux-gnu"} {
		add(d)
	}
	return append(dirs, runpathDirs(root, dirs)...)
}

// runpathDirs are the store directories that the store's libraries name in
// their own search path (DT_RUNPATH/DT_RPATH: Alpine's libpulse looks in
// /usr/lib/pulseaudio). Through the store's loader on the host those paths
// would be the host's, so they are added inside the store. The scan is cached
// in the store (.lpm-runpaths), keyed by the library directories' times.
func runpathDirs(root string, libDirs []string) []string {
	var key strings.Builder
	for _, d := range libDirs {
		if fi, err := os.Stat(d); err == nil {
			fmt.Fprintf(&key, "%s %d\n", d, fi.ModTime().UnixNano())
		}
	}
	cache := filepath.Join(root, ".lpm-runpaths")
	if b, err := os.ReadFile(cache); err == nil {
		if head, rest, ok := strings.Cut(string(b), "--\n"); ok && head == key.String() {
			return strings.Fields(rest)
		}
	}
	seen := map[string]bool{}
	for _, d := range libDirs {
		seen[d] = true
	}
	var out []string
	for _, d := range libDirs {
		ents, _ := os.ReadDir(d)
		for _, e := range ents {
			if !strings.Contains(e.Name(), ".so") || e.IsDir() {
				continue
			}
			for _, dir := range elfRunpaths(root, filepath.Join(d, e.Name())) {
				if !seen[dir] {
					seen[dir] = true
					out = append(out, dir)
				}
			}
		}
	}
	os.WriteFile(cache, []byte(key.String()+"--\n"+strings.Join(out, "\n")+"\n"), 0o644) // a read-only store: just not cached
	return out
}

// elfRunpaths are the existing store directories one ELF file names in its
// DT_RUNPATH/DT_RPATH ($ORIGIN is the file's directory, absolute paths are
// inside the store).
func elfRunpaths(root, file string) []string {
	f, err := elf.Open(file)
	if err != nil {
		return nil
	}
	var paths []string
	for _, tag := range []elf.DynTag{elf.DT_RUNPATH, elf.DT_RPATH} {
		if v, err := f.DynString(tag); err == nil {
			for _, x := range v {
				paths = append(paths, strings.Split(x, ":")...)
			}
		}
	}
	f.Close()
	var out []string
	for _, rp := range paths {
		var dir string
		switch {
		case strings.HasPrefix(rp, "$ORIGIN") || strings.HasPrefix(rp, "${ORIGIN}"):
			dir = filepath.Join(filepath.Dir(file), strings.TrimPrefix(strings.TrimPrefix(rp, "${ORIGIN}"), "$ORIGIN"))
		case strings.HasPrefix(rp, "/"):
			p, err := archive.ResolveAll(root, strings.TrimPrefix(rp, "/"))
			if err != nil {
				continue
			}
			dir = p
		default:
			continue
		}
		if exists(dir) {
			out = append(out, dir)
		}
	}
	return out
}

// parentDeathSignal is the signal the kernel sends this process when its parent
// ends (prctl PR_SET_PDEATHSIG: an app's helper set it before starting an exported
// command). It belongs to one thread, the one the parent started; package
// variables are set during init, on that thread.
var parentDeathSignal, parentPID = func() (uintptr, int) {
	var sig int32
	if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, 2, uintptr(unsafe.Pointer(&sig)), 0); e != 0 { // PR_GET_PDEATHSIG
		return 0, 0
	}
	return uintptr(sig), os.Getppid()
}()

// keepParentDeathSignal: lpm's exec runs on any of Go's threads, and the kernel
// keeps only that thread's setting, none: a program started through a shim
// outlived the app that started it (Knowledge's llama-server kept running). The
// thread that execs gets it back; if the parent has already ended, the signal
// comes now, as it would have.
func keepParentDeathSignal() {
	if parentDeathSignal == 0 {
		return
	}
	goruntime.LockOSThread()                                       // the exec happens on this thread
	syscall.RawSyscall(syscall.SYS_PRCTL, 1, parentDeathSignal, 0) // PR_SET_PDEATHSIG
	if os.Getppid() != parentPID {
		syscall.Kill(os.Getpid(), syscall.Signal(parentDeathSignal))
	}
}

// Run executes spec and returns the exit code.
func Run(kind Kind, s Spec) (int, error) {
	cmd, err := Command(kind, s)
	if err != nil {
		return 127, err
	}
	if s.Exec {
		path := cmd.Path
		keepParentDeathSignal()
		if err := syscall.Exec(path, cmd.Args, cmd.Env); err != nil {
			return 126, err
		}
	}
	if err := cmd.Start(); err != nil {
		return 127, err
	}
	if s.Timeout > 0 {
		t := time.AfterFunc(s.Timeout, func() { cmd.Process.Kill() })
		defer t.Stop()
	}
	err = cmd.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 127, err
	}
	return 0, nil
}

func isSymlink(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

// mergedAccounts writes the store's passwd/group file extended with the host
// entries it lacks (so the invoking user has a name inside the store while
// system users the store's packages created keep working). Returns the path
// of the merged file, or "" if there is nothing to merge.
func mergedAccounts(root, file string) string {
	host, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	storeData, _ := os.ReadFile(filepath.Join(root, file))
	seen := map[string]bool{}
	var out []string
	for _, l := range strings.Split(string(storeData), "\n") {
		if l == "" {
			continue
		}
		seen[strings.SplitN(l, ":", 2)[0]] = true
		out = append(out, l)
	}
	for _, l := range strings.Split(string(host), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if name := strings.SplitN(l, ":", 2)[0]; !seen[name] {
			seen[name] = true
			out = append(out, l)
		}
	}
	dir := filepath.Join(filepath.Dir(root), "runtime")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return file
	}
	dst := filepath.Join(dir, filepath.Base(file))
	data := []byte(strings.Join(out, "\n") + "\n")
	if old, err := os.ReadFile(dst); err == nil && string(old) == string(data) {
		return dst
	}
	tmp := fmt.Sprintf("%s.%d", dst, os.Getpid())
	if os.WriteFile(tmp, data, 0o644) != nil || os.Rename(tmp, dst) != nil {
		return file
	}
	return dst
}

// fixLocale replaces locale variables naming a locale the store does not
// have with C.UTF-8 (built into glibc ≥ 2.35; musl ignores locales), so
// programs such as tmux do not refuse to start.
func fixLocale(root string, env []string) []string {
	hasArchive := exists(filepath.Join(root, "usr/lib/locale/locale-archive"))
	for i, e := range env {
		k, v, _ := strings.Cut(e, "=")
		if k != "LANG" && k != "LC_ALL" && k != "LC_CTYPE" {
			continue
		}
		if v == "" || v == "C" || v == "POSIX" || strings.HasPrefix(v, "C.") || hasArchive {
			continue
		}
		name := strings.Replace(strings.Replace(v, "UTF-8", "utf8", 1), "utf-8", "utf8", 1)
		if exists(filepath.Join(root, "usr/lib/locale", name, "LC_CTYPE")) || exists(filepath.Join(root, "usr/lib/locale", v, "LC_CTYPE")) {
			continue
		}
		env[i] = k + "=C.UTF-8"
	}
	return env
}

func probeBwrap(p string) bool {
	key := ""
	if fi, err := os.Stat(p); err == nil {
		key = fmt.Sprintf("%s %d %d", p, fi.Size(), fi.ModTime().UnixNano())
	}
	if ProbeCache != "" && key != "" {
		if fi, err := os.Stat(ProbeCache); err == nil && time.Since(fi.ModTime()) < 24*time.Hour {
			if b, err := os.ReadFile(ProbeCache); err == nil {
				if k, v, ok := strings.Cut(strings.TrimSpace(string(b)), "\t"); ok && k == key {
					return v == "ok"
				}
			}
		}
	}
	// probe: can we create a user namespace?
	ok := exec.Command(p, "--ro-bind", "/", "/", "--unshare-user", "--uid", "0", "true").Run() == nil
	if ProbeCache != "" && key != "" {
		v := "fail"
		if ok {
			v = "ok"
		}
		os.MkdirAll(filepath.Dir(ProbeCache), 0o755)
		os.WriteFile(ProbeCache, []byte(key+"\t"+v+"\n"), 0o644)
	}
	return ok
}

// BwrapPath returns the host's bubblewrap and whether it works here.
func BwrapPath() (string, bool) {
	detect()
	return bwrapPath, bwrapOK
}
