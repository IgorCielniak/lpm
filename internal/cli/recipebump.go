package cli

// lpm recipes bump: point an archive recipe at a new upstream release, after
// checking the download against the recipe's signed checksum list.

import (
	"bufio"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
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
	"strings"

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
func (a *App) recipeBump(args []string) error {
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
	if next == rec.Version {
		ui.Info("%s is already at %s", rec.Name, next)
		return nil
	}
	if !strings.Contains(rec.Archive.URL, rec.Version) {
		return fmt.Errorf("%s: the source URL does not contain the version %s, so lpm cannot derive the new one: edit %s by hand",
			rec.Name, rec.Version, filepath.Join(rec.Dir, "recipe.toml"))
	}
	newURL, dest := a.bumpTargets(rec, next)
	fmt.Printf("%s %s → %s\n  source  %s\n  saved   %s\n", ui.Bold(rec.Name), rec.Version, ui.Green(next), newURL, dest)
	switch {
	case rec.Signature != "":
		fmt.Printf("  check   signature by %s over %s\n", rec.Fingerprint(), firstNonEmpty(recipe.ReleaseURL(rec.Checksums, next), "the download"))
	case rec.Checksums != "":
		fmt.Printf("  check   unsigned checksum list %s\n", recipe.ReleaseURL(rec.Checksums, next))
	default:
		fmt.Printf("  check   none configured (needs --unverified)\n")
	}
	if a.Opts.Bool("dry-run", "n") {
		return nil
	}
	if _, err := a.applyBump(rec, next); err != nil {
		return err
	}
	ui.Info("build it: sudo lpm build --native recipe:%s", rec.Name)
	return nil
}

// bumpTargets derives the new source URL and the file to save it to: the
// version is replaced in the source URL and in the cache file name.
func (a *App) bumpTargets(rec *recipe.Recipe, next string) (newURL, dest string) {
	newURL = strings.ReplaceAll(rec.Archive.URL, rec.Version, next)
	dest = rec.Archive.Cache
	if dest != "" {
		base := filepath.Base(dest)
		nb := strings.ReplaceAll(base, rec.Version, next)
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
// nothing changes and the download is deleted.
func (a *App) applyBump(rec *recipe.Recipe, next string) (string, error) {
	if !strings.Contains(rec.Archive.URL, rec.Version) {
		return "", fmt.Errorf("%s: the source URL does not contain the version %s", rec.Name, rec.Version)
	}
	newURL, dest := a.bumpTargets(rec, next)
	if err := checkWritable(filepath.Join(rec.Dir, "recipe.toml")); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{newURL}, dest, fetch.Opts{Label: path.Base(newURL)}); err != nil {
		return "", err
	}
	how, err := a.verifyRelease(rec, next, newURL, dest)
	if err != nil {
		os.Remove(dest)
		return "", fmt.Errorf("%s %s: %w (nothing changed; the download was deleted)", rec.Name, next, err)
	}
	sum, err := fileHash(dest, sha256.New())
	if err != nil {
		return "", err
	}
	if err := rec.SetRelease(next, newURL, sum, dest); err != nil {
		return "", err
	}
	ui.Info("%s: recipe now builds %s (%s; the old recipe is recipe.toml.prev)", rec.Name, next, how)
	return how, nil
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
func (a *App) verifyRelease(rec *recipe.Recipe, version, srcURL, file string) (string, error) {
	if rec.Checksums == "" && rec.Signature == "" {
		if a.Opts.Bool("unverified") {
			ui.Warn("%s: the download is not verified (--unverified)", rec.Name)
			return "not verified", nil
		}
		return "", errors.New("the recipe has no checksums or signature to check a new release against " +
			"(add checksums/signature/signing_key to it, or check the download yourself and run again with --unverified)")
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
		if err := a.checkSignature(fpr, sig, signed); err != nil {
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
func (a *App) checkSignature(fpr, sig, file string) error {
	sqv, err := exec.LookPath("sqv")
	if err != nil {
		return errors.New("checking OpenPGP signatures needs sqv (Sequoia's verifier) on PATH")
	}
	keyring := filepath.Join(a.Cfg.Paths.Data, "keys", fpr+".asc")
	if _, err := os.Stat(keyring); err != nil {
		if err := os.MkdirAll(filepath.Dir(keyring), 0o755); err != nil {
			return err
		}
		u := keyServer + "/vks/v1/by-fingerprint/" + url.PathEscape(fpr)
		if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{u}, keyring, fetch.Opts{Label: "key " + fpr[len(fpr)-16:]}); err != nil {
			return fmt.Errorf("fetching key %s: %w", fpr, err)
		}
	}
	out, err := exec.Command(sqv, "--keyring", keyring, sig, file).Output()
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

// checkListed finds the download in a checksum list ("HASH  PATH" lines, as
// sha256sum/sha512sum write them) and compares the hash. Lists that name many
// files of the same name in different directories (Mozilla's: one per
// language) are matched on the longest path suffix of the download URL.
func checkListed(list, srcURL, file string) (string, error) {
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
