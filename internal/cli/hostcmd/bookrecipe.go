package hostcmd

import (
	"crypto/md5"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/blfs"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/recipe"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// recipeFromBook writes a system recipe (target = "system") from a package
// of the LFS or BLFS book (lpm recipes new NAME --from lfs:ID | blfs:ID):
// the book's download checked against its MD5 and looked up by hash in the
// distributions for a stronger check, its patches in the recipe's files/,
// its build steps as `steps` (run as the user) and its install steps as
// `install` (run as root over an overlay of /, so the commands stay as the
// book has them). Tests are left out.
func (a app) recipeFromBook(name, from string, show bool) error {
	kind, id, _ := strings.Cut(from, ":")
	var (
		book  *blfs.Book
		err   error
		title string
	)
	switch kind {
	case "lfs":
		book, err = a.lfsIndex()
		title = "LFS"
	case "blfs":
		book, err = a.blfsIndex()
		title = "BLFS"
	default:
		return fmt.Errorf("--from %q: want lfs:PACKAGE or blfs:PACKAGE", from)
	}
	if err != nil {
		return err
	}
	p := book.Pkgs[id]
	if p == nil {
		return fmt.Errorf("the %s %s book has no package %s (lpm %s list / lpm blfs search)", title, book.Release, id, kind)
	}
	if p.URL == "" || p.Version == "" {
		return fmt.Errorf("the %s book gives no download for %s", title, id)
	}
	dir := filepath.Join(a.recipeRoot(), name)
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("%s exists: lpm recipes show %s", dir, name)
	}
	build, install := p.SplitInstall(kind == "lfs")
	if len(install) == 0 {
		return fmt.Errorf("found no install steps for %s in the %s book: write the recipe by hand", id, title)
	}
	for _, s := range p.After {
		ui.Warn("the book's page %s runs this after building all its packages; add it to build.toml if %s needs it: %.70s",
			p.Group, name, strings.ReplaceAll(s.Cmd, "\n", " "))
	}
	for _, s := range p.Steps {
		if s.Placeholder && !s.Test {
			ui.Warn("a step of the book has text to fill in (look for <…> in build.toml before building): %.60s", strings.ReplaceAll(s.Cmd, "\n", " "))
		}
	}
	// the source: the book's MD5, then the distributions by hash
	base := path.Base(p.URL)
	cacheDir := filepath.Join(a.Cfg.Paths.Cache, "recipes")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	file := filepath.Join(cacheDir, base)
	cacheLine := ""
	// an LFS system keeps the sources it was built from in /sources
	if local := filepath.Join(lfsSourcesDir(), base); p.MD5 != "" {
		if s, err := fileHash(local, md5.New()); err == nil && s == p.MD5 {
			file, cacheLine = local, local
			ui.Info("using %s (the book's MD5)", local)
		}
	}
	if cacheLine == "" {
		opts := fetch.Opts{Label: base}
		if p.MD5 != "" {
			opts.Checksum = "md5:" + p.MD5
		}
		if _, err := a.Env.Fetch.Fetch(a.Ctx, mirrorsOf(p.URL), file, opts); err != nil {
			return err
		}
	}
	sum, err := fileHash(file, sha256.New())
	if err != nil {
		return err
	}
	checksums, upstream := kind+":"+id, kind+":"+id
	verified := "MD5 in the " + title + " " + book.Release + " book (" + id + ") (MD5: a weak hash)"
	if p.MD5 == "" {
		verified = "not verified: the book gives no MD5"
	}
	matches, _ := a.findDistroMatches(lookupNames(name, base), file, base)
	if len(matches) > 0 && !strings.Contains(matches[0].How, "weak hash") {
		checksums, verified = matches[0].Checksums, matches[0].How
	}
	for _, m := range matches {
		ui.Info("%s: %s", m.Checksums, m.How)
	}
	// patches and other downloads the steps use from ../: into files/
	var files []string
	for _, x := range p.Extra {
		files = append(files, path.Base(x))
	}
	rewrite := func(cmds []string) string {
		s := strings.Join(cmds, "\n\n")
		for _, f := range files {
			s = strings.ReplaceAll(s, "../"+f, filepath.Join(dir, "files", f))
		}
		return s
	}
	// a system package's libraries go to /usr/lib: the book leaves the
	// directory to meson and CMake, which may pick lib64
	steps, inst := withLibdir(rewrite(build)), withLibdir(rewrite(install))
	if strings.Contains(steps, "'''") || strings.Contains(inst, "'''") {
		return errors.New("the book's commands contain ''': write the recipe by hand")
	}
	rec := fmt.Sprintf(`# written by lpm recipes new --from %s on %s
# %s from the %s %s book; a system package: lpm sys adopt %s records the installed copy,
# lpm sys install %s installs this version
version = %s
source = %s
sha256 = %s%s
target = "system"
checksums = %s
upstream = %s
verified = %s
notes = %s
`, from, time.Now().Format("2006-01-02"), p.Title, title, book.Release, name, name,
		recipe.Quote(p.Version), recipe.Quote(p.URL), recipe.Quote(sum), cacheKey(cacheLine), recipe.Quote(checksums), recipe.Quote(upstream),
		recipe.Quote(verified+" ("+time.Now().Format("2006-01-02")+")"), recipe.Quote(title+" "+book.Release+": "+p.Title))
	if _, err := recipe.Parse(name, rec); err != nil {
		return fmt.Errorf("the recipe would not parse: %w", err)
	}
	bt := fmt.Sprintf(`# the %s book's steps for %s (tests left out): steps run as you in the source tree,
# install runs as root in a private namespace over an overlay of /, starting where the
# steps ended; what it writes there is the package
steps = '''
%s
'''
install = '''
%s
'''
`, title, p.Title, steps, inst)
	if show {
		fmt.Print(rec + "\n" + bt)
	}
	if a.Dry() {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(dir, "files"), 0o755); err != nil {
		return err
	}
	for _, x := range p.Extra {
		dest := filepath.Join(dir, "files", path.Base(x))
		if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{x}, dest, fetch.Opts{Label: path.Base(x)}); err != nil {
			os.RemoveAll(dir)
			return err
		}
	}
	if len(p.Extra) == 0 {
		os.Remove(filepath.Join(dir, "files"))
	}
	if err := os.WriteFile(filepath.Join(dir, "recipe.toml"), []byte(rec), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "build.toml"), []byte(bt), 0o644); err != nil {
		return err
	}
	if show {
		ui.Info("wrote %s (adopt the installed copy: sudo lpm sys adopt %s; or install it: sudo lpm sys install %s)", dir, name, name)
	} else {
		ui.Info("wrote the recipe %s (%s)", name, verified)
	}
	if recipe.Changed != nil {
		recipe.Changed(dir, name, "new system recipe from the "+title+" "+book.Release+" book, version "+p.Version)
	}
	return nil
}

func cacheKey(p string) string {
	if p == "" {
		return ""
	}
	return "\ncache = " + recipe.Quote(p)
}

// mirrorsOf adds GNU's main site after its mirror redirector (which can send
// a download to a mirror that does not answer).
func mirrorsOf(u string) []string {
	if rest, ok := strings.CutPrefix(u, "https://ftpmirror.gnu.org/"); ok {
		return []string{u, "https://ftp.gnu.org/gnu/" + rest}
	}
	return []string{u}
}
