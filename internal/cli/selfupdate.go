package cli

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/build"
	"github.com/IgorCielniak/lpm/internal/export"
	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/forge"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
)

// UpdateRepo is where lpm updates itself from (owner/repo on GitHub).
var UpdateRepo = "IgorCielniak/lpm"

// releaseKeys are the Ed25519 public keys (base64, raw 32 bytes) that sign
// releases: SHA256SUMS.sig is a signature over SHA256SUMS. LPM_RELEASE_KEYS
// adds keys (comma-separated), for forks and tests.
var releaseKeys = []string{"mqpSVsvGhe4pgZmeWLLT2Vv3HlDFlVKoWgZseTCIAD4="}

// verifyRelease checks sig (raw or base64) over sums against the release keys.
func verifyRelease(sums, sig []byte) error {
	if len(sig) != ed25519.SignatureSize {
		d, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
		if err != nil || len(d) != ed25519.SignatureSize {
			return errors.New("SHA256SUMS.sig is not an Ed25519 signature")
		}
		sig = d
	}
	keys := releaseKeys
	if extra := os.Getenv("LPM_RELEASE_KEYS"); extra != "" {
		keys = append(append([]string{}, keys...), strings.Split(extra, ",")...)
	}
	for _, k := range keys {
		pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(k))
		if err == nil && len(pub) == ed25519.PublicKeySize && ed25519.Verify(pub, sums, sig) {
			return nil
		}
	}
	return errors.New("SHA256SUMS.sig does not match lpm's release key: the release was not signed by the lpm project")
}

func init() {
	register(&command{Name: "self-update", DryFor: func(f *Flags) dryMode { return map[bool]dryMode{true: readOnly, false: dryRefused}[f.Bool("check")] }, Aliases: []string{"selfupdate", "upgrade-self"}, Lock: true,
		Args: "[--check] [--source] [--version TAG] [--rollback] [--allow-unsigned]",
		Help: `Update lpm itself from GitHub (` + UpdateRepo + `)

By default the newest release's binary for this machine is downloaded, the
release's SHA256SUMS is checked against its Ed25519 signature (SHA256SUMS.sig,
made with the lpm project's key, which is built into lpm), the binary's SHA-256
against SHA256SUMS, the new binary is test-run, and it atomically replaces the
running one. The previous binary is kept next to it as lpm.old.

  --check      only report whether an update exists
  --source     build the newest commit of the default branch instead (in a store,
               so no Go toolchain is needed on the host); used automatically when
               the project has no releases
  --version T  install release tag T (downgrades allowed)
  --rollback   go back to lpm.old
  --allow-unsigned
               accept a release without a signature (v0.4.0 and older), checked
               only against its published checksums`,
		Run: cmdSelfUpdate})
}

// assetName is the release file built for this machine by `make cross`.
func assetName() string {
	n := "lpm-" + goruntime.GOOS + "-" + goruntime.GOARCH
	if goruntime.GOARCH == "arm" {
		n += "v7"
	}
	return n
}

func selfPath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

func cmdSelfUpdate(a *App) error {
	exe, err := selfPath()
	if err != nil {
		return err
	}
	if a.Opts.Bool("rollback") {
		return rollbackSelf(exe)
	}
	owner, repo, _ := strings.Cut(UpdateRepo, "/")
	r := &forge.Ref{Host: "github", Owner: owner, Repo: repo}
	c := a.ForgeClient()
	if !a.Opts.Bool("source") {
		rel, err := c.LatestRelease(a.Ctx, r, a.Opts.Value("version"))
		if err != nil {
			return err
		}
		if rel != nil {
			return a.selfUpdateRelease(exe, rel)
		}
		if a.Opts.Value("version") != "" {
			return fmt.Errorf("no release %s", a.Opts.Value("version"))
		}
		ui.Info("%s has no releases yet; building the newest commit from source", UpdateRepo)
	}
	return a.selfUpdateSource(exe, r)
}

func (a *App) selfUpdateRelease(exe string, rel *forge.Release) error {
	if rel.Tag == Version && a.Opts.Value("version") == "" {
		ui.Info("lpm %s is the newest release", Version)
		return nil
	}
	var asset, sums, sigAsset *forge.Asset
	for i := range rel.Assets {
		switch rel.Assets[i].Name {
		case assetName():
			asset = &rel.Assets[i]
		case "SHA256SUMS", "checksums.txt", "sha256sums.txt":
			sums = &rel.Assets[i]
		case "SHA256SUMS.sig":
			sigAsset = &rel.Assets[i]
		}
	}
	if asset == nil {
		return fmt.Errorf("release %s has no %s binary (try --source)", rel.Tag, assetName())
	}
	fmt.Printf("lpm %s → %s (%s)\n", ui.Dim(Version), ui.Green(rel.Tag), asset.Name)
	if a.Opts.Bool("check") {
		return nil
	}
	want := asset.Digest
	signed := false
	if sums != nil {
		b, err := a.Env.Fetch.Get(a.Ctx, sums.URL, nil)
		if err != nil {
			return err
		}
		if sigAsset != nil {
			sig, err := a.Env.Fetch.Get(a.Ctx, sigAsset.URL, nil)
			if err != nil {
				return err
			}
			if err := verifyRelease(b, sig); err != nil {
				return fmt.Errorf("release %s: %w", rel.Tag, err)
			}
			signed = true
		}
		s := sumFor(b, asset.Name)
		if signed && s == "" {
			return fmt.Errorf("release %s: the signed SHA256SUMS does not list %s", rel.Tag, asset.Name)
		}
		if s != "" {
			want = "sha256:" + s
		}
	}
	if !signed {
		if !a.Opts.Bool("allow-unsigned") {
			return fmt.Errorf("release %s is not signed (releases up to v0.4.0 were not); --allow-unsigned installs it checked only against its published checksum", rel.Tag)
		}
		ui.Warn("release %s is not signed; checking only its published checksum", rel.Tag)
	}
	if want == "" {
		return fmt.Errorf("release %s publishes no checksum for %s; refusing to install an unverified binary", rel.Tag, asset.Name)
	}
	tmp := filepath.Join(a.Cfg.Paths.Cache, "self", asset.Name+"-"+rel.Tag)
	if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{asset.URL}, tmp, fetch.Opts{Checksum: want, Size: asset.Size, Label: asset.Name}); err != nil {
		return err
	}
	return a.replaceSelf(exe, tmp, rel.Tag)
}

// sumFor finds a file's hash in a sha256sum-style listing.
func sumFor(listing []byte, name string) string {
	sc := bufio.NewScanner(bytes.NewReader(listing))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name && len(f[0]) == 64 {
			return strings.ToLower(f[0])
		}
	}
	return ""
}

func (a *App) selfUpdateSource(exe string, r *forge.Ref) error {
	c := a.ForgeClient()
	info, err := c.Info(a.Ctx, r)
	if err != nil {
		return err
	}
	ref := info.DefaultBranch
	sha, err := c.Commit(a.Ctx, r, ref)
	if err != nil {
		return err
	}
	ver := ref + "@" + sha[:7]
	if strings.HasSuffix(Version, sha[:7]) || Version == ver {
		ui.Info("lpm %s is the newest commit", Version)
		return nil
	}
	fmt.Printf("lpm %s → %s (built from source)\n", ui.Dim(Version), ui.Green(ver))
	if a.Opts.Bool("check") {
		return nil
	}
	// a static Go build: the result runs on the host whatever store built it
	if goBin, err := exec.LookPath("go"); err == nil && a.Opts.Value("in") == "" {
		return a.selfBuildHost(exe, goBin, r, sha, ver)
	}
	srcName := a.Opts.Value("in")
	if srcName == "" {
		srcName = a.buildSourceName()
	}
	src := a.Cfg.Source(srcName)
	if src == nil {
		return errors.New("no build source configured (lpm setup --build-source NAME)")
	}
	if _, err := os.Stat(backend.IndexPath(a.Cfg.Paths, srcName)); err != nil {
		if err := a.syncSources(sourceSlice(src)); err != nil {
			return err
		}
	}
	ix, err := a.Index(srcName)
	if err != nil {
		return err
	}
	st, err := store.Open(a.Env, src)
	if err != nil {
		return err
	}
	if err := a.ensureStorePackages(st, ix, build.ToolPackages(src.Backend, []string{"go"}), nil); err != nil {
		return err
	}
	work := "/var/tmp/lpm-build/lpm-self"
	host := filepath.Join(st.Root, strings.TrimPrefix(work, "/"))
	os.RemoveAll(host)
	tgz := filepath.Join(a.Cfg.Paths.BuildDir(), "lpm-"+sha[:12]+".tar.gz")
	if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{r.Tarball(sha)}, tgz, fetch.Opts{Label: "lpm source"}); err != nil {
		return err
	}
	if err := UnpackAsset(tgz, "src.tar.gz", filepath.Join(host, "src"), "lpm"); err != nil {
		return err
	}
	script := fmt.Sprintf(`set -e
CGO_ENABLED=0 GOTOOLCHAIN=auto go build -trimpath -ldflags "-s -w -X github.com/IgorCielniak/lpm/internal/cli.Version=%s" -o %s/lpm ./cmd/lpm`, ver, work)
	env := []string{"HOME=/root", "GOPATH=/root/go", "GOCACHE=/root/.cache/go-build", "GOFLAGS=-mod=mod"}
	ui.Info("building lpm %s in the %s store", ver, srcName)
	if code, err := a.runInStore(st, work+"/src", script, env); err != nil || code != 0 {
		return fmt.Errorf("build failed (exit %d): %v", code, err)
	}
	defer os.RemoveAll(host)
	return a.replaceSelf(exe, filepath.Join(host, "lpm"), ver)
}

func (a *App) selfBuildHost(exe, goBin string, r *forge.Ref, sha, ver string) error {
	dir, err := os.MkdirTemp(a.Cfg.Paths.Cache, "self-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	tgz := filepath.Join(dir, "src.tar.gz")
	if _, err := a.Env.Fetch.Fetch(a.Ctx, []string{r.Tarball(sha)}, tgz, fetch.Opts{Label: "lpm source"}); err != nil {
		return err
	}
	if err := UnpackAsset(tgz, "src.tar.gz", filepath.Join(dir, "src"), "lpm"); err != nil {
		return err
	}
	ui.Info("building lpm %s with %s", ver, goBin)
	cmd := exec.Command(goBin, "build", "-trimpath", "-ldflags", "-s -w -X github.com/IgorCielniak/lpm/internal/cli.Version="+ver, "-o", filepath.Join(dir, "lpm"), "./cmd/lpm")
	cmd.Dir = filepath.Join(dir, "src")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go build: %w", err)
	}
	return a.replaceSelf(exe, filepath.Join(dir, "lpm"), ver)
}

// replaceSelf test-runs the new binary and swaps it in atomically, keeping
// the old one as exe.old.
func (a *App) replaceSelf(exe, newBin, ver string) error {
	if err := os.Chmod(newBin, 0o755); err != nil {
		return err
	}
	out, err := exec.Command(newBin, "version").CombinedOutput()
	if err != nil || !strings.HasPrefix(string(out), "lpm ") {
		return fmt.Errorf("the new binary does not run on this machine (%v): %s", err, strings.TrimSpace(string(out)))
	}
	dir := filepath.Dir(exe)
	staged := filepath.Join(dir, ".lpm-new")
	if err := copyBinary(newBin, staged); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("%s is not writable; run `sudo lpm self-update` or reinstall lpm somewhere you own", dir)
		}
		return err
	}
	old := exe + ".old"
	os.Remove(old)
	if err := os.Link(exe, old); err != nil {
		copyBinary(exe, old)
	}
	if err := os.Rename(staged, exe); err != nil {
		os.Remove(staged)
		return err
	}
	ui.Info("lpm updated to %s (previous binary kept as %s; `lpm self-update --rollback` restores it)", ver, old)
	// shims embed the binary path, which did not change; refresh them anyway
	// in case the export format did
	export.RewriteShims(a.Global, a.Cfg.Paths)
	return a.saveGlobal()
}

func copyBinary(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, h), in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_ = hex.EncodeToString(h.Sum(nil))
	return os.Rename(tmp, dst)
}

func rollbackSelf(exe string) error {
	old := exe + ".old"
	if _, err := os.Stat(old); err != nil {
		return errors.New("no previous lpm binary to roll back to")
	}
	cur := exe + ".rollback-" + time.Now().Format("20060102150405")
	if err := os.Rename(exe, cur); err != nil {
		return err
	}
	if err := os.Rename(old, exe); err != nil {
		os.Rename(cur, exe)
		return err
	}
	os.Rename(cur, old) // so a second rollback goes forward again
	ui.Info("rolled back; the replaced binary is now %s", old)
	return nil
}
