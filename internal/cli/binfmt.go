package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/IgorCielniak/lpm/internal/config"
	"github.com/IgorCielniak/lpm/internal/runtime"
)

// BinfmtName is the name lpm answers to as the kernel's binfmt_misc handler
// for x86-64 programs (/usr/local/sbin/lpm-binfmt, a link to lpm): it runs the
// program through box64 (fast) or, for Go programs, which box64 cannot run,
// qemu-user, both from lpm's stores (the system's first, then the user's).
const BinfmtName = "lpm-binfmt"

// emulator is an emulator found in a store: the store's root and the command.
type emulator struct{ root, cmd string }

// findEmulators looks for box64 and qemu-x86_64 in the stores under dirs
// (store roots, in order of preference: the first found of each wins).
func findEmulators(storeDirs []string) (box, qemu *emulator) {
	for _, sd := range storeDirs {
		ents, _ := os.ReadDir(sd)
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		for _, n := range names {
			root := filepath.Join(sd, n, "root")
			for _, c := range []string{"usr/local/bin/box64", "usr/bin/box64"} {
				if box == nil && isExec(filepath.Join(root, c)) {
					box = &emulator{root, filepath.Base(c)}
				}
			}
			for _, c := range []string{"usr/bin/qemu-x86_64-static", "usr/bin/qemu-x86_64"} {
				if qemu == nil && isExec(filepath.Join(root, c)) {
					qemu = &emulator{root, filepath.Base(c)}
				}
			}
		}
	}
	return box, qemu
}

func isExec(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0
}

// binfmtChoice picks the emulator for prog: qemu for Go programs, box64 for
// the rest, each the other's fallback.
func binfmtChoice(prog string, box, qemu *emulator) *emulator {
	if runtime.IsGo(prog) {
		if qemu != nil {
			return qemu
		}
		return box
	}
	if box != nil {
		return box
	}
	return qemu
}

// BinfmtMain runs as the kernel's handler: args are the program's path and
// its arguments (the kernel passes the path in place of argv[0]).
func BinfmtMain(args []string) int {
	if len(args) == 0 {
		fmt.Fprintf(os.Stderr, "%s: the kernel's handler for x86-64 programs (binfmt_misc); usage: %s PROGRAM [ARGS...]\n", BinfmtName, BinfmtName)
		return 2
	}
	dirs := []string{config.SystemPaths().StoresDir()}
	if u := config.DefaultPaths().StoresDir(); u != dirs[0] {
		dirs = append(dirs, u)
	}
	box, qemu := findEmulators(dirs)
	e := binfmtChoice(args[0], box, qemu)
	if e == nil {
		fmt.Fprintf(os.Stderr, "%s: no box64 or qemu-x86_64 in lpm's stores to run %s\n", BinfmtName, args[0])
		return 127
	}
	spec := runtime.Spec{Root: e.root, Argv: append([]string{e.cmd}, args...), Exec: true}
	if e.cmd == "box64" {
		spec.Env = append(runtime.Box64Defaults(), box64LibPath(e.root))
	}
	code, err := runtime.Run(runtime.Direct, spec)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", BinfmtName, err)
		return 126
	}
	return code
}

// box64LibPath adds box64's own x86-64 base libraries (libgcc_s, libstdc++,
// installed beside it in its store's usr/lib/box64-x86_64-linux-gnu, where box64
// looks only at the host's /usr/lib) to the libraries the caller gave it: with
// the program's own libraries preferred (BOX64_PREFER_EMULATED), a loose program
// (the Android SDK's aidl) otherwise finds no x86-64 libgcc_s at all.
func box64LibPath(root string) string {
	dir := filepath.Join(root, "usr", "lib", "box64-x86_64-linux-gnu")
	if v := os.Getenv("BOX64_LD_LIBRARY_PATH"); v != "" {
		return "BOX64_LD_LIBRARY_PATH=" + v + ":" + dir
	}
	return "BOX64_LD_LIBRARY_PATH=" + dir
}
