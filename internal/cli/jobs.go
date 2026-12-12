package cli

import (
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"syscall"

	"github.com/IgorCielniak/lpm/internal/ui"
)

// Builds run side by side (each holds its own lock), and each used to start
// make -jNCPU: two of them ran twice as many compilers as the machine has
// CPUs, and a third build (or the kernel) made it worse. A build now takes
// its share: NCPU divided among the builds running when it starts, itself
// included (lpm build --native, lpm blfs install, lpm kernel install),
// rounded up. LPM_JOBS sets the number outright.

// buildJobs is the number of parallel jobs for a build that holds its lock.
func (a *App) buildJobs() int {
	if n, err := strconv.Atoi(os.Getenv("LPM_JOBS")); err == nil && n > 0 {
		return n
	}
	n := goruntime.NumCPU()
	running := runningBuilds(a.Cfg.Paths.Data)
	j := jobsShare(n, running)
	if j < n {
		ui.Info("%d builds are running: this one uses %d of the %d CPUs (LPM_JOBS sets it)", running, j, n)
	}
	return j
}

// jobsShare divides n CPUs among running builds (rounded up, at least 1).
func jobsShare(n, running int) int {
	if running <= 1 {
		return n
	}
	j := (n + running - 1) / running
	if j < 1 {
		j = 1
	}
	return j
}

// runningBuilds counts the build locks someone holds (this process's own
// included): locks/build-*.lock, locks/blfs-*.lock and the kernel's lock.
func runningBuilds(data string) int {
	var paths []string
	for _, pat := range []string{"locks/build-*.lock", "locks/blfs-*.lock"} {
		m, _ := filepath.Glob(filepath.Join(data, pat))
		paths = append(paths, m...)
	}
	paths = append(paths, filepath.Join(data, "kernel", "lock"))
	n := 0
	for _, p := range paths {
		if lockHeld(p) {
			n++
		}
	}
	return n
}

// lockHeld reports whether someone holds the flock on path (a probe on a
// new open file, so a lock this process holds counts too).
func lockHeld(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if err == nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return false
	}
	return errors.Is(err, syscall.EWOULDBLOCK)
}
