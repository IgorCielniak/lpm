package sysstore

import (
	"strings"
	"testing"
)

// TestAdoptAgainOnlyAdopted: adopting again needs AdoptAgain, and never
// adopts over a package lpm installed.
func TestAdoptAgainOnlyAdopted(t *testing.T) {
	s := newRoot(t)
	p, err := s.PlanInstall(&Package{Name: "built", Version: "1"}, stage(t, map[string]string{"usr/bin/built": "b"}), PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(p); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AdoptPaths(&Package{Name: "built", Version: "1", Source: SourceBook}, []string{"/usr/bin/built"}); err == nil || !strings.Contains(err.Error(), "a system package already") {
		t.Errorf("adopted over an installed package without AdoptAgain: %v", err)
	}
	s.AdoptAgain = true
	if _, _, err := s.AdoptPaths(&Package{Name: "built", Version: "1", Source: SourceBook}, []string{"/usr/bin/built"}); err == nil || !strings.Contains(err.Error(), "installed by lpm") {
		t.Errorf("adopted again over a package lpm installed: %v", err)
	}
}
