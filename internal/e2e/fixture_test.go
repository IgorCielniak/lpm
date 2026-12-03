package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// file is one entry of a fixture package.
type file struct {
	Name string // path without leading slash; a trailing "/" makes a directory
	Body []byte
	Mode int64
	Link string // symlink target
}

// apkPkg is a package of the fixture repository.
type apkPkg struct {
	Name, Version string
	Depends       []string
	Provides      []string
	Files         []file
	PostInstall   string // .post-install script ("" = none)
}

// apkRepo is an Alpine-style repository served over HTTP: an RSA-signed
// APKINDEX.tar.gz and unsigned packages, verified by lpm through the
// index's control checksums exactly like the real Alpine repositories.
type apkRepo struct {
	t       *testing.T
	Arch    string
	KeyDir  string // directory with the public key (LPM_ALPINE_KEYS)
	key     *rsa.PrivateKey
	keyName string
	srv     *httptest.Server
	mu      sync.Mutex
	files   map[string][]byte // URL path → content
	pkgs    map[string]apkPkg // name-version → package (several versions may be listed)
	Hits    map[string]int    // URL path → requests
}

func newAPKRepo(t *testing.T, arch string) *apkRepo {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	r := &apkRepo{t: t, Arch: arch, KeyDir: t.TempDir(), key: k, keyName: "lpm-e2e.rsa.pub",
		files: map[string][]byte{}, pkgs: map[string]apkPkg{}, Hits: map[string]int{}}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pemb := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	if err := os.WriteFile(filepath.Join(r.KeyDir, r.keyName), pemb, 0o644); err != nil {
		t.Fatal(err)
	}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		b, ok := r.files[req.URL.Path]
		r.Hits[req.URL.Path]++
		r.mu.Unlock()
		if !ok {
			http.NotFound(w, req)
			return
		}
		http.ServeContent(w, req, filepath.Base(req.URL.Path), time.Time{}, bytes.NewReader(b))
	}))
	t.Cleanup(r.srv.Close)
	return r
}

// URL is the base URL to configure (suite "v1", component "main").
func (r *apkRepo) URL() string { return r.srv.URL }

func (r *apkRepo) dir() string { return "/v1/main/" + r.Arch + "/" }

// Publish adds or replaces packages and rewrites the signed index.
func (r *apkRepo) Publish(pkgs ...apkPkg) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range pkgs {
		r.pkgs[p.Name+"-"+p.Version] = p
	}
	r.writeIndex()
}

// Unpublish removes package versions ("name-version") from the index;
// their files stay downloadable.
func (r *apkRepo) Unpublish(nvs ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range nvs {
		delete(r.pkgs, n)
	}
	r.writeIndex()
}

func (r *apkRepo) writeIndex() {
	var names []string
	for n := range r.pkgs {
		names = append(names, n)
	}
	sort.Strings(names)
	var idx strings.Builder
	for _, n := range names {
		p := r.pkgs[n]
		control, data, size := r.buildPackage(p)
		sum := sha1.Sum(control)
		apk := append(append([]byte{}, control...), data...)
		r.files[r.dir()+p.Name+"-"+p.Version+".apk"] = apk
		fmt.Fprintf(&idx, "C:Q1%s\nP:%s\nV:%s\nA:%s\nS:%d\nI:%d\nT:%s fixture\nU:https://example.invalid\nL:MIT\n",
			base64.StdEncoding.EncodeToString(sum[:]), p.Name, p.Version, r.Arch, len(apk), size, p.Name)
		if len(p.Depends) > 0 {
			fmt.Fprintf(&idx, "D:%s\n", strings.Join(p.Depends, " "))
		}
		if len(p.Provides) > 0 {
			fmt.Fprintf(&idx, "p:%s\n", strings.Join(p.Provides, " "))
		}
		idx.WriteString("\n")
	}
	body := gz(tarball([]file{{Name: "DESCRIPTION", Body: []byte("fixture")}, {Name: "APKINDEX", Body: []byte(idx.String())}}, false))
	h := sha256.Sum256(body)
	sig, err := rsa.SignPKCS1v15(rand.Reader, r.key, crypto.SHA256, h[:])
	if err != nil {
		r.t.Fatal(err)
	}
	sigStream := gz(tarball([]file{{Name: ".SIGN.RSA256." + r.keyName, Body: sig}}, true))
	r.files[r.dir()+"APKINDEX.tar.gz"] = append(sigStream, body...)
}

// buildPackage returns the control and data gzip members and the
// installed size.
func (r *apkRepo) buildPackage(p apkPkg) (control, data []byte, size int) {
	data = gz(tarball(p.Files, false))
	dh := sha256.Sum256(data)
	for _, f := range p.Files {
		size += len(f.Body)
	}
	var info strings.Builder
	fmt.Fprintf(&info, "pkgname = %s\npkgver = %s\npkgdesc = %s fixture\nurl = https://example.invalid\narch = %s\nsize = %d\nlicense = MIT\n",
		p.Name, p.Version, p.Name, r.Arch, size)
	for _, d := range p.Depends {
		fmt.Fprintf(&info, "depend = %s\n", d)
	}
	for _, pr := range p.Provides {
		fmt.Fprintf(&info, "provides = %s\n", pr)
	}
	fmt.Fprintf(&info, "datahash = %s\n", hex.EncodeToString(dh[:]))
	ctl := []file{{Name: ".PKGINFO", Body: []byte(info.String())}}
	if p.PostInstall != "" {
		ctl = append(ctl, file{Name: ".post-install", Body: []byte(p.PostInstall), Mode: 0o755})
	}
	return gz(tarball(ctl, true)), data, size
}

// tarball writes entries; cut drops the end-of-archive blocks, as abuild
// does for the signature and control members.
func tarball(files []file, cut bool) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range files {
		h := &tar.Header{Name: f.Name, Mode: f.Mode, Size: int64(len(f.Body)), Typeflag: tar.TypeReg, ModTime: time.Unix(1700000000, 0)}
		switch {
		case f.Link != "":
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, f.Link, 0
		case strings.HasSuffix(f.Name, "/"):
			h.Typeflag, h.Size = tar.TypeDir, 0
		}
		if h.Mode == 0 {
			h.Mode = 0o644
			if h.Typeflag == tar.TypeDir {
				h.Mode = 0o755
			}
		}
		tw.WriteHeader(h)
		if h.Typeflag == tar.TypeReg {
			tw.Write(f.Body)
		}
	}
	if cut {
		tw.Flush()
		return b.Bytes()
	}
	tw.Close()
	return b.Bytes()
}

func gz(b []byte) []byte {
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	z.Write(b)
	z.Close()
	return out.Bytes()
}
