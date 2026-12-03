package cli

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readTar(t *testing.T, r io.Reader) (map[string]*tar.Header, map[string][]byte, []string) {
	t.Helper()
	hdrs, data := map[string]*tar.Header{}, map[string][]byte{}
	var order []string
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		hdrs[h.Name], data[h.Name] = h, b
		order = append(order, h.Name)
	}
	return hdrs, data, order
}

func TestWriteImage(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"usr/bin", "etc", "tmp", "var/lib/getod/scripts", "var/tmp"} {
		must(os.MkdirAll(filepath.Join(root, d), 0o755))
	}
	must(os.Chmod(filepath.Join(root, "tmp"), os.ModeSticky|0o777))
	must(os.WriteFile(filepath.Join(root, "usr/bin/tool"), []byte("#!/bin/sh\necho hi\n"), 0o755))
	must(os.Chmod(filepath.Join(root, "usr/bin/tool"), os.ModeSetuid|0o755))
	must(os.Link(filepath.Join(root, "usr/bin/tool"), filepath.Join(root, "usr/bin/tool2")))
	must(os.Symlink("usr/bin", filepath.Join(root, "bin")))
	must(os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=test\n"), 0o644))
	must(os.WriteFile(filepath.Join(root, "etc/resolv.conf"), []byte("nameserver 10.0.0.1\n"), 0o644))
	must(os.WriteFile(filepath.Join(root, "etc/hosts"), []byte("127.0.0.1 me\n"), 0o644))
	must(os.WriteFile(filepath.Join(root, "var/lib/getod/scripts/x"), []byte("x"), 0o644))
	must(os.WriteFile(filepath.Join(root, "tmp/junk"), []byte("x"), 0o644))

	out := filepath.Join(dir, "img.tar")
	cfg := imageConfig{Tag: "getod-test:1", Cmd: []string{"/bin/sh"}, Env: []string{"PATH=/usr/bin"}, Arch: "amd64",
		Created: time.Unix(1700000000, 0).UTC(), Comment: "test"}
	n, skipped, err := writeImage(out, root, cfg)
	must(err)
	if len(skipped) != 0 {
		t.Fatalf("skipped %v", skipped)
	}
	f, err := os.Open(out)
	must(err)
	defer f.Close()
	if fi, _ := f.Stat(); fi.Size() != n {
		t.Fatalf("size %d, reported %d", fi.Size(), n)
	}
	_, files, _ := readTar(t, f)

	// docker's manifest.json points at the config and the layer
	var dm []struct {
		Config   string
		RepoTags []string
		Layers   []string
	}
	must(json.Unmarshal(files["manifest.json"], &dm))
	if len(dm) != 1 || len(dm[0].Layers) != 1 || dm[0].RepoTags[0] != "getod-test:1" {
		t.Fatalf("manifest.json %s", files["manifest.json"])
	}
	// every blob is named by its digest
	for name, b := range files {
		if strings.HasPrefix(name, "blobs/sha256/") && len(name) > len("blobs/sha256/") {
			s := sha256.Sum256(b)
			if hex.EncodeToString(s[:]) != strings.TrimPrefix(name, "blobs/sha256/") {
				t.Errorf("%s: digest mismatch", name)
			}
		}
	}
	var config struct {
		Architecture, OS string
		Config           struct{ Cmd, Env []string }
		RootFS           struct {
			Type    string
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	must(json.Unmarshal(files[dm[0].Config], &config))
	layerName := dm[0].Layers[0]
	if config.OS != "linux" || config.Architecture != "amd64" || config.Config.Cmd[0] != "/bin/sh" ||
		len(config.RootFS.DiffIDs) != 1 || config.RootFS.DiffIDs[0] != "sha256:"+strings.TrimPrefix(layerName, "blobs/sha256/") {
		t.Fatalf("config %s", files[dm[0].Config])
	}
	// OCI layout: index -> manifest -> config + layer
	if string(files["oci-layout"]) != `{"imageLayoutVersion":"1.0.0"}` {
		t.Fatal("oci-layout")
	}
	var index struct {
		Manifests []descriptor
	}
	must(json.Unmarshal(files["index.json"], &index))
	if len(index.Manifests) != 1 || index.Manifests[0].Annotations["io.containerd.image.name"] != "docker.io/library/getod-test:1" {
		t.Fatalf("index.json %s", files["index.json"])
	}
	var man struct {
		Config descriptor
		Layers []descriptor
	}
	must(json.Unmarshal(files["blobs/sha256/"+strings.TrimPrefix(index.Manifests[0].Digest, "sha256:")], &man))
	if man.Config.Digest != "sha256:"+strings.TrimPrefix(dm[0].Config, "blobs/sha256/") ||
		man.Layers[0].Size != int64(len(files[layerName])) {
		t.Fatalf("manifest %+v", man)
	}

	// the layer: the root's files, owned by root, getod's runtime files left out
	hdrs, data, _ := readTar(t, bytes.NewReader(files[layerName]))
	for _, gone := range []string{"etc/resolv.conf", "etc/hosts", "var/lib/getod/", "var/lib/getod/scripts/x", "tmp/junk"} {
		if hdrs[gone] != nil {
			t.Errorf("%s should not be in the layer", gone)
		}
	}
	if h := hdrs["tmp/"]; h == nil || h.Mode&0o1777 != 0o1777 {
		t.Errorf("tmp/ kept with its sticky mode: %+v", h)
	}
	if h := hdrs["bin"]; h == nil || h.Typeflag != tar.TypeSymlink || h.Linkname != "usr/bin" {
		t.Errorf("bin symlink: %+v", h)
	}
	tool := hdrs["usr/bin/tool"]
	if tool == nil || tool.Mode&0o7777 != 0o4755 || tool.Uid != 0 || tool.Gid != 0 || string(data["usr/bin/tool"]) != "#!/bin/sh\necho hi\n" {
		t.Errorf("tool: %+v", tool)
	}
	if h := hdrs["usr/bin/tool2"]; h == nil || h.Typeflag != tar.TypeLink || h.Linkname != "usr/bin/tool" {
		t.Errorf("hard link: %+v", h)
	}
	if string(data["etc/os-release"]) != "ID=test\n" || hdrs["usr/bin/"] == nil {
		t.Error("regular files and directories are kept")
	}
}
