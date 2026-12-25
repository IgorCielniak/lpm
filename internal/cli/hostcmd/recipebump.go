package hostcmd

// lpm recipes bump: point an archive recipe at a new upstream release, after
// checking the download against the recipe's signed checksum list.

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/IgorCielniak/lpm/internal/arch"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/recipe"
	"github.com/IgorCielniak/lpm/internal/ui"
)

var bumpVersionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]*$`)

// keyServer serves OpenPGP keys by fingerprint (VKS); LPM_KEYSERVER overrides it.
var keyServer = func() string {
	if u := os.Getenv("LPM_KEYSERVER"); u != "" {
		return strings.TrimRight(u, "/")
	}
	return "https://keys.openpgp.org"
}()

// recipeBump implements lpm recipes bump NAME [VERSION].
func (a app) recipeBump(args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New("usage: lpm recipes bump NAME [VERSION] [--unverified] [-n]")
	}
	rec, err := a.findRecipe(args[0])
	if err != nil {
		return err
	}
	if rec.Git != "" {
		return fmt.Errorf("%s is a git recipe: lpm upgrade --builds follows its branch", rec.Name)
	}
	if rec.Archive.URL == "" {
		return fmt.Errorf("%s has no source URL to change", rec.Name)
	}
	next := ""
	if len(args) == 2 {
		next = args[1]
	} else {
		v, src, err := a.latestRecipeRelease(rec.Name, rec)
		if err != nil {
			return fmt.Errorf("%s: no release information from %s: %v", rec.Name, src, err)
		}
		if v == "" {
			return fmt.Errorf("%s: no release information (set upstream in the recipe, or give the VERSION)", rec.Name)
		}
		next = v
		ui.Info("%s: %s released %s", rec.Name, src, v)
	}
	if !bumpVersionRE.MatchString(next) {
		return fmt.Errorf("%q is not a version", next)
	}
	rel, _ := rec.SourceVersion() // 2.1.346 of a local build 2.1.346-2
	if next == rec.Version || next == rel {
		ui.Info("%s is already at %s", rec.Name, rec.Version)
		return nil
	}
	if !strings.Contains(rec.Archive.URL, rel) {
		return fmt.Errorf("%s: the source URL does not contain the version %s, so lpm cannot derive the new one: edit %s by hand",
			rec.Name, rec.Version, filepath.Join(rec.Dir, "recipe.toml"))
	}
	newURL, dest := a.bumpTargets(rec, next)
	fmt.Printf("%s %s → %s\n  source  %s\n  saved   %s\n", ui.Bold(rec.Name), rec.Version, ui.Green(next), newURL, dest)
	for _, x := range rec.Arches {
		fmt.Printf("  %-7s %s (checked the same way)\n", x.Name, recipe.SwapVersion(x.URL, rel, next))
	}
	switch {
	case rec.GentooAtom() != "":
		fmt.Printf("  check   SHA512 and size in Gentoo's Manifest for %s\n", rec.GentooAtom())
	case rec.Signature != "":
		fmt.Printf("  check   signature by %s over %s\n", rec.Fingerprint(), cmp.Or(recipe.ReleaseURL(rec.Checksums, next), "the download"))
	case rec.Checksums != "" && func() bool { k, _ := rec.DistroChecksums(); return k != "" }():
		k, id := rec.DistroChecksums()
		fmt.Printf("  check   the hash against %s:%s's list of it (lpm help recipes)\n", k, id)
	case rec.Checksums != "":
		fmt.Printf("  check   unsigned checksum list %s\n", recipe.ReleaseURL(rec.Checksums, next))
	default:
		fmt.Printf("  check   none configured (needs --unverified)\n")
	}
	if a.Dry() {
		return nil
	}
	if _, err := a.applyBump(rec, next); err != nil {
		return err
	}
	ui.Info("build it: sudo lpm build --native recipe:%s", rec.Name)
	return nil
}

// bumpTargets derives the new source URL and the file to save it to: the
// release (the version without a local suffix) is replaced in the source URL
// and in the cache file name.
func (a app) bumpTargets(rec *recipe.Recipe, next string) (newURL, dest string) {
	rel, _ := rec.SourceVersion()
	newURL = recipe.SwapVersion(rec.Archive.URL, rel, next)
	dest = rec.Archive.Cache
	// a recipe from another machine (the laptop's, on the phone) names that
	// machine's source directory (/sources): where it cannot be written, the
	// download goes to lpm's cache instead
	if dest != "" && !dirWritable(filepath.Dir(dest)) {
		dest = ""
	}
	if dest != "" {
		base := filepath.Base(dest)
		nb := strings.ReplaceAll(base, rel, next)
		if nb == base {
			nb = path.Base(newURL)
		}
		return newURL, filepath.Join(filepath.Dir(dest), nb)
	}
	return newURL, filepath.Join(a.Cfg.Paths.Cache, "recipes", rec.Name, path.Base(newURL))
}

// applyBump downloads release next of an archive recipe, verifies it as the
// recipe says and rewrites the recipe (version, source, sha256, cache; the old
// file stays as recipe.toml.prev). It returns what was verified. On failure
// nothing changes and what it downloaded is deleted (a file that was already
// there, as in /sources, stays). next is the upstream release;
// a local suffix of the version (1.6.12-bt) is kept (1.6.13-bt).
func (a app) applyBump(rec *recipe.Recipe, next string) (string, error) {
	rel, local := rec.SourceVersion()
	if !strings.Contains(rec.Archive.URL, rel) {
		return "", fmt.Errorf("%s: the source URL does not contain the version %s", rec.Name, rec.Version)
	}
	// extra archives of the same release (qtsvg and qttools with qtbase) move
	// with it when each has its own checksums
	var moving []recipe.Archive
	for _, x := range rec.Extra {
		if !strings.Contains(x.URL, rel) {
			continue
		}
		if x.Checksums == "" {
			return "", fmt.Errorf("%s: the extra archive %s has the version in its URL too (a release of several archives): give it its checksums as a 4th element ([url, sha256, cache, \"gentoo:…\"]) to move them together, or move them by hand", rec.Name, x.Name)
		}
		moving = append(moving, x)
	}
	// the sources of other architectures are the same release
	for _, x := range rec.Arches {
		if !strings.Contains(x.URL, rel) {
			return "", fmt.Errorf("%s: the source for %s (arch.%s) does not contain the version %s", rec.Name, x.Name, x.Name, rel)
		}
	}
	newURL, dest := a.bumpTargets(rec, next)
	if err := checkWritable(filepath.Join(rec.Dir, "recipe.toml")); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	// downloads to delete on failure: not files that were there before
	var fetched []string
	drop := func() {
		for _, f := range fetched {
			os.Remove(f)
		}
	}
	get := func(u, to string) error {
		_, err := os.Lstat(to)
		had := err == nil
		// an LFS system keeps sources in /sources: a copy there is checked as a download would be
		if local := filepath.Join(lfsSourcesDir(), path.Base(u)); !had && local != to && fileExists(local) {
			if err := copyFile(local, to); err != nil {
				return err
			}
			ui.Info("using %s (not downloaded; checked as a download)", local)
			fetched = append(fetched, to)
			return nil
		}
		if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{u}, to, fetch.Opts{Label: path.Base(u)}); err != nil {
			return err
		}
		if !had {
			fetched = append(fetched, to)
		}
		return nil
	}
	if err := get(newURL, dest); err != nil {
		return "", err
	}
	how, err := a.verifyRelease(rec, next, newURL, dest)
	if err != nil {
		drop()
		return "", fmt.Errorf("%s %s: %w (nothing changed; %s)", rec.Name, next, err, dropped(fetched))
	}
	sum, err := fileHash(dest, sha256.New())
	if err != nil {
		return "", err
	}
	// this machine builds from its own [arch] entry: the default source, saved in
	// lpm's cache only to be checked, is not kept (only its hash is)
	if rec.HostArchive().URL != rec.Archive.URL && strings.HasPrefix(dest, a.Cfg.Paths.Cache+string(filepath.Separator)) {
		os.Remove(dest)
	}
	var extras []recipe.Archive
	for _, x := range moving {
		xu := recipe.SwapVersion(x.URL, rel, next)
		xd := filepath.Join(filepath.Dir(cmp.Or(x.Cache, dest)), recipe.SwapVersion(filepath.Base(cmp.Or(x.Cache, path.Base(x.URL))), rel, next))
		if err := get(xu, xd); err != nil {
			drop()
			return "", fmt.Errorf("%s: %w", x.Name, err)
		}
		xhow, err := a.verifyRelease(&recipe.Recipe{Name: rec.Name + "/" + x.Name, Checksums: x.Checksums}, next, xu, xd)
		if err != nil {
			drop()
			return "", fmt.Errorf("%s %s, extra archive %s: %w (nothing changed; %s)", rec.Name, next, x.Name, err, dropped(fetched))
		}
		xs, err := fileHash(xd, sha256.New())
		if err != nil {
			return "", err
		}
		extras = append(extras, recipe.Archive{Name: x.Name, URL: xu, SHA256: xs, Cache: xd, Checksums: x.Checksums})
		how += "; " + x.Name + ": " + xhow
	}
	var arches []recipe.Archive
	for _, x := range rec.Arches {
		xu := recipe.SwapVersion(x.URL, rel, next)
		xd := filepath.Join(a.Cfg.Paths.Cache, "recipes", rec.Name, x.Name, path.Base(xu))
		if x.Cache != "" {
			xd = filepath.Join(filepath.Dir(x.Cache), recipe.SwapVersion(filepath.Base(x.Cache), rel, next))
		}
		if err := os.MkdirAll(filepath.Dir(xd), 0o755); err != nil {
			drop()
			return "", err
		}
		if err := get(xu, xd); err != nil {
			drop()
			return "", fmt.Errorf("%s (arch.%s): %w", rec.Name, x.Name, err)
		}
		xhow, err := a.verifyRelease(rec, next, xu, xd)
		if err != nil {
			drop()
			return "", fmt.Errorf("%s %s for %s: %w (nothing changed; %s)", rec.Name, next, x.Name, err, dropped(fetched))
		}
		xs, err := fileHash(xd, sha256.New())
		if err != nil {
			return "", err
		}
		na := recipe.Archive{Name: x.Name, URL: xu, SHA256: xs}
		if x.Cache != "" {
			na.Cache = xd
		} else if x.Name != string(arch.Host()) {
			os.Remove(xd) // only its hash is kept: the machine of that architecture downloads it
		}
		arches = append(arches, na)
		how += "; " + x.Name + ": " + xhow
	}
	if err := rec.SetReleaseAll(next+local, newURL, sum, dest, how+" ("+time.Now().Format("2006-01-02")+")", extras, arches); err != nil {
		return "", err
	}
	ui.Info("%s: recipe now builds %s (%s; the old recipe is recipe.toml.prev)", rec.Name, next+local, how)
	return how, nil
}

// dirWritable reports whether files can be created in dir (made if missing).
func dirWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".lpm-write-test-*")
	if err != nil {
		return false
	}
	f.Close()
	os.Remove(f.Name())
	return true
}

// lfsSourcesDir is where an LFS system keeps the sources it was built
// from; LPM_LFS_SOURCES replaces it (tests).
func lfsSourcesDir() string { return cmp.Or(os.Getenv("LPM_LFS_SOURCES"), "/sources") }

// copyFile copies a regular file (mode 0644).
func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := to + ".lpm-tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, to)
}

// dropped says what a failed bump did with the downloads.
func dropped(fetched []string) string {
	switch len(fetched) {
	case 0:
		return "the file was already there and stays"
	case 1:
		return "the download was deleted"
	}
	return "the downloads were deleted"
}

// checkWritable fails early (before downloading) when the recipe cannot be changed.
func checkWritable(p string) error {
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("%s is not writable: run with sudo", p)
		}
		return err
	}
	return f.Close()
}

// verifyRelease checks the downloaded file as the recipe says: a detached
// OpenPGP signature by signing_key (over the checksum list, or over the file),
// and its hash in the checksum list. It returns what was checked.
func (a app) verifyRelease(rec *recipe.Recipe, version, srcURL, file string) (string, error) {
	if rec.Checksums == "" && rec.Signature == "" {
		if a.Opts.Bool("unverified") {
			ui.Warn("%s: the download is not verified (--unverified)", rec.Name)
			return "not verified", nil
		}
		return "", errors.New("the recipe has no checksums or signature to check a new release against " +
			"(add checksums/signature/signing_key to it, or check the download yourself and run again with --unverified)")
	}
	if where, files, ok, err := a.distroFiles(rec, version); ok {
		if err != nil {
			return "", err
		}
		d, err := matchDistFile(files, file)
		if kind, id := rec.DistroChecksums(); err != nil && kind == "fedora" {
			if br, bd := a.fedoraBranchMatch(id, file); bd != nil {
				d, err, where = bd, nil, "Fedora's sources for "+id+" ("+br+")"
			}
		}
		if err != nil {
			fi, _ := os.Stat(file)
			var size int64
			if fi != nil {
				size = fi.Size()
			}
			return "", fmt.Errorf("%s has no file with this hash (and size, %d bytes); it lists %s", where, size, distFileNames(files))
		}
		weak := ""
		if d.Algo == "MD5" {
			weak = " (MD5: a weak hash)"
		}
		return d.Algo + " in " + where + " (as " + d.Name + ")" + weak, nil
	}
	tmp, err := os.MkdirTemp("", "lpm-verify-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	var did []string
	signed := file
	list := ""
	if rec.Checksums != "" {
		list = filepath.Join(tmp, "checksums")
		if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{recipe.ReleaseURL(rec.Checksums, version)}, list, fetch.Opts{Label: "checksums"}); err != nil {
			return "", err
		}
		signed = list
	}
	if rec.Signature != "" {
		sig := filepath.Join(tmp, "signature")
		if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{recipe.ReleaseURL(rec.Signature, version)}, sig, fetch.Opts{Label: "signature"}); err != nil {
			return "", err
		}
		fpr := rec.Fingerprint()
		if err := a.checkSignature(fpr, rec.SigningKeyURL, rec.SignaturePolicy, sig, signed); err != nil {
			return "", err
		}
		did = append(did, "OpenPGP signature by "+fpr)
	}
	if list != "" {
		algo, err := checkListed(list, srcURL, file)
		if err != nil {
			return "", err
		}
		if rec.Signature == "" {
			did = append(did, algo+" from an unsigned checksum list")
		} else {
			did = append(did, algo+" in the signed checksum list")
		}
	}
	return strings.Join(did, ", "), nil
}

// checkSignature runs sqv: the signature over file must be good and made by
// the key with fingerprint fpr. The key comes from the keyserver by that
// fingerprint (cached); a fingerprint is a hash of the key, so a wrong key
// cannot pass.
func (a app) checkSignature(fpr, keyURL, policy, sig, file string) error {
	sqv, err := exec.LookPath("sqv")
	if err != nil {
		return errors.New("checking OpenPGP signatures needs sqv (Sequoia's verifier) on PATH")
	}
	keyring := filepath.Join(a.Cfg.Paths.Data, "keys", fpr+".asc")
	fetchKey := func() error {
		if err := os.MkdirAll(filepath.Dir(keyring), 0o755); err != nil {
			return err
		}
		u := keyServer + "/vks/v1/by-fingerprint/" + url.PathEscape(fpr)
		if keyURL != "" {
			u = keyURL // the project's own copy; the signer must still be fpr
		}
		if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{u}, keyring, fetch.Opts{Label: "key " + fpr[len(fpr)-16:]}); err != nil {
			return fmt.Errorf("fetching key %s from %s: %w", fpr, u, err)
		}
		return nil
	}
	cached := true
	if _, err := os.Stat(keyring); err != nil {
		cached = false
		if err := fetchKey(); err != nil {
			return err
		}
	}
	var env []string
	if policy == "sha1-bindings" {
		// SHA-1 where only second pre-image resistance matters (the key's own
		// binding signatures); signatures over data still need collision resistance
		pf := filepath.Join(filepath.Dir(keyring), "policy-sha1-bindings.toml")
		if err := os.WriteFile(pf, []byte("[hash_algorithms]\nsha1.second_preimage_resistance = \"always\"\n"), 0o644); err != nil {
			return err
		}
		env = append(os.Environ(), "SEQUOIA_CRYPTO_POLICY="+pf)
	}
	verify := func() error {
		cmd := exec.Command(sqv, "--keyring", keyring, sig, file)
		cmd.Env = env // nil: lpm's environment
		out, err := cmd.Output()
		if err != nil {
			msg := ""
			if ee, ok := err.(*exec.ExitError); ok {
				msg = strings.TrimSpace(string(ee.Stderr))
			}
			return fmt.Errorf("the signature does not verify with key %s: %v %s", fpr, err, msg)
		}
		for _, l := range strings.Fields(string(out)) {
			if strings.EqualFold(l, fpr) {
				return nil
			}
		}
		return fmt.Errorf("the signature was made by %s, not by %s", strings.TrimSpace(string(out)), fpr)
	}
	err = verify()
	if err != nil && cached {
		// keys are renewed (a new expiry, new binding signatures), and a key
		// cached from the keyserver may not be the project's: fetch once more
		if ferr := fetchKey(); ferr == nil {
			err = verify()
		}
	}
	return err
}

// checkListed finds the download in a checksum list ("HASH  PATH" lines, as
// sha256sum/sha512sum write them) and compares the hash. Lists that name many
// files of the same name in different directories (Mozilla's: one per
// language) are matched on the longest path suffix of the download URL.
func checkListed(list, srcURL, file string) (string, error) {
	if b, err := os.ReadFile(list); err == nil {
		if t := bytes.TrimSpace(b); len(t) > 0 && (t[0] == '{' || t[0] == '[') {
			return checkJSONListed(t, file)
		}
	}
	u, err := url.Parse(srcURL)
	if err != nil {
		return "", err
	}
	urlPath := u.Path
	f, err := os.Open(list)
	if err != nil {
		return "", err
	}
	defer f.Close()
	want, best := "", -1
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 2 {
			continue
		}
		h, name := strings.ToLower(fs[0]), strings.TrimPrefix(strings.TrimPrefix(fs[len(fs)-1], "*"), "./")
		if _, err := hex.DecodeString(h); err != nil || (len(h) != 64 && len(h) != 128) {
			continue
		}
		if urlPath != "/"+name && !strings.HasSuffix(urlPath, "/"+name) {
			continue
		}
		switch {
		case len(name) > best:
			want, best = h, len(name)
		case len(name) == best && h != want:
			return "", fmt.Errorf("the checksum list names %s twice with different hashes", name)
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if want == "" {
		return "", fmt.Errorf("the checksum list does not name %s", path.Base(urlPath))
	}
	var hs hash.Hash = sha512.New()
	algo := "sha512"
	if len(want) == 64 {
		hs, algo = sha256.New(), "sha256"
	}
	got, err := fileHash(file, hs)
	if err != nil {
		return "", err
	}
	if got != want {
		return "", fmt.Errorf("%s of the download is %s, the checksum list says %s", algo, got, want)
	}
	return algo, nil
}

func fileHash(p string, h hash.Hash) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// gentooRepos serve the Gentoo ebuild repository's files (Manifests), tried in
// order: Gentoo's official mirror on GitHub (plain files, not the rate-limited
// API), then Gentoo's own gitweb, which answers 502 now and then.
// LPM_GENTOO_REPO replaces them (tests).
var gentooRepos = func() []string {
	if u := os.Getenv("LPM_GENTOO_REPO"); u != "" {
		return []string{strings.TrimRight(u, "/")}
	}
	return []string{"https://raw.githubusercontent.com/gentoo/gentoo/master", "https://gitweb.gentoo.org/repo/gentoo.git/plain"}
}()

// gentooManifests caches Manifests for the run (a recipe's is read for its
// release and again to verify the download).
var (
	gentooMu        sync.Mutex
	gentooManifests = map[string][]gentooDist{}
)

// gentooDist is one DIST line of a Gentoo Manifest.
type gentooDist struct {
	Name   string
	Size   int64
	SHA512 string
}

// gentooManifest fetches the Manifest of a Gentoo package (CATEGORY/PACKAGE);
// gitweb answers with short-lived errors now and then, so it is retried.
func (a app) gentooManifest(atom string) ([]gentooDist, error) {
	gentooMu.Lock()
	if d, ok := gentooManifests[atom]; ok {
		gentooMu.Unlock()
		return d, nil
	}
	gentooMu.Unlock()
	var b []byte
	var err error
fetch:
	for i := 0; i < 3; i++ {
		missing := 0 // a package without a Manifest has none on a retry either
		for _, repo := range gentooRepos {
			if b, err = a.Env.Fetch.Get(a.Ctx, repo+"/"+atom+"/Manifest", nil); err == nil {
				break fetch
			} else if errors.Is(err, fetch.ErrNotFound) {
				missing++
			}
		}
		if missing == len(gentooRepos) {
			break
		}
		select {
		case <-a.Ctx.Done():
			return nil, a.Ctx.Err()
		case <-time.After(time.Duration(2+2*i) * time.Second):
		}
	}
	if err != nil {
		return nil, fmt.Errorf("Gentoo's Manifest for %s: %w", atom, err)
	}
	var out []gentooDist
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || f[0] != "DIST" {
			continue
		}
		d := gentooDist{Name: f[1]}
		d.Size, _ = strconv.ParseInt(f[2], 10, 64)
		for i := 3; i+1 < len(f); i += 2 {
			if f[i] == "SHA512" {
				d.SHA512 = strings.ToLower(f[i+1])
			}
		}
		if d.SHA512 != "" {
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("Gentoo's Manifest for %s lists no files", atom)
	}
	gentooMu.Lock()
	gentooManifests[atom] = out
	gentooMu.Unlock()
	return out, nil
}

func fileSizeSHA512(p string) (int64, string, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return 0, "", err
	}
	sum, err := fileHash(p, sha512.New())
	return fi.Size(), sum, err
}

// checkJSONListed checks file against a JSON release manifest (go.dev's
// download list, Claude Code's manifest.json, crates.io's version record,
// ziglang.org's index.json): one of its "sha256"/"checksum"/"sha512"/"shasum"
// values must be the file's hash.
// Manifests name files by platform or kind rather than by name, so the
// hash is what identifies it among the files the (signed) list vouches for.
func checkJSONListed(data []byte, file string) (string, error) {
	var doc any
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", fmt.Errorf("the checksum list is not valid JSON: %w", err)
	}
	var hashes []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				if s, ok := val.(string); ok && (k == "sha256" || k == "sha512" || k == "checksum" || k == "shasum") {
					if _, err := hex.DecodeString(s); err == nil && (len(s) == 64 || len(s) == 128) {
						hashes = append(hashes, strings.ToLower(s))
					}
					continue
				}
				walk(val)
			}
		case []any:
			for _, val := range x {
				walk(val)
			}
		}
	}
	walk(doc)
	if len(hashes) == 0 {
		return "", errors.New("the JSON checksum list has no sha256/sha512/checksum values")
	}
	s256, err := fileHash(file, sha256.New())
	if err != nil {
		return "", err
	}
	s512, err := fileHash(file, sha512.New())
	if err != nil {
		return "", err
	}
	for _, h := range hashes {
		switch h {
		case s256:
			return "sha256", nil
		case s512:
			return "sha512", nil
		}
	}
	return "", fmt.Errorf("the JSON checksum list has no entry with the download's hash (sha256 %s; %d listed)", s256, len(hashes))
}
