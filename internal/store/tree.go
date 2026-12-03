package store

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/IgorCielniak/getod/internal/archive"
	"github.com/IgorCielniak/getod/internal/pkg"
)

// BuildSection marks packages getod built from source (not from a repository).
const BuildSection = "getod-build"

// IsBuilt reports whether an installed package was built from source.
func (i *Installed) IsBuilt() bool { return i.Pkg.Section == BuildSection }

// InstallTree moves a staged install tree (DESTDIR) into the store and
// records it as package p, replacing an earlier build of the same name.
func (s *Store) InstallTree(stage string, p *pkg.Package) (*Installed, error) {
	var inst *Installed
	err := s.transaction("build", &Plan{Install: []*pkg.Package{p}}, func() error {
		var err error
		inst, err = s.installTreeTx(stage, p)
		return err
	})
	return inst, err
}

func (s *Store) installTreeTx(stage string, p *pkg.Package) (*Installed, error) {
	if err := s.LoadDetails(); err != nil {
		return nil, err
	}
	p.Section = BuildSection
	p.Source = s.Src.Name
	old := s.State.Packages[p.Name]
	inst := &Installed{Pkg: p, Explicit: true, Time: time.Now()}
	owners := s.owners()
	newSet := map[string]bool{}
	err := filepath.WalkDir(stage, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(stage, path)
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if err := os.MkdirAll(s.Root, 0o755); err != nil {
			return err
		}
		dst, err := archive.Resolve(s.Root, rel)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if fi, err := os.Stat(dst); err != nil || !fi.IsDir() {
				if err := os.MkdirAll(dst, info.Mode().Perm()|0o700); err != nil {
					return err
				}
			}
			inst.Dirs = append(inst.Dirs, rel)
			return nil
		case info.Mode()&os.ModeSymlink != 0:
			t, err := os.Readlink(path)
			if err != nil {
				return err
			}
			os.Remove(dst)
			if err := os.Symlink(t, dst); err != nil {
				return err
			}
		default:
			os.Remove(dst)
			if err := os.Rename(path, dst); err != nil {
				return fmt.Errorf("installing %s: %w", rel, err)
			}
		}
		inst.Files = append(inst.Files, rel)
		newSet[rel] = true
		if o := owners[rel]; o != "" && o != p.Name {
			if oi := s.State.Packages[o]; oi != nil {
				oi.Files = without(oi.Files, rel)
			}
		}
		return nil
	})
	if err != nil {
		s.Save()
		return nil, err
	}
	if old != nil {
		for _, f := range old.Files {
			if !newSet[f] && owners[f] == p.Name {
				s.removePath(f)
			}
		}
		s.pruneDirs(old.Dirs, p.Name, inst.Dirs)
	}
	s.State.Packages[p.Name] = inst
	s.localLibPath()
	s.triggers()
	s.State.Generation++
	if err := s.Save(); err != nil {
		return nil, err
	}
	return inst, s.snapshot()
}

// localLibPath makes the dynamic loader search /usr/local (where source
// builds install); some distributions (Fedora) leave it out.
func (s *Store) localLibPath() {
	conf := filepath.Join(s.Root, "etc/ld.so.conf.d/getod-local.conf")
	os.Rename(filepath.Join(s.Root, "etc/ld.so.conf.d/lpm-local.conf"), conf) // written before the rename
	if _, err := os.Stat(conf); err == nil {
		return
	}
	os.MkdirAll(filepath.Dir(conf), 0o755)
	os.WriteFile(conf, []byte("/usr/local/lib\n/usr/local/lib64\n"), 0o644)
	// glibc stores read ld.so.conf.d only through an include line
	main := filepath.Join(s.Root, "etc/ld.so.conf")
	if b, err := os.ReadFile(main); err != nil || !strings.Contains(string(b), "ld.so.conf.d") {
		f, err := os.OpenFile(main, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err == nil {
			f.WriteString("include /etc/ld.so.conf.d/*.conf\n")
			f.Close()
		}
	}
}
