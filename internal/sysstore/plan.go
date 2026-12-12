package sysstore

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Action kinds of a plan.
const (
	Add     = "add"     // nothing there yet
	Replace = "replace" // another file is there: it is backed up and replaced
	Same    = "same"    // the same file is there already
	Keep    = "keep"    // configuration that differs from the package's last version: kept, the new one goes to PATH.lpmnew
	Dir     = "dir"     // a directory that is there
	MkDir   = "mkdir"   // a directory to create
)

// Action is what an install does with one entry.
type Action struct {
	Entry
	Kind    string
	Unowned bool // Replace of a file no package owned (it was installed before lpm, or by hand)
	src     string
}

// Plan is an install or upgrade of one package, computed against the root
// as it is.
type Plan struct {
	Pkg     *Package // the new manifest (Installed is set when it is applied)
	Old     *Package // the version installed now, nil for a new package
	Actions []Action
	// Remove: entries of the old version the new one does not have (files
	// and symlinks; directories go when they are empty)
	Remove []Entry
	// KeptConfig: configuration of the old version the new one drops, kept
	// because it was changed
	KeptConfig []string
	// Uncertain: entries the new version does not have that only an
	// approximate list of the old version (Package.Approximate) says were
	// its. They stay unless RemoveUncertain moves them to Remove (after
	// asking): an imperfect list never deletes anything by itself.
	Uncertain []Entry
	// Generated: files of the build a trigger makes (the MIME database, an
	// icon cache…): left out, the trigger makes them again
	Generated []string
	stage     string
}

// Stage is the staging tree the plan installs from.
func (p *Plan) Stage() string { return p.stage }

// Source is the file in the staging tree an Add or Replace installs.
func (a Action) Source() string { return a.src }

// RemoveUncertain removes the Uncertain entries too.
func (p *Plan) RemoveUncertain() {
	p.Remove = append(p.Remove, p.Uncertain...)
	p.Uncertain = nil
}

// PlanOptions change what an install may do.
type PlanOptions struct {
	// Replace lets the package take over files another package owns
	Replace bool
}

// ConflictError lists the files of other packages an install would overwrite.
type ConflictError struct {
	Name  string
	Files map[string]string // path → owner
}

func (e *ConflictError) Error() string {
	var l []string
	for p, o := range e.Files {
		l = append(l, p+" (owned by "+o+")")
	}
	sort.Strings(l)
	if len(l) > 10 {
		l = append(l[:10], fmt.Sprintf("… and %d more", len(l)-10))
	}
	return fmt.Sprintf("%s would overwrite files of other packages:\n  %s", e.Name, strings.Join(l, "\n  "))
}

// PlanInstall compares the staging tree of pkg (Name, Version, Origin,
// Verified set; Entries are filled from the stage) with the root and the
// installed version, without changing anything.
func (s *Store) PlanInstall(pkg *Package, stage string, opt PlanOptions) (*Plan, error) {
	if !ValidName(pkg.Name) {
		return nil, fmt.Errorf("%q is not a system package name", pkg.Name)
	}
	st, err := s.scan(stage)
	if err != nil {
		return nil, err
	}
	if len(st) == 0 {
		return nil, fmt.Errorf("%s installs nothing", pkg.Name)
	}
	p := &Plan{Pkg: pkg, stage: stage}
	if s.Installed(pkg.Name) {
		if p.Old, err = s.Load(pkg.Name); err != nil {
			return nil, err
		}
		if p.Old.Source == SourceLocal {
			return nil, fmt.Errorf("%s is the machine's own files (lpm sys site), not something to install over", pkg.Name)
		}
	}
	own, err := s.Owners()
	if err != nil {
		return nil, err
	}
	old := map[string]Entry{}
	if p.Old != nil {
		for _, e := range p.Old.Entries {
			old[e.Path] = e
		}
	}
	conflicts := map[string]string{}
	pkg.Entries = nil
	newPaths := map[string]bool{}
	for _, e := range st {
		if e.Type != "d" && Generated(e.Path) != nil {
			p.Generated = append(p.Generated, e.Path)
			continue
		}
		newPaths[e.Path] = true
		pkg.Entries = append(pkg.Entries, e.Entry)
		disk, there, err := s.onDisk(e.Path)
		if err != nil {
			return nil, err
		}
		a := Action{Entry: e.Entry, src: e.src}
		switch {
		case e.Type == "d":
			if there && disk.Type != "d" {
				return nil, fmt.Errorf("%s: the package has a directory where the system has a %s", e.Path, kindName(disk.Type))
			}
			a.Kind = Dir
			if !there {
				a.Kind = MkDir
			}
		case !there:
			a.Kind = Add
		case disk.Type == "d":
			return nil, fmt.Errorf("%s: the package has a %s where the system has a directory", e.Path, kindName(e.Type))
		case same(disk, e.Entry):
			a.Kind = Same
		default:
			a.Kind = Replace
			prev, hadIt := old[e.Path]
			if e.Config && (!hadIt || !same(disk, prev)) {
				a.Kind = Keep // changed since the package installed it, or never the package's
			}
		}
		if e.Type != "d" && there {
			if o := s.other(e.Path); o != "" {
				conflicts[e.Path] = o // never replaced, not even with Replace
			}
		}
		if e.Type != "d" {
			if o, ok := own[e.Path]; ok && o != pkg.Name {
				if !opt.Replace {
					conflicts[e.Path] = o
				}
			} else if !ok && a.Kind == Replace {
				a.Unowned = true
			}
		}
		p.Actions = append(p.Actions, a)
	}
	if len(conflicts) > 0 {
		return nil, &ConflictError{Name: pkg.Name, Files: conflicts}
	}
	if p.Old != nil {
		for _, e := range p.Old.Entries {
			if newPaths[e.Path] || e.Type == "d" {
				continue
			}
			disk, there, err := s.onDisk(e.Path)
			if err != nil {
				return nil, err
			}
			switch {
			case !there:
			case e.Config && !same(disk, e):
				p.KeptConfig = append(p.KeptConfig, e.Path)
			case p.Old.Approximate():
				p.Uncertain = append(p.Uncertain, e)
			default:
				p.Remove = append(p.Remove, e)
			}
		}
	}
	return p, nil
}

// Count returns how many actions of each kind the plan has.
func (p *Plan) Count() map[string]int {
	n := map[string]int{}
	for _, a := range p.Actions {
		n[a.Kind]++
	}
	n["remove"] = len(p.Remove)
	return n
}

// Changes reports whether applying the plan changes anything.
func (p *Plan) Changes() bool {
	for _, a := range p.Actions {
		if a.Kind == Add || a.Kind == Replace || a.Kind == Keep || a.Kind == MkDir {
			return true
		}
	}
	return len(p.Remove) > 0
}

func kindName(t string) string {
	switch t {
	case "d":
		return "directory"
	case "l":
		return "symlink"
	}
	return "file"
}

// shadowing maps a library directory to the one searched before it: an
// LFS system's /etc/ld.so.conf (and PKG_CONFIG_PATH) list /usr/lib64 ahead
// of /usr/lib, where the loader and pkg-config look by default.
var shadowing = map[string]string{"/usr/lib/": "/usr/lib64/"}

// Shadowed lists what the plan installs that an older copy elsewhere would
// hide: /usr/lib/libX.so.1 while /usr/lib64/libX.so.1 stays (the loader
// would go on using that one). A copy the plan removes does not count.
func (s *Store) Shadowed(p *Plan) []Shadow {
	removed := map[string]bool{}
	for _, e := range p.Remove {
		removed[e.Path] = true
	}
	var out []Shadow
	for _, a := range p.Actions {
		if a.Type == "d" {
			continue
		}
		for dir, first := range shadowing {
			rel, ok := strings.CutPrefix(a.Path, dir)
			if !ok {
				continue
			}
			other := first + rel
			if removed[other] {
				continue
			}
			// merged (/usr/lib64 -> lib): the same directory, nothing hides anything
			if a, err1 := filepath.EvalSymlinks(filepath.Join(s.Root, first)); err1 == nil {
				if b, err2 := filepath.EvalSymlinks(filepath.Join(s.Root, dir)); err2 == nil && a == b {
					continue
				}
			}
			if fi, err := os.Lstat(filepath.Join(s.Root, other)); err == nil && !fi.IsDir() {
				out = append(out, Shadow{New: a.Path, Old: other})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].New < out[j].New })
	return out
}

// Shadow is a file an install puts where an older copy searched first
// hides it.
type Shadow struct{ New, Old string }
