package db

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLock(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "lock")
	a, err := TryAcquire(p, "first")
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
	}
	if h := Holder(p); !strings.HasSuffix(h, " first") {
		t.Fatalf("holder %q", h)
	}
	// held: TryAcquire fails at once naming the holder; Wait times out
	if _, err := TryAcquire(p, "second"); !errors.Is(err, ErrLocked) || !strings.Contains(err.Error(), "first") {
		t.Fatalf("TryAcquire while held: %v", err)
	}
	told := ""
	if _, err := Wait(context.Background(), p, "second", 300*time.Millisecond, func(h string) { told = h }); err == nil {
		t.Fatal("Wait got a held lock")
	}
	if !strings.Contains(told, "first") {
		t.Fatalf("waiting callback got %q", told)
	}
	// cancelled while waiting
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := Wait(ctx, p, "second", 0, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Wait with a cancelled context: %v", err)
	}
	// released while waiting: the waiter gets it
	go func() { time.Sleep(200 * time.Millisecond); a.Release() }()
	b, err := Wait(context.Background(), p, "second", 10*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	if h := Holder(p); !strings.HasSuffix(h, " second") {
		t.Fatalf("holder %q", h)
	}
	b.Release()
	b.Release() // twice is harmless

	// an existing lock file others can open is made private
	q := filepath.Join(dir, "open")
	os.WriteFile(q, nil, 0o666)
	os.Chmod(q, 0o666)
	l, err := TryAcquire(q, "x")
	if err != nil {
		t.Fatal(err)
	}
	l.Release()
	if fi, _ := os.Stat(q); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v after taking it, want 0600", fi.Mode().Perm())
	}
	// a symlink is not followed
	os.Symlink(filepath.Join(dir, "elsewhere"), filepath.Join(dir, "link"))
	if _, err := TryAcquire(filepath.Join(dir, "link"), "x"); err == nil {
		t.Fatal("took a lock through a symlink")
	}
	if _, err := os.Stat(filepath.Join(dir, "elsewhere")); err == nil {
		t.Fatal("created the symlink's target")
	}
}
