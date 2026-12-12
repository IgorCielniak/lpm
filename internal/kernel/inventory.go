package kernel

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Paths are the system locations lpm kernel works on (tests use a fake root).
type Paths struct {
	Boot     string // /boot
	Modules  string // /usr/lib/modules
	GrubCfg  string // /boot/grub/grub.cfg
	GrubFile string // /boot/grub/lpm-kernels.cfg
}

// BootFiles are the files of a release in /boot.
func BootFiles(boot, rel string) []string {
	var out []string
	for _, p := range []string{"vmlinuz-", "initrd.img-", "initramfs-", "System.map-", "config-"} {
		out = append(out, filepath.Join(boot, p+rel))
	}
	return out
}

// Installed is a kernel found on the system.
type Installed struct {
	Release   string
	Files     []string // its files in /boot
	Image     bool     // vmlinuz-REL exists
	Modules   string   // its modules directory ("" = none)
	Size      int64    // /boot files and modules
	Running   bool
	Default   bool // GRUB boots it by default
	Managed   bool // lpm built it
	InGrubCfg bool // grub.cfg (the hand-written part) has an entry for it
	// RemoveEntries: lpm kernel remove --entries also removes grub.cfg's entries for it
	RemoveEntries bool
	UsedBy        []string // other GRUB files that boot it (the snapshot menu: snapshots.cfg)
}

// Inventory lists the kernels in boot and modules: a release counts when
// either has it. state, menu (may be nil) and running mark them.
func Inventory(p Paths, st *State, menu *Menu, running, defaultRel string) ([]*Installed, error) {
	byRel := map[string]*Installed{}
	get := func(rel string) *Installed {
		if k := byRel[rel]; k != nil {
			return k
		}
		k := &Installed{Release: rel}
		byRel[rel] = k
		return k
	}
	ents, err := os.ReadDir(p.Boot)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, e := range ents {
		if rel, ok := strings.CutPrefix(e.Name(), "vmlinuz-"); ok && rel != "" && !e.IsDir() {
			get(rel)
		}
	}
	mods, err := os.ReadDir(p.Modules)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, e := range mods {
		if e.IsDir() && relLike(e.Name()) {
			get(e.Name())
		}
	}
	var out []*Installed
	for rel, k := range byRel {
		for _, f := range BootFiles(p.Boot, rel) {
			if fi, err := os.Lstat(f); err == nil {
				k.Files = append(k.Files, f)
				k.Size += fi.Size()
				if strings.HasPrefix(filepath.Base(f), "vmlinuz-") {
					k.Image = true
				}
			}
		}
		if d := filepath.Join(p.Modules, rel); isDir(d) {
			k.Modules = d
			k.Size += dirSize(d)
		}
		k.Running = rel == running
		k.Default = rel == defaultRel
		k.Managed = st != nil && st.Find(rel) != nil
		if menu != nil {
			for _, e := range menu.Find(rel) {
				if e.File == "grub.cfg" {
					k.InGrubCfg = true
				}
			}
		}
		k.UsedBy = otherGrubFiles(p, rel)
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		vi, li := VersionOfRelease(out[i].Release)
		vj, lj := VersionOfRelease(out[j].Release)
		if c := CompareVersions(vi, vj); c != 0 {
			return c > 0
		}
		return li < lj
	})
	return out, nil
}

func relLike(s string) bool { v, _ := VersionOfRelease(s); return v != "" }

func isDir(p string) bool { fi, err := os.Stat(p); return err == nil && fi.IsDir() }

func dirSize(d string) int64 {
	var n int64
	filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			if fi, err := e.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// CheckRemove applies the rules for removing a kernel: never the running
// one or GRUB's default; never one grub.cfg itself has an entry for (the
// entry would boot nothing); one lpm did not build only with force.
func CheckRemove(k *Installed, force bool) error {
	switch {
	case k.Running:
		return fmt.Errorf("%s is the running kernel", k.Release)
	case k.Default:
		return fmt.Errorf("%s is GRUB's default entry (lpm kernel default REL picks another first)", k.Release)
	case len(k.UsedBy) > 0:
		return fmt.Errorf("%s boots %s (a snapshot menu: its snapshots may only have this kernel's modules); keep it until it does not", strings.Join(k.UsedBy, ", "), k.Release)
	case k.InGrubCfg && !k.RemoveEntries:
		return fmt.Errorf("grub.cfg has a menu entry for %s (--entries removes it too, after a backup)", k.Release)
	case !k.Managed && !force:
		return fmt.Errorf("%s was not installed by lpm kernel (--force removes it anyway)", k.Release)
	}
	return nil
}

// CleanCandidates picks the lpm kernels clean removes: for each local version
// all but the newest keep, never the running or default one (those do not
// count toward keep either).
func CleanCandidates(st *State, keep int, running, defaultRel string) []Record {
	st.sort()
	kept := map[string]int{}
	var out []Record
	for _, r := range st.Kernels {
		if r.Release == running || r.Release == defaultRel {
			continue
		}
		if kept[r.LocalVersion] < keep {
			kept[r.LocalVersion]++
			continue
		}
		out = append(out, r)
	}
	return out
}

// otherGrubFiles lists the GRUB files next to grub.cfg, other than grub.cfg
// and lpm's file, with an entry that boots rel (snap's snapshots.cfg).
func otherGrubFiles(p Paths, rel string) []string {
	if p.GrubCfg == "" {
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(p.GrubCfg), "*.cfg"))
	var out []string
	for _, f := range files {
		if f == p.GrubCfg || f == p.GrubFile {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(b), "\n") {
			fl := strings.Fields(l)
			if len(fl) >= 2 && fl[0] == "linux" && strings.TrimPrefix(path.Base(fl[1]), "vmlinuz-") == rel && strings.HasPrefix(path.Base(fl[1]), "vmlinuz-") {
				out = append(out, f)
				break
			}
		}
	}
	return out
}
