package sysstore

import (
	"os"
	"strings"
	"testing"
)

// TestTrack: the machine's own files as the local package site: tracked
// as they are (a directory: its files), secrets flagged, a package's file
// or a trigger's skipped; tracked again after a change (accepted); the
// change undone; forgotten without touching the files; never removed or
// installed over like software.
func TestTrack(t *testing.T) {
	s := newRoot(t)
	install(t, s, "pkg", "1", map[string]string{"etc/pkg.conf": "p"}, PlanOptions{})
	os.MkdirAll(s.real("/etc/dinit.d"), 0o755)
	for p, c := range map[string]string{"/etc/fstab": "f", "/etc/shadow": "s", "/etc/dinit.d/a": "a", "/etc/dinit.d/b": "b", "/etc/ld.so.cache": "c"} {
		os.WriteFile(s.real(p), []byte(c), 0o644)
	}
	secret := func(p string) bool { return p == "/etc/shadow" }
	before := snapshotTree(t, s)
	rep, _, err := s.Track("site", []string{"/etc/fstab", "/etc/shadow", "/etc/dinit.d", "/etc/pkg.conf", "/etc/ld.so.cache", "/etc/nosuch"}, secret, true)
	if err != nil {
		t.Fatal(err)
	}
	if s.Installed("site") || len(rep.Added) != 4 {
		t.Fatalf("dry run: %+v installed=%v", rep, s.Installed("site"))
	}
	rep, _, err = s.Track("site", []string{"/etc/fstab", "/etc/shadow", "/etc/dinit.d", "/etc/pkg.conf", "/etc/ld.so.cache", "/etc/nosuch"}, secret, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rep.Added, " ") != "/etc/fstab /etc/shadow /etc/dinit.d/a /etc/dinit.d/b" || strings.Join(rep.Secret, " ") != "/etc/shadow" ||
		strings.Join(rep.Owned, " ") != "/etc/pkg.conf (pkg)" || strings.Join(rep.Generated, " ") != "/etc/ld.so.cache" ||
		strings.Join(rep.Missing, " ") != "/etc/nosuch" {
		t.Errorf("report: %+v", rep)
	}
	p, _ := s.Load("site")
	if p.Source != SourceLocal || len(p.Entries) != 4 {
		t.Fatalf("site: %+v", p)
	}
	for _, e := range p.Entries {
		if e.Secret != (e.Path == "/etc/shadow") || !e.Config {
			t.Errorf("entry %+v", e)
		}
	}
	if d := diffTrees(before, snapshotTree(t, s)); len(d) > 0 {
		t.Errorf("tracking changed the disk: %v", d)
	}
	// a change: reported, then accepted
	os.WriteFile(s.real("/etc/fstab"), []byte("f2"), 0o644)
	if probs, _ := s.Verify("site"); len(probs) != 1 || probs[0].Path != "/etc/fstab" {
		t.Errorf("verify: %+v", probs)
	}
	rep, tx2, err := s.Track("site", []string{"/etc/fstab", "/etc/dinit.d/a"}, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rep.Updated, " ") != "/etc/fstab" || strings.Join(rep.Same, " ") != "/etc/dinit.d/a" {
		t.Errorf("again: %+v", rep)
	}
	if probs, _ := s.Verify("site"); len(probs) != 0 {
		t.Errorf("accepted, still: %+v", probs)
	}
	if _, err := s.Undo(tx2.ID, false); err != nil {
		t.Fatal(err)
	}
	if probs, _ := s.Verify("site"); len(probs) != 1 {
		t.Errorf("undone: the old record should be back: %+v", probs)
	}
	if read(t, s, "/etc/fstab") != "f2" {
		t.Error("undo changed the file")
	}
	// the machine's own scripts in /opt/scripts are site files too; /opt's builds are not
	os.MkdirAll(s.real("/opt/scripts/tool/bin"), 0o755)
	os.MkdirAll(s.real("/opt/app/1/bin"), 0o755)
	os.WriteFile(s.real("/opt/scripts/tool/bin/tool"), []byte("#!/bin/sh\n"), 0o755)
	os.WriteFile(s.real("/opt/app/1/bin/app"), []byte("x"), 0o755)
	rep, tx3, err := s.Track("site", []string{"/opt/scripts/tool"}, nil, false)
	if err != nil || strings.Join(rep.Added, " ") != "/opt/scripts/tool/bin/tool" {
		t.Errorf("/opt/scripts: %+v %v", rep, err)
	}
	if _, _, err := s.Track("site", []string{"/opt/app/1/bin/app"}, nil, false); err == nil || !strings.Contains(err.Error(), "/opt/scripts") {
		t.Errorf("/opt/app tracked: %v", err)
	}
	if probs, _ := s.Verify("site"); len(probs) != 1 {
		t.Errorf("with /opt/scripts: %+v", probs)
	}
	if _, err := s.Undo(tx3.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PlanRemove("site"); err == nil || !strings.Contains(err.Error(), "not removed") {
		t.Errorf("remove: %v", err)
	}
	if _, err := s.PlanInstall(&Package{Name: "site", Version: "1"}, stage(t, map[string]string{"etc/x": "x"}), PlanOptions{}); err == nil {
		t.Error("installed over the site files")
	}
	if _, _, err := s.Track("pkg", []string{"/etc/fstab"}, nil, false); err == nil {
		t.Error("a package of software took local files")
	}
	gone, _, err := s.Untrack("site", []string{"/etc/dinit.d"})
	if err != nil || strings.Join(gone, " ") != "/etc/dinit.d/a /etc/dinit.d/b" {
		t.Errorf("untrack: %v %v", gone, err)
	}
	if read(t, s, "/etc/dinit.d/a") != "a" {
		t.Error("forgetting removed the file")
	}
	if _, _, err := s.Untrack("site", []string{"/etc/fstab", "/etc/shadow"}); err != nil || s.Installed("site") {
		t.Errorf("the last ones: %v, installed=%v", err, s.Installed("site"))
	}
}
