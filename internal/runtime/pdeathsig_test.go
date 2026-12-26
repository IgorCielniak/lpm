package runtime

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The helpers run in copies of the test binary: "middle" stands for an app that
// starts an exported command with a parent-death signal and then ends; "child"
// is lpm, which execs the store program.
func init() {
	switch os.Getenv("LPM_PDEATH_HELPER") {
	case "middle":
		goruntime.LockOSThread() // the signal is tied to the thread that starts the child
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "LPM_PDEATH_HELPER=child")
		cmd.Stdout = os.Stdout
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
		if err := cmd.Start(); err != nil {
			os.Exit(3)
		}
		time.Sleep(1500 * time.Millisecond) // the child has exec'd the program by now
		os.Exit(0)
	case "child":
		// exec from another goroutine, as lpm's may run on any thread
		done := make(chan struct{})
		go func() {
			goruntime.LockOSThread()
			Run(Direct, Spec{Root: os.Getenv("LPM_PDEATH_ROOT"), Argv: []string{"prog"}, Exec: true})
			close(done)
		}()
		<-done
		os.Exit(4)
	}
}

func TestKeepParentDeathSignal(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "usr/bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	// the store program: prints its pid, then waits
	prog := "#!" + sh + "\necho $$\nexec sleep 30\n"
	if err := os.WriteFile(filepath.Join(root, "usr/bin/prog"), []byte(prog), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "LPM_PDEATH_HELPER=middle", "LPM_PDEATH_ROOT="+root)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(out).ReadString('\n')
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		cmd.Wait()
		t.Fatalf("the program did not start: %q", line)
	}
	cmd.Wait() // the "app" has ended
	for i := 0; i < 50; i++ {
		if syscall.Kill(pid, 0) != nil {
			return // gone with its parent
		}
		if data, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); strings.Contains(string(data), ") Z ") {
			return // ended, not reaped yet
		}
		time.Sleep(100 * time.Millisecond)
	}
	syscall.Kill(pid, syscall.SIGKILL)
	t.Fatal("the program outlived the process that started it with a parent-death signal")
}
