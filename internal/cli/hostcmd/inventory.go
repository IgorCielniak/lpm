package hostcmd

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/blfs"
	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/sysstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	cli.RegisterInventory(cli.InventorySection{Name: "/opt (lpm opt)", Order: 10, Run: func(c *cli.App) (int, int, error) { return app{c}.inventoryOpt() }})
	cli.RegisterInventory(cli.InventorySection{Name: "/usr, /etc, /var (lpm sys)", Order: 30, Run: func(c *cli.App) (int, int, error) { return app{c}.inventorySys() }})
}

// bookPresent finds the first program or library of a book package in the
// system directories (not one linked from /opt or /usr/local, nor one
// owned says a system package has: the LFS book's systemd page lists
// udevadm, which here is eudev's).
func bookPresent(p *blfs.Package, root string, owned map[string]string) string {
	look := func(dirs []string, name string) string {
		for _, d := range dirs {
			full := filepath.Join(root, d, name)
			fi, err := os.Lstat(full)
			if err != nil || fi.IsDir() {
				continue
			}
			if t, err := filepath.EvalSymlinks(full); err == nil && (strings.HasPrefix(t, "/opt/") || strings.HasPrefix(t, "/usr/local/")) {
				continue
			}
			if owned[filepath.Join(d, name)] != "" {
				continue
			}
			return filepath.Join(d, name)
		}
		return ""
	}
	for _, pr := range p.Programs {
		if hit := look([]string{"/usr/bin", "/usr/sbin", "/usr/libexec"}, pr); hit != "" {
			return hit
		}
	}
	for _, l := range p.Libraries {
		if hit := look(uniqueDirs(root, []string{"/usr/lib", "/usr/lib64"}), l); hit != "" { // /usr/lib64 -> lib: once
			return hit
		}
	}
	return ""
}

func (a app) inventoryOpt() (managed, unmanaged int, err error) {
	// /opt
	l := a.OptLayout()
	pkgs, err := l.List()
	if err != nil && !os.IsNotExist(err) {
		return 0, 0, err
	}
	builds := map[string]optBuild{}
	for _, b := range optBuilds(l) {
		builds[b.Name] = b
	}
	var recorded, bare []string
	scripts := 0
	byKind := map[string]int{}
	for _, p := range pkgs {
		switch {
		case p.Script:
			scripts++
		case !p.Managed:
		case builds[p.Name].Origin != "":
			recorded = append(recorded, p.Name)
			kind, _, _ := strings.Cut(builds[p.Name].Origin, ":")
			byKind[kind]++
		case p.Name == "lpm":
			recorded = append(recorded, p.Name) // lpm itself: lpm self-update, or installed by hand
			byKind["lpm itself"]++
		default:
			bare = append(bare, p.Name)
		}
	}
	var kinds []string
	for k, n := range byKind {
		kinds = append(kinds, fmt.Sprintf("%s %d", k, n))
	}
	sort.Strings(kinds)
	fmt.Printf("  %s %d builds with a record (%s): lpm upgrade keeps them current\n", ui.Mark(true), len(recorded), strings.Join(kinds, ", "))
	fmt.Printf("  %s %d script packages (/opt/scripts)\n", ui.Mark(true), scripts)
	managed += len(recorded) + scripts
	if len(bare) > 0 {
		unmanaged += len(bare)
		fmt.Printf("  %s %d builds without a record (made before lpm recorded builds; nothing upgrades them):\n", ui.Mark(false), len(bare))
		for _, n := range bare {
			cur := ""
			for _, p := range pkgs {
				if p.Name == n {
					cur = p.Current
				}
			}
			state := "no recipe"
			if r, ok := forge.Parse("recipe:" + n); ok {
				if rec, err := a.findRecipe(r.Repo); err == nil {
					state = "recipe " + rec.Version
					if rec.Version == cur {
						state += ", the same version"
					}
				}
			}
			fmt.Printf("      %-22s %-18s %s\n", n, cur, ui.Dim(state))
		}
	}

	return managed, unmanaged, nil
}

func (a app) inventorySys() (managed, unmanaged int, err error) {
	verbose := a.Opts.Bool("v", "verbose")
	// /usr
	s := a.sysStore()
	sp, err := s.List()
	if err != nil {
		return 0, 0, err
	}
	owned, err := s.Owners()
	if err != nil {
		return 0, 0, err
	}
	have := map[string]bool{}
	var names []string
	for _, p := range sp {
		have[p.Name] = true
		names = append(names, p.Name+" "+p.Version)
	}
	managed += len(sp)
	fmt.Printf("  %s %d system packages: %s\n", ui.Mark(true), len(sp), strings.Join(names, ", "))
	seen := map[string]bool{}
	// the same software in both books (Python in LFS, python3 in BLFS) is
	// one package: adopted from either, or found once
	seenKey := map[string]bool{}
	report := func(kind string, b *blfs.Book, err error, how string) {
		if err != nil {
			fmt.Printf("  (the %s book: %v)\n", kind, err)
			return
		}
		for id, p := range b.Pkgs {
			if have[id] {
				seenKey[softwareKey(p)] = true
			}
		}
		var found, unknown, lines []string
		ids := make([]string, 0, len(b.Pkgs))
		for id := range b.Pkgs {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			p := b.Pkgs[id]
			if have[id] || seen[id] || seenKey[softwareKey(p)] || len(p.Parts) > 0 { // a page of several packages: its parts count
				continue
			}
			if len(p.Programs) == 0 && len(p.Libraries) == 0 {
				if kind == "LFS" {
					unknown = append(unknown, id)
				}
				continue
			}
			if hit := bookPresent(p, s.Root, owned); hit != "" {
				seen[id], seenKey[softwareKey(p)] = true, true
				found = append(found, sysNameFor(id))
				lines = append(lines, fmt.Sprintf("      %-26s %-12s %s", id, cmp.Or(p.Version, "-"), ui.Dim(hit)))
			}
		}
		if len(found) > 0 {
			unmanaged += len(found)
			fmt.Printf("  %s %d %s packages in /usr that are not system packages yet (%s)", ui.Mark(false), len(found), kind, how)
			if verbose {
				fmt.Printf(":\n      %-26s %-12s %s\n%s\n", "PACKAGE", "BOOK VERSION", "FOUND", strings.Join(lines, "\n"))
			} else {
				fmt.Printf(":\n      %s\n", strings.Join(found, " "))
			}
		}
		if len(unknown) > 0 {
			fmt.Printf("  ? %d %s packages list no programs or libraries to find them by: %s\n", len(unknown), kind, strings.Join(unknown, " "))
		}
	}
	lb, lerr := a.lfsIndex()
	report("LFS", lb, lerr, "lpm recipes new NAME --from lfs:NAME, then lpm sys adopt NAME")
	bb, berr := a.blfsIndex()
	report("BLFS", bb, berr, "lpm recipes new NAME --from blfs:NAME, then lpm sys adopt NAME; the installed version may be newer than the book's")
	made, bad := 0, 0
	for _, st := range s.TriggerStates(findTool) {
		made += st.Outputs
		if st.Cmd != "" && (st.State == sysstore.TriggerStale || st.State == sysstore.TriggerMissing && !st.Optional) {
			bad++
		}
	}
	if bad > 0 {
		unmanaged += bad
		fmt.Printf("  %s %d files made by triggers from every package's files; %s stale or not made (lpm sys triggers)\n", ui.Mark(false), made, ui.NOf(bad, "trigger"))
	} else {
		fmt.Printf("  %s %d files made by triggers from every package's files, all current (lpm sys triggers)\n", ui.Mark(true), made)
	}
	unmanaged += a.inventoryLeftovers(s, verbose)

	return managed, unmanaged, nil
}
