package hostcmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/blfs"
	"github.com/IgorCielniak/lpm/internal/cli"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// The LFS book: chapter 8's packages (the base system of a Linux From
// Scratch host), for recipes of system packages that adopt and upgrade it.

func init() {
	cli.Register(&cli.Command{Name: "lfs", Dry: cli.ReadOnly, DrySub: map[string]cli.DryMode{"sync": cli.DryRefused},
		Args: "sync | list | info PKG",
		Help: "The LFS book's base system (chapter 8): the packages a Linux From Scratch host was built from\n\n" +
			"  sync        fetch the single-page book of this system's release (os-release VERSION_ID; the\n" +
			"              plain edition, else the systemd one; --release names another)\n" +
			"  list        its packages and versions, with the system packages lpm has for them\n" +
			"  info PKG    download, MD5, the build and the install steps (tests left out)\n\n" +
			"lpm recipes new NAME --from lfs:PKG writes a system recipe from the book; lpm sys adopt NAME\n" +
			"then records the installed package without changing it, and lpm upgrade keeps it current.",
		Run: func(c *cli.App) error { return cmdLFS(app{c}) }})
}

func (a app) lfsDir() string { return filepath.Join(a.Cfg.Paths.Cache, "lfs") }

// lfsSync fetches the single-page LFS book for this system and indexes it.
func (a app) lfsSync() (*blfs.Book, error) {
	rels := []string{a.Opts.Value("release")}
	if rels[0] == "" {
		v := cli.OSRelease("/")["VERSION_ID"]
		if v == "" {
			return nil, errors.New("no VERSION_ID in /etc/os-release: name the book with --release 13.1")
		}
		rels = []string{v, v + "-systemd"}
	}
	dir := a.lfsDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var lastErr error
	for _, rel := range rels {
		html := filepath.Join(dir, "LFS-BOOK-"+rel+"-NOCHUNKS.html")
		if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{blfs.LFSBookURL(rel)}, html, fetch.Opts{Conditional: true, Label: "LFS " + rel}); err != nil {
			lastErr = err
			continue
		}
		data, err := os.ReadFile(html)
		if err != nil {
			return nil, err
		}
		b, err := blfs.ParseLFS(string(data))
		if err != nil {
			return nil, err
		}
		b.Release = rel
		if err := b.Save(filepath.Join(dir, "index.gob.gz")); err != nil {
			return nil, err
		}
		ui.Info("LFS %s: %d packages (chapter 8)", rel, len(b.Pkgs))
		return b, nil
	}
	return nil, fmt.Errorf("no LFS book for %s: %v (--release names another)", strings.Join(rels, " or "), lastErr)
}

// lfsIndex loads the LFS index (one by an older parser is parsed again from
// the book downloaded with it), fetching the book the first time.
func (a app) lfsIndex() (*blfs.Book, error) {
	idx := filepath.Join(a.lfsDir(), "index.gob.gz")
	b, err := blfs.Load(idx)
	if err != nil {
		if a.Opts.Bool("offline") || a.Cfg.Settings.Offline {
			return nil, errors.New("no LFS book yet and offline (lpm lfs sync)")
		}
		ui.Info("fetching the LFS book (about 2.5 MB, once; lpm lfs sync refreshes it)")
		return a.lfsSync()
	}
	if !b.Stale() {
		return b, nil
	}
	html := filepath.Join(a.lfsDir(), "LFS-BOOK-"+b.Release+"-NOCHUNKS.html")
	data, rerr := os.ReadFile(html)
	if rerr != nil {
		return b, nil
	}
	nb, perr := blfs.ParseLFS(string(data))
	if perr != nil {
		return b, nil
	}
	nb.Release = b.Release
	if serr := nb.Save(idx); serr != nil {
		a.Env.Logf("LFS index: %v", serr)
	}
	return nb, nil
}

func cmdLFS(a app) error {
	pos := a.Opts.Pos
	sub := "list"
	if len(pos) > 0 {
		sub, pos = pos[0], pos[1:]
	}
	switch sub {
	case "sync":
		_, err := a.lfsSync()
		return err
	case "list", "ls":
		b, err := a.lfsIndex()
		if err != nil {
			return err
		}
		ids := make([]string, 0, len(b.Pkgs))
		for id := range b.Pkgs {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		s := a.sysStore()
		w := ui.Table(os.Stdout)
		fmt.Fprintln(w, "PACKAGE\tBOOK\tSYSTEM PACKAGE")
		for _, id := range ids {
			sp := "-"
			if p, err := s.Load(id); err == nil {
				sp = p.Version
				if p.Adopted {
					sp += " (adopted)"
				}
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", id, b.Pkgs[id].Version, sp)
		}
		w.Flush()
		ui.Info("LFS %s: %d packages", b.Release, len(ids))
		return nil
	case "info":
		if len(pos) != 1 {
			return errors.New("usage: lpm lfs info PKG")
		}
		b, err := a.lfsIndex()
		if err != nil {
			return err
		}
		p := b.Pkgs[strings.ToLower(pos[0])]
		if p == nil {
			return fmt.Errorf("the LFS %s book has no package %s (lpm lfs list)", b.Release, pos[0])
		}
		fmt.Printf("%s %s  (LFS %s, %s)\n", ui.Bold(p.ID), p.Version, b.Release, p.Title)
		fmt.Printf("  download   %s\n  MD5        %s\n", p.URL, p.MD5)
		for _, x := range p.Extra {
			fmt.Printf("  patch      %s\n", x)
		}
		build, install := p.SplitInstall(true)
		fmt.Println("  build (as you):")
		for _, s := range build {
			fmt.Println(indent(s))
		}
		fmt.Println("  install (as root, over an overlay of /):")
		for _, s := range install {
			fmt.Println(indent(s))
		}
		return nil
	}
	return fmt.Errorf("unknown subcommand %q (lpm help lfs)", sub)
}
