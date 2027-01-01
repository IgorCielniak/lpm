package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/config"
)

func jvmStore(t *testing.T, jdks ...string) (*Store, string) {
	t.Helper()
	root := t.TempDir()
	jvm := filepath.Join(root, "usr/lib/jvm")
	for _, j := range jdks {
		if err := os.MkdirAll(filepath.Join(jvm, j, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(jvm, j, "bin/java"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(jvm, 0o755)
	return &Store{Root: root, Src: &config.Source{Name: "arch", Backend: "pacman"}, Env: &backend.Env{}}, jvm
}

func target(t *testing.T, link string) string {
	t.Helper()
	got, err := os.Readlink(link)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// Arch's package leaves default -> /dev/null for archlinux-java: it is set to the JVM
func TestJavaDefaultFromDevNull(t *testing.T) {
	s, jvm := jvmStore(t, "java-17-openjdk")
	os.Symlink("/dev/null", filepath.Join(jvm, "default"))
	os.Symlink("/dev/null", filepath.Join(jvm, "default-runtime"))
	s.javaDefault()
	for _, n := range []string{"default", "default-runtime"} {
		if got := target(t, filepath.Join(jvm, n)); got != "java-17-openjdk" {
			t.Errorf("%s -> %q", n, got)
		}
	}
	// and /usr/bin/java, the package's link through default-runtime, now leads to a file
	if fi, err := os.Stat(filepath.Join(jvm, "default-runtime/bin/java")); err != nil || fi.IsDir() {
		t.Errorf("java through default-runtime: %v", err)
	}
}

// the newest major version wins; missing links are made
func TestJavaDefaultNewest(t *testing.T) {
	s, jvm := jvmStore(t, "java-17-openjdk", "java-21-openjdk", "java-8-openjdk")
	s.javaDefault()
	if got := target(t, filepath.Join(jvm, "default")); got != "java-21-openjdk" {
		t.Errorf("default -> %q", got)
	}
}

// a default that already leads to a JVM (a script ran, or the user chose) stays
func TestJavaDefaultKept(t *testing.T) {
	s, jvm := jvmStore(t, "java-17-openjdk", "java-21-openjdk")
	os.Symlink("java-17-openjdk", filepath.Join(jvm, "default"))
	os.Symlink("/usr/lib/jvm/java-17-openjdk", filepath.Join(jvm, "default-runtime"))
	s.javaDefault()
	if got := target(t, filepath.Join(jvm, "default")); got != "java-17-openjdk" {
		t.Errorf("default changed to %q", got)
	}
	if got := target(t, filepath.Join(jvm, "default-runtime")); got != "/usr/lib/jvm/java-17-openjdk" {
		t.Errorf("default-runtime changed to %q", got)
	}
}

// no JVM, or a real directory named default: nothing is touched
func TestJavaDefaultNothing(t *testing.T) {
	s, jvm := jvmStore(t)
	s.javaDefault()
	if _, err := os.Lstat(filepath.Join(jvm, "default")); !os.IsNotExist(err) {
		t.Errorf("a default without a JVM: %v", err)
	}
	s, jvm = jvmStore(t, "java-17-openjdk")
	os.MkdirAll(filepath.Join(jvm, "default"), 0o755)
	s.javaDefault()
	if fi, err := os.Lstat(filepath.Join(jvm, "default")); err != nil || !fi.IsDir() {
		t.Errorf("the directory default was replaced: %v", err)
	}
}
