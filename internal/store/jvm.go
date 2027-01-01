package store

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
)

// javaDefault does what Arch's archlinux-java does from the JVM packages' install
// scripts: /usr/bin/java and the rest link to /usr/lib/jvm/default(-runtime)/bin,
// and the package leaves those two pointing at /dev/null until a script sets them.
// Where the scripts cannot run (no bwrap or proot: a Nuavra check, a container)
// java was a dangling link. A default that leads to a JVM already is left alone.
func (s *Store) javaDefault() {
	jvm := filepath.Join(s.Root, "usr/lib/jvm")
	best := newestJVM(jvm)
	if best == "" {
		return
	}
	for _, name := range []string{"default", "default-runtime"} {
		link := filepath.Join(jvm, name)
		fi, err := os.Lstat(link)
		if err != nil && !os.IsNotExist(err) || err == nil && fi.Mode()&os.ModeSymlink == 0 {
			continue // a real directory, or something else that isn't ours to change
		}
		if err == nil && s.leadsToJVM(jvm, link) {
			continue
		}
		os.Remove(link)
		if err := os.Symlink(best, link); err != nil {
			s.Env.Logf("%s: cannot set usr/lib/jvm/%s: %v", s.Src.Name, name, err)
			continue
		}
		s.Env.Logf("%s: usr/lib/jvm/%s -> %s (as archlinux-java would)", s.Src.Name, name, best)
	}
}

// leadsToJVM: the link, read inside the store, names a directory with bin/java.
func (s *Store) leadsToJVM(jvm, link string) bool {
	t, err := os.Readlink(link)
	if err != nil {
		return false
	}
	if filepath.IsAbs(t) {
		t = filepath.Join(s.Root, t)
	} else {
		t = filepath.Join(jvm, t)
	}
	fi, err := os.Stat(filepath.Join(t, "bin/java"))
	return err == nil && !fi.IsDir()
}

var jvmVersion = regexp.MustCompile(`^java-(\d+)-`)

// newestJVM is the name of the JVM directory with the highest major version
// (java-21-openjdk before java-17-openjdk), "" when there is none with bin/java.
func newestJVM(jvm string) string {
	entries, err := os.ReadDir(jvm)
	if err != nil {
		return ""
	}
	best, bestV := "", -1
	for _, e := range entries {
		m := jvmVersion.FindStringSubmatch(e.Name())
		if m == nil || !e.IsDir() {
			continue
		}
		if fi, err := os.Stat(filepath.Join(jvm, e.Name(), "bin/java")); err != nil || fi.IsDir() {
			continue
		}
		if v, _ := strconv.Atoi(m[1]); v > bestV || v == bestV && e.Name() < best {
			best, bestV = e.Name(), v
		}
	}
	return best
}
