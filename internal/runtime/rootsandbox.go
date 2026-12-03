package runtime

// When lpm runs as real root and has no working bubblewrap, maintainer
// scripts run under proot, which only translates paths: it is no security
// boundary, and a script running as real root with the host's /dev, /sys
// and /proc could reach the machine directly. lpm therefore starts proot
// through itself (RootSandboxArg) in new mount, PID, IPC and UTS namespaces,
// and before running proot the helper
//
//   - mounts a fresh /proc (only the script's processes) and makes
//     /proc/sys, /proc/sysrq-trigger and friends read-only,
//   - replaces /dev with a tmpfs holding only null, zero, full, random,
//     urandom and tty,
//   - makes every mount read-only except the store root (and a private
//     /tmp; the host's /tmp only when the store itself lives under it),
//   - drops every capability except those package scripts use (file
//     ownership and modes, setuid/setgid for account tools, chroot, file
//     capabilities), and sets no_new_privs.
//
// These mounts exist only in the helper's private mount namespace.

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// RootSandboxArg is the hidden first argument lpm re-executes itself with
// to run the helper (see RootSandboxMain).
const RootSandboxArg = "__root-sandbox"

// rootSandboxed reports whether runs of spec under kind go through the helper.
func rootSandboxed(kind Kind, s Spec) bool {
	return kind == Proot && s.Isolate && os.Geteuid() == 0
}

// wrapRootSandbox turns argv into a helper invocation in new namespaces.
func wrapRootSandbox(cmd *exec.Cmd, root string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd.Path = self
	cmd.Args = append([]string{self, RootSandboxArg, root, "--"}, cmd.Args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWIPC | syscall.CLONE_NEWUTS,
		Pdeathsig:  syscall.SIGKILL,
	}
	return nil
}

// RootSandboxMain is the helper: args are <store root> -- <argv...>. It
// runs in the namespaces wrapRootSandbox requested, sets them up, drops
// capabilities and executes argv. It returns only on failure.
func RootSandboxMain(args []string) int {
	if len(args) < 3 || args[1] != "--" {
		fmt.Fprintln(os.Stderr, "usage: lpm "+RootSandboxArg+" <root> -- <command...>")
		return 2
	}
	root, argv := filepath.Clean(args[0]), args[2:]
	// capabilities and no_new_privs are per thread: set them on the thread
	// that calls execve
	goruntime.LockOSThread()
	if err := setupRootSandbox(root); err != nil {
		fmt.Fprintf(os.Stderr, "lpm sandbox: %v\n", err)
		return 125
	}
	path, err := exec.LookPath(argv[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "lpm sandbox: %v\n", err)
		return 127
	}
	if err := dropCapabilities(); err != nil {
		fmt.Fprintf(os.Stderr, "lpm sandbox: %v\n", err)
		return 125
	}
	err = syscall.Exec(path, argv, os.Environ())
	fmt.Fprintf(os.Stderr, "lpm sandbox: %s: %v\n", argv[0], err)
	return 126
}

func under(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

func setupRootSandbox(root string) error {
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return fmt.Errorf("store root %s: not a directory", root)
	}
	// nothing below propagates back to the host
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("private mounts: %w", err)
	}
	// the store root becomes its own mount, so it stays writable below
	if err := unix.Mount(root, root, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return fmt.Errorf("bind %s: %w", root, err)
	}
	if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return fmt.Errorf("mount /proc: %w", err)
	}
	for _, p := range []string{"/proc/sys", "/proc/sysrq-trigger", "/proc/irq", "/proc/bus", "/proc/fs", "/proc/acpi", "/proc/scsi"} {
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		if err := bindReadOnly(p); err != nil {
			return fmt.Errorf("read-only %s: %w", p, err)
		}
	}
	if err := minimalDev(); err != nil {
		return fmt.Errorf("/dev: %w", err)
	}
	keepTmp := under(root, "/tmp")
	if !keepTmp {
		if err := unix.Mount("tmpfs", "/tmp", "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=1777"); err != nil {
			return fmt.Errorf("mount /tmp: %w", err)
		}
	}
	unix.Sethostname([]byte("lpm"))
	return readOnlyHost(root, keepTmp)
}

func bindReadOnly(p string) error {
	if err := unix.Mount(p, p, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		return err
	}
	return unix.Mount("", p, "", unix.MS_REMOUNT|unix.MS_BIND|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, "")
}

// minimalDev mounts a tmpfs on /dev holding only the harmless character
// devices, bind-mounted from the host's nodes (opened before /dev is
// covered; mknod is not allowed in a user namespace).
func minimalDev() error {
	names := []string{"null", "zero", "full", "random", "urandom", "tty"}
	fds := map[string]int{}
	for _, n := range names {
		fd, err := unix.Open("/dev/"+n, unix.O_PATH|unix.O_CLOEXEC, 0)
		if err == nil {
			fds[n] = fd
		}
	}
	defer func() {
		for _, fd := range fds {
			unix.Close(fd)
		}
	}()
	if fds["null"] == 0 {
		return errors.New("the host has no /dev/null")
	}
	if err := unix.Mount("tmpfs", "/dev", "tmpfs", unix.MS_NOSUID|unix.MS_NOEXEC, "mode=755,size=1m"); err != nil {
		return err
	}
	for _, n := range names {
		fd, ok := fds[n]
		if !ok {
			continue
		}
		p := "/dev/" + n
		if err := os.WriteFile(p, nil, 0o666); err != nil {
			return err
		}
		if err := unix.Mount("/proc/self/fd/"+strconv.Itoa(fd), p, "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	for name, target := range map[string]string{"fd": "/proc/self/fd", "stdin": "/proc/self/fd/0",
		"stdout": "/proc/self/fd/1", "stderr": "/proc/self/fd/2"} {
		os.Symlink(target, "/dev/"+name)
	}
	if err := os.Mkdir("/dev/shm", 0o1777); err == nil {
		unix.Mount("tmpfs", "/dev/shm", "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=1777")
	}
	return unix.Mount("", "/dev", "", unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NOEXEC, "mode=755,size=1m")
}

// readOnlyHost remounts every mount read-only except the store root, /proc,
// /dev and (when keepTmp) /tmp. Making / read-only must succeed; other
// mounts that refuse are left as they are.
func readOnlyHost(root string, keepTmp bool) error {
	mounts, err := mountPoints()
	if err != nil {
		return err
	}
	for _, m := range mounts {
		switch {
		case under(m.point, root), under(m.point, "/proc"), under(m.point, "/dev"),
			keepTmp && under(m.point, "/tmp"), !keepTmp && m.point == "/tmp":
			continue
		}
		flags := uintptr(unix.MS_REMOUNT | unix.MS_BIND | unix.MS_RDONLY)
		for _, o := range strings.Split(m.opts, ",") {
			switch o {
			case "nosuid":
				flags |= unix.MS_NOSUID
			case "nodev":
				flags |= unix.MS_NODEV
			case "noexec":
				flags |= unix.MS_NOEXEC
			case "noatime":
				flags |= unix.MS_NOATIME
			case "nodiratime":
				flags |= unix.MS_NODIRATIME
			case "relatime":
				flags |= unix.MS_RELATIME
			}
		}
		err := unix.Mount("", m.point, "", flags, "")
		if err != nil && m.point == "/" {
			return fmt.Errorf("read-only /: %w", err)
		}
	}
	return nil
}

type mountPoint struct{ point, opts string }

// mountPoints lists this mount namespace's mounts, parents first.
func mountPoints() ([]mountPoint, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []mountPoint
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 6 {
			continue
		}
		out = append(out, mountPoint{unescapeMount(fs[4]), fs[5]})
	}
	if len(out) == 0 {
		return nil, errors.New("no mounts in /proc/self/mountinfo")
	}
	return out, sc.Err()
}

// unescapeMount decodes mountinfo's octal escapes (\040 for a space, …).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// keptCaps are the capabilities package scripts need as root: owning and
// moding files, account tools, chroot, binding low ports, file capabilities.
var keptCaps = []uint{unix.CAP_CHOWN, unix.CAP_DAC_OVERRIDE, unix.CAP_DAC_READ_SEARCH, unix.CAP_FOWNER,
	unix.CAP_FSETID, unix.CAP_KILL, unix.CAP_SETGID, unix.CAP_SETUID, unix.CAP_NET_BIND_SERVICE,
	unix.CAP_SYS_CHROOT, unix.CAP_AUDIT_WRITE, unix.CAP_SETFCAP}

// dropCapabilities limits the bounding, effective, permitted, inheritable
// and ambient sets to keptCaps and sets no_new_privs.
func dropCapabilities() error {
	keep := map[uint]bool{}
	var mask [2]uint32
	for _, c := range keptCaps {
		keep[c] = true
		mask[c/32] |= 1 << (c % 32)
	}
	for c := uint(0); c <= 63; c++ {
		if keep[c] {
			continue
		}
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(c), 0, 0, 0); err != nil && !errors.Is(err, unix.EINVAL) {
			return fmt.Errorf("dropping capability %d: %w", c, err)
		}
	}
	unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0)
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return fmt.Errorf("capget: %w", err)
	}
	for i := range data {
		data[i].Effective &= mask[i]
		data[i].Permitted &= mask[i]
		data[i].Inheritable = 0
	}
	if err := unix.Capset(&hdr, &data[0]); err != nil {
		return fmt.Errorf("capset: %w", err)
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	return nil
}
