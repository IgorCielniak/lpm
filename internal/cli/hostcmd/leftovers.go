package hostcmd

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/sysstore"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// inventoryLeftovers reports what no package has yet, besides the book
// packages: software with an install record (Python, Perl), real files in
// /usr/local (not links of /opt builds), and the files of /usr and /etc no
// system package owns, by directory. It returns how many of those things
// there are to do (each record, each directory).
func (a app) inventoryLeftovers(s *sysstore.Store, verbose bool) int {
	todo := 0
	own, err := s.Owners()
	if err != nil {
		fmt.Printf("  (the system packages: %v)\n", err)
		return 1
	}
	// install records whose files no package owns yet (directories are no
	// package's alone: a record's own count with its files)
	byKind := map[string][]string{}
	for _, r := range newSysIndex(s.Root).records() {
		free := 0
		for _, p := range r.paths {
			if own[p] != "" {
				continue
			}
			if fi, err := os.Lstat(filepath.Join(s.Root, p)); err == nil && !fi.IsDir() {
				free++
			}
		}
		if free > 0 {
			byKind[r.kind] = append(byKind[r.kind], r.name)
		}
	}
	for _, k := range []string{"python", "perl"} {
		names := byKind[k]
		if len(names) == 0 {
			continue
		}
		sort.Strings(names)
		todo += len(names)
		what := map[string]string{"python": "Python packages with a RECORD", "perl": "Perl modules with a .packlist"}[k]
		fmt.Printf("  %s %d %s (lpm sys adopt --from records NAME...):\n      %s\n", ui.Mark(false), len(names), what, strings.Join(names, " "))
	}
	// real files in /usr/local: /opt builds link theirs there
	var local []string
	filepath.WalkDir(filepath.Join(s.Root, "usr/local"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(s.Root, p)
		if sp := filepath.Join("/", rel); sysstore.Generated(sp) == nil {
			local = append(local, sp)
		}
		return nil
	})
	if len(local) > 0 {
		todo += len(local)
		fmt.Printf("  %s %s in /usr/local not linked from an /opt build (an install outside lpm made it):\n", ui.Mark(false), ui.NOf(len(local), "real file"))
		for i, l := range local {
			if i == 10 && !verbose {
				fmt.Printf("      … %d more (-v)\n", len(local)-10)
				break
			}
			fmt.Println("      " + l)
		}
	}
	// the rest, by directory
	files, err := s.Unowned([]string{"/usr", "/etc"})
	if err != nil {
		fmt.Printf("  (unowned files: %v)\n", err)
		return todo + 1
	}
	counts := unownedByDir(files)
	if len(files) == 0 {
		fmt.Printf("  %s every file in /usr and /etc is a package's, a trigger's or an /opt build's\n", ui.Mark(true))
		return todo
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	todo += len(keys)
	dirs := fmt.Sprintf("%d directories", len(keys))
	if len(keys) == 1 {
		dirs = "1 directory"
	}
	fmt.Printf("  %s %s in /usr and /etc no package owns yet, in %s (lpm sys unowned DIR lists them):\n",
		ui.Mark(false), ui.NOf(len(files), "file"), dirs)
	for i, k := range keys {
		if i == 12 && !verbose {
			rest := 0
			for _, k := range keys[i:] {
				rest += counts[k]
			}
			fmt.Printf("      %7d  in %d more directories (-v)\n", rest, len(keys)-i)
			break
		}
		fmt.Printf("      %7d  %s\n", counts[k], k)
	}
	return todo
}

// unownedByDir counts files by their directory, three levels deep at most
// (/usr/share/man, /usr/lib/python3.14, /usr/bin).
func unownedByDir(files []string) map[string]int {
	counts := map[string]int{}
	for _, f := range files {
		parts := strings.SplitN(strings.TrimPrefix(f, "/"), "/", 4)
		k := "/" + strings.Join(parts[:min(len(parts)-1, 3)], "/")
		counts[k]++
	}
	return counts
}

func init() {
	cli.RegisterDoctorCheck(cli.DoctorCheck{Name: "sys", Order: 15, Run: func(c *cli.App) {
		if c.Native().LFS {
			app{c}.doctorSys()
		}
	}})
}

// doctorSys is lpm doctor's look at the system packages: how many, the
// triggers (current or not), the machine's own files (changed since
// tracked). Quick: no file of a package is read.
func (a app) doctorSys() {
	s := a.sysStore()
	pkgs, err := s.List()
	if err != nil {
		fmt.Printf("%s system packages: %v\n", ui.Yellow("!"), err)
		return
	}
	fmt.Printf("%s system packages: %d (lpm sys list; lpm inventory: what is not managed yet)\n", ui.Mark(true), len(pkgs))
	bad := []string{}
	for _, st := range s.TriggerStates(findTool) {
		if st.Cmd != "" && (st.State == sysstore.TriggerStale || st.State == sysstore.TriggerMissing && !st.Optional) {
			bad = append(bad, st.Name)
		}
	}
	if len(bad) > 0 {
		fmt.Printf("%s triggers stale or not made: %s (sudo lpm sys triggers --run)\n", ui.Yellow("!"), strings.Join(bad, ", "))
	} else {
		fmt.Printf("%s triggers: what they make is current\n", ui.Mark(true))
	}
	if s.Installed(siteName) {
		probs, err := s.Verify(siteName)
		switch {
		case err != nil:
			fmt.Printf("%s site files: %v\n", ui.Yellow("!"), err)
		case len(probs) > 0:
			fmt.Printf("%s site files: %s changed since tracked (lpm sys site; sudo lpm sys site update)\n", ui.Yellow("!"), ui.NOf(len(probs), "file"))
		default:
			fmt.Printf("%s site files: as tracked\n", ui.Mark(true))
		}
	}
}
