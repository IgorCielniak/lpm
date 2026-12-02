package cli

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/IgorCielniak/lpm/internal/fetch"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	register(&command{name: "image", lock: true, args: "<source> -o image.tar [--tag name:tag] [--cmd 'command args']",
		help: `Export a store as a container image

  lpm image alpine -o alpine.tar --tag mytools:1 --cmd htop
  docker load -i alpine.tar     (or: podman load -i alpine.tar)
  docker run -it --rm mytools:1

The archive is a single-layer image in the format 'docker save' writes (an
OCI image layout plus Docker's manifest.json), so both docker and podman
load it. Files are owned by root in the image; lpm's own runtime files
(copied resolv.conf/hosts, script staging, temporary files) are left out.
The tag defaults to lpm-<source>:latest, the command to the store's shell.`,
		run: cmdImage})
}

// imageConfig describes the image to write.
type imageConfig struct {
	Tag     string   // name:tag
	Cmd     []string // default command
	Env     []string
	Arch    string // GOARCH-style (docker uses the same names)
	Created time.Time
	Comment string // history entry
}

// imageSkip reports whether a root-relative path is lpm runtime state that
// does not belong in an image. Directories that are kept but emptied
// (tmp) report keepDir.
func imageSkip(rel string, isDir bool) (skip bool) {
	switch rel {
	case "etc/resolv.conf", "etc/hosts": // copies of the host's, written by lpm
		return true
	case "var/lib/lpm": // maintainer script staging
		return true
	}
	if strings.HasSuffix(rel, ".lpmtmp") {
		return true
	}
	for _, d := range []string{"tmp/", "var/tmp/", "run/"} {
		if strings.HasPrefix(rel, d) {
			return true
		}
	}
	return false
}

func cmdImage(a *App) error {
	if len(a.Opts.Pos) != 1 {
		return errors.New("usage: lpm image <source> -o image.tar [--tag name:tag] [--cmd 'command args']")
	}
	src := a.Cfg.Source(a.Opts.Pos[0])
	if src == nil {
		return fmt.Errorf("unknown source %q", a.Opts.Pos[0])
	}
	if !store.Exists(a.Cfg.Paths, src.Name) {
		return fmt.Errorf("store %s does not exist (install something from it first)", src.Name)
	}
	out := a.Opts.Value("o", "output")
	if out == "" {
		return errors.New("lpm image needs an output file: -o image.tar")
	}
	tag := a.Opts.Value("tag")
	if tag == "" {
		tag = "lpm-" + strings.ToLower(src.Name) + ":latest"
	}
	if !strings.Contains(tag[strings.LastIndexByte(tag, '/')+1:], ":") {
		tag += ":latest"
	}
	if tag != strings.ToLower(tag[:strings.LastIndexByte(tag, ':')])+tag[strings.LastIndexByte(tag, ':'):] {
		return fmt.Errorf("image names must be lower case: %q", tag)
	}
	st, err := store.Open(a.Env, src)
	if err != nil {
		return err
	}
	cmd := strings.Fields(a.Opts.Value("cmd"))
	if len(cmd) == 0 {
		cmd = []string{storeShell(st.Root)}
	}
	cfg := imageConfig{Tag: tag, Cmd: cmd, Arch: goruntime.GOARCH, Created: time.Now().UTC(),
		Env:     []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8"},
		Comment: "lpm image " + src.Name}
	ui.Info("Writing %s from the %s store (%d packages)", out, src.Name, len(st.State.Packages))
	n, skipped, err := writeImage(out, st.Root, cfg)
	if err != nil {
		return err
	}
	for _, s := range skipped {
		a.Env.Logf("not in image: %s", s)
	}
	if len(skipped) > 0 && !a.Env.Verbose {
		ui.Warn("%d unreadable or special files left out (-v lists them)", len(skipped))
	}
	ui.Info("Wrote %s (%s); load it with `docker load -i %s` or `podman load -i %s`, then run %s",
		out, fetch.HumanSize(n), out, out, tag)
	return nil
}

// hashWriter counts and hashes what passes through it.
type hashWriter struct {
	w io.Writer
	h hash.Hash
	n int64
}

func (h *hashWriter) Write(b []byte) (int, error) {
	n, err := h.w.Write(b)
	h.h.Write(b[:n])
	h.n += int64(n)
	return n, err
}

// writeLayer writes root as an uncompressed tar to w: paths relative to
// root, owned by root, hard links kept as links, sockets and devices left
// out. It returns the paths it could not add.
func writeLayer(w io.Writer, root string) ([]string, error) {
	tw := tar.NewWriter(w)
	type inode struct{ dev, ino uint64 }
	seen := map[inode]string{}
	var skipped []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return err
			}
			skipped = append(skipped, p)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if p == root {
			return nil
		}
		rel := filepath.ToSlash(p[len(root)+1:])
		if imageSkip(rel, d.IsDir()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			skipped = append(skipped, rel)
			return nil
		}
		link := ""
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			if link, err = os.Readlink(p); err != nil {
				skipped = append(skipped, rel)
				return nil
			}
		case fi.IsDir(), fi.Mode().IsRegular():
		default: // sockets, pipes, devices: not portable into an image
			skipped = append(skipped, rel)
			return nil
		}
		h, err := tar.FileInfoHeader(fi, link)
		if err != nil {
			skipped = append(skipped, rel)
			return nil
		}
		h.Name = rel
		if fi.IsDir() {
			h.Name += "/"
		}
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "root", "root"
		h.AccessTime, h.ChangeTime = time.Time{}, time.Time{}
		h.Format = tar.FormatPAX
		var f *os.File
		if fi.Mode().IsRegular() {
			if s, ok := fi.Sys().(*syscall.Stat_t); ok && s.Nlink > 1 {
				k := inode{uint64(s.Dev), uint64(s.Ino)}
				if first, ok := seen[k]; ok {
					h.Typeflag, h.Linkname, h.Size = tar.TypeLink, first, 0
					return tw.WriteHeader(h)
				}
				seen[k] = rel
			}
			if f, err = os.Open(p); err != nil {
				skipped = append(skipped, rel)
				return nil
			}
			defer f.Close()
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if f != nil {
			if n, err := io.Copy(tw, f); err != nil || n != h.Size {
				return fmt.Errorf("%s: changed while reading", rel)
			}
		}
		return nil
	})
	if err != nil {
		return skipped, err
	}
	return skipped, tw.Close()
}

type descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

func sha256hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// writeImage writes root as a single-layer image archive to out: an OCI
// image layout (oci-layout, index.json, blobs/sha256/…) that also carries
// Docker's manifest.json, as `docker save` does since Docker 25, so that
// both `docker load` and `podman load` accept it. Returns the archive size.
func writeImage(out, root string, cfg imageConfig) (int64, []string, error) {
	// the layer goes to a temporary file first: its digest is needed for
	// the config and its size for the tar header
	lf, err := os.CreateTemp(filepath.Dir(out), ".lpm-layer-*")
	if err != nil {
		return 0, nil, err
	}
	defer os.Remove(lf.Name())
	defer lf.Close()
	lw := &hashWriter{w: lf, h: sha256.New()}
	skipped, err := writeLayer(lw, root)
	if err != nil {
		return 0, skipped, err
	}
	layerDigest := hex.EncodeToString(lw.h.Sum(nil))

	created := cfg.Created.Format(time.RFC3339Nano)
	config, err := json.Marshal(map[string]any{
		"architecture": cfg.Arch,
		"os":           "linux",
		"created":      created,
		"config": map[string]any{
			"Env":        cfg.Env,
			"Cmd":        cfg.Cmd,
			"WorkingDir": "/",
		},
		"rootfs":  map[string]any{"type": "layers", "diff_ids": []string{"sha256:" + layerDigest}},
		"history": []map[string]any{{"created": created, "created_by": cfg.Comment}},
	})
	if err != nil {
		return 0, skipped, err
	}
	configDigest := sha256hex(config)
	manifest, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config":        descriptor{MediaType: "application/vnd.oci.image.config.v1+json", Digest: "sha256:" + configDigest, Size: int64(len(config))},
		"layers":        []descriptor{{MediaType: "application/vnd.oci.image.layer.v1.tar", Digest: "sha256:" + layerDigest, Size: lw.n}},
	})
	if err != nil {
		return 0, skipped, err
	}
	manifestDigest := sha256hex(manifest)
	name, tag := cfg.Tag[:strings.LastIndexByte(cfg.Tag, ':')], cfg.Tag[strings.LastIndexByte(cfg.Tag, ':')+1:]
	full := name
	if !strings.Contains(name, "/") {
		full = "docker.io/library/" + name
	} else if first := name[:strings.IndexByte(name, '/')]; !strings.ContainsAny(first, ".:") && first != "localhost" {
		full = "docker.io/" + name
	}
	index, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.index.v1+json",
		"manifests": []descriptor{{MediaType: "application/vnd.oci.image.manifest.v1+json", Digest: "sha256:" + manifestDigest,
			Size: int64(len(manifest)), Annotations: map[string]string{
				"io.containerd.image.name":         full + ":" + tag,
				"org.opencontainers.image.ref.name": tag,
			}}},
	})
	if err != nil {
		return 0, skipped, err
	}
	dockerManifest, err := json.Marshal([]map[string]any{{
		"Config":   "blobs/sha256/" + configDigest,
		"RepoTags": []string{cfg.Tag},
		"Layers":   []string{"blobs/sha256/" + layerDigest},
	}})
	if err != nil {
		return 0, skipped, err
	}

	tmp := out + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, skipped, err
	}
	defer os.Remove(tmp)
	cw := &hashWriter{w: f, h: sha256.New()}
	tw := tar.NewWriter(cw)
	mtime := cfg.Created
	dir := func(name string) error {
		return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755, ModTime: mtime})
	}
	file := func(name string, b []byte) error {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(b)), ModTime: mtime}); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}
	err = func() error {
		if err := dir("blobs/"); err != nil {
			return err
		}
		if err := dir("blobs/sha256/"); err != nil {
			return err
		}
		if _, err := lf.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "blobs/sha256/" + layerDigest, Mode: 0o644, Size: lw.n, ModTime: mtime}); err != nil {
			return err
		}
		if _, err := io.Copy(tw, lf); err != nil {
			return err
		}
		blobs := map[string][]byte{configDigest: config, manifestDigest: manifest}
		keys := make([]string, 0, len(blobs))
		for k := range blobs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if err := file("blobs/sha256/"+k, blobs[k]); err != nil {
				return err
			}
		}
		if err := file("oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)); err != nil {
			return err
		}
		if err := file("index.json", index); err != nil {
			return err
		}
		if err := file("manifest.json", dockerManifest); err != nil {
			return err
		}
		return tw.Close()
	}()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, skipped, err
	}
	return cw.n, skipped, os.Rename(tmp, out)
}
