// Package apk implements Alpine Linux repositories (APKINDEX, .apk v2).
package apk

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/IgorCielniak/getod/internal/archive"
	"github.com/IgorCielniak/getod/internal/backend"
	"github.com/IgorCielniak/getod/internal/config"
	"github.com/IgorCielniak/getod/internal/fetch"
	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/verify"
	"github.com/IgorCielniak/getod/internal/version"
)

func init() {
	backend.Register(Backend{})
	verify.RegisterChecker("apkq1", checkControlSHA1)
}

// Backend is the apk backend.
type Backend struct{}

func (Backend) Name() string { return "apk" }

func (Backend) BaseSet(*config.Source) []string {
	return []string{"alpine-baselayout", "alpine-baselayout-data", "musl", "busybox", "busybox-binsh", "ca-certificates-bundle", "alpine-release"}
}

func repoBase(src *config.Source, repo string) string {
	return fmt.Sprintf("%s/%s/%s/%s", strings.TrimRight(src.URL, "/"), src.Suite, repo, src.ArchName())
}

// Sync fetches APKINDEX.tar.gz for each component.
func (b Backend) Sync(ctx context.Context, env *backend.Env, src *config.Source) (*pkg.Index, error) {
	ix := &pkg.Index{Source: src.Name, Backend: "apk", Flavor: src.Flavor, Arch: src.ArchName(), Updated: time.Now()}
	repos := src.Components
	dests := make([]string, len(repos))
	for i, repo := range repos {
		dests[i] = backend.HTTPCache(env.Paths, src.Name, repo+"-APKINDEX.tar.gz")
	}
	err := backend.ForEach(len(repos), func(i int) error {
		repo := repos[i]
		var urls []string
		for _, u := range src.BaseURLs() {
			urls = append(urls, fmt.Sprintf("%s/%s/%s/%s/APKINDEX.tar.gz", strings.TrimRight(src.Expand(u, repo), "/"), src.Suite, repo, src.ArchName()))
		}
		return env.FetchMeta(ctx, urls, dests[i], fetch.Opts{Conditional: true, Label: src.Name + "/" + repo})
	})
	if err != nil {
		return nil, err
	}
	if env.Unchanged() {
		return nil, backend.ErrUnchanged
	}
	parsed := make([][]*pkg.Package, len(repos))
	err = backend.ForEach(len(repos), func(i int) error {
		repo, dest := repos[i], dests[i]
		data, err := os.ReadFile(dest)
		if err != nil {
			return err
		}
		pkgs, err := ParseIndex(data, src.Verify != "none")
		if err != nil {
			os.Remove(dest + ".meta")
			return fmt.Errorf("%s/%s: %w", src.Name, repo, err)
		}
		base := repoBase(src, repo)
		for _, p := range pkgs {
			p.Source, p.Repo, p.BaseURL = src.Name, repo, base
		}
		parsed[i] = pkgs
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, ps := range parsed {
		ix.Packages = append(ix.Packages, ps...)
	}
	return ix, nil
}

// splitStreams returns the raw byte ranges of each concatenated gzip member.
func splitStreams(data []byte, max int) ([][]byte, error) {
	var out [][]byte
	off := 0
	for off < len(data) && (max <= 0 || len(out) < max) {
		br := bytes.NewReader(data[off:])
		z, err := gzip.NewReader(br)
		if err != nil {
			return nil, err
		}
		z.Multistream(false)
		if _, err := io.Copy(io.Discard, z); err != nil {
			return nil, err
		}
		used := len(data[off:]) - br.Len()
		out = append(out, data[off:off+used])
		off += used
	}
	if off < len(data) && max > 0 {
		out = append(out, data[off:])
	}
	return out, nil
}

// readSig extracts the signature file from the first (signature) stream.
func readSig(stream []byte) (keyName string, sig []byte, sha256Sig bool, err error) {
	z, err := gzip.NewReader(bytes.NewReader(stream))
	if err != nil {
		return "", nil, false, err
	}
	tr := tar.NewReader(z)
	for {
		h, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			return "", nil, false, err
		}
		switch {
		case strings.HasPrefix(h.Name, ".SIGN.RSA256."):
			b, _ := io.ReadAll(tr)
			return strings.TrimPrefix(h.Name, ".SIGN.RSA256."), b, true, nil
		case strings.HasPrefix(h.Name, ".SIGN.RSA."):
			b, _ := io.ReadAll(tr)
			return strings.TrimPrefix(h.Name, ".SIGN.RSA."), b, false, nil
		}
	}
	return "", nil, false, errors.New("no signature found")
}

// ParseIndex parses (and optionally verifies) an APKINDEX.tar.gz.
func ParseIndex(data []byte, verifySig bool) ([]*pkg.Package, error) {
	streams, err := splitStreams(data, 1)
	if err != nil {
		return nil, err
	}
	var body []byte
	if len(streams) == 2 {
		key, sig, s256, err := readSig(streams[0])
		if err != nil && verifySig {
			return nil, err
		}
		if verifySig {
			if err := verify.AlpineSig(key, sig, streams[1], s256); err != nil {
				return nil, err
			}
		}
		body = streams[1]
	} else if verifySig {
		return nil, errors.New("unsigned APKINDEX")
	} else {
		body = data
	}
	files, err := archive.ReadTarFiles(bytes.NewReader(body), func(n string) bool { return n == "APKINDEX" })
	if err != nil && files["APKINDEX"] == nil {
		return nil, err
	}
	return ParseIndexText(string(files["APKINDEX"])), nil
}

// ParseIndexText parses the APKINDEX text format.
func ParseIndexText(s string) []*pkg.Package {
	var out []*pkg.Package
	var p *pkg.Package
	flush := func() {
		if p != nil && p.Name != "" {
			p.Filename = p.Name + "-" + p.Version + ".apk"
			out = append(out, p)
		}
		p = nil
	}
	sc := bufio.NewScanner(strings.NewReader(s))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			flush()
			continue
		}
		if len(line) < 2 || line[1] != ':' {
			continue
		}
		if p == nil {
			p = &pkg.Package{}
		}
		k, v := line[0], line[2:]
		switch k {
		case 'C':
			if strings.HasPrefix(v, "Q1") {
				if raw, err := base64.StdEncoding.DecodeString(v[2:]); err == nil {
					p.Checksum = "apkq1:" + hex.EncodeToString(raw)
				}
			}
		case 'P':
			p.Name = v
		case 'V':
			p.Version = v
		case 'A':
			p.Arch = v
		case 'S':
			p.Size, _ = strconv.ParseInt(v, 10, 64)
		case 'I':
			p.InstalledSize, _ = strconv.ParseInt(v, 10, 64)
		case 'T':
			p.Description = v
		case 'U':
			p.URL = v
		case 'L':
			p.License = v
		case 'o':
			p.Origin = v
		case 'm':
			p.Maintainer = v
		case 'D':
			for _, a := range strings.Fields(v) {
				if strings.HasPrefix(a, "!") {
					p.Conflicts = append(p.Conflicts, parseAtom(a[1:]))
				} else {
					p.Depends = append(p.Depends, pkg.Dep{parseAtom(a)})
				}
			}
		case 'p':
			for _, a := range strings.Fields(v) {
				p.Provides = append(p.Provides, parseAtom(a))
			}
		}
	}
	flush()
	return out
}

func parseAtom(a string) version.Constraint {
	if i := strings.Index(a, "><"); i > 0 { // checksum pin: ignore pin
		return version.Constraint{Name: a[:i]}
	}
	c := version.ParseAtom(a)
	return c
}

// ---------------------------------------------------------------- package files

// recorder is a ByteReader that can capture the bytes consumed.
type recorder struct {
	r   *bufio.Reader
	rec *bytes.Buffer
}

func (r *recorder) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if r.rec != nil {
		r.rec.Write(p[:n])
	}
	return n, err
}

func (r *recorder) ReadByte() (byte, error) {
	b, err := r.r.ReadByte()
	if err == nil && r.rec != nil {
		r.rec.WriteByte(b)
	}
	return b, err
}

type apkFile struct {
	sigKey     string
	sig        []byte
	sigSHA256  bool
	control    []byte            // raw gzip bytes of the control member
	ctrlFiles  map[string][]byte // .PKGINFO, scripts
	dataReader *recorder
}

// openAPK reads the signature and control members; the data member is left
// for the caller.
func openAPK(f io.Reader) (*apkFile, error) {
	rr := &recorder{r: bufio.NewReaderSize(f, 256*1024)}
	af := &apkFile{ctrlFiles: map[string][]byte{}, dataReader: rr}
	readMember := func(rec bool) (map[string][]byte, []byte, error) {
		var buf *bytes.Buffer
		if rec {
			buf = &bytes.Buffer{}
			rr.rec = buf
		}
		defer func() { rr.rec = nil }()
		z, err := gzip.NewReader(rr)
		if err != nil {
			return nil, nil, err
		}
		z.Multistream(false)
		files := map[string][]byte{}
		tr := tar.NewReader(z)
		for {
			h, err := tr.Next()
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					break
				}
				return nil, nil, err
			}
			b, _ := io.ReadAll(tr)
			files[h.Name] = b
		}
		io.Copy(io.Discard, z)
		if buf != nil {
			return files, buf.Bytes(), nil
		}
		return files, nil, nil
	}
	first, raw, err := readMember(true)
	if err != nil {
		return nil, fmt.Errorf("apk: %w", err)
	}
	isSig := false
	for n, b := range first {
		if strings.HasPrefix(n, ".SIGN.RSA256.") {
			af.sigKey, af.sig, af.sigSHA256, isSig = strings.TrimPrefix(n, ".SIGN.RSA256."), b, true, true
		} else if strings.HasPrefix(n, ".SIGN.RSA.") {
			af.sigKey, af.sig, isSig = strings.TrimPrefix(n, ".SIGN.RSA."), b, true
		}
	}
	if !isSig { // unsigned package: first member is control
		af.ctrlFiles, af.control = first, raw
		return af, nil
	}
	af.ctrlFiles, af.control, err = readMember(true)
	if err != nil {
		return nil, fmt.Errorf("apk control: %w", err)
	}
	return af, nil
}

func checkControlSHA1(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	af, err := openAPK(f)
	if err != nil {
		return err
	}
	sum := sha1.Sum(af.control)
	if got := hex.EncodeToString(sum[:]); got != want {
		return fmt.Errorf("%s: control checksum mismatch", path)
	}
	return nil
}

func parsePkgInfo(b []byte) map[string][]string {
	m := map[string][]string{}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, " = ")
		if ok {
			m[k] = append(m[k], v)
		}
	}
	return m
}

// Extract unpacks an .apk into root.
func (Backend) Extract(env *backend.Env, src *config.Source, p *pkg.Package, file, root string) (*backend.Extracted, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	af, err := openAPK(f)
	if err != nil {
		return nil, err
	}
	if p.Checksum != "" {
		_, want := verify.SplitChecksum(p.Checksum)
		sum := sha1.Sum(af.control)
		if hex.EncodeToString(sum[:]) != want {
			return nil, fmt.Errorf("%s: control checksum mismatch", p.NV())
		}
	}
	info := parsePkgInfo(af.ctrlFiles[".PKGINFO"])
	// Hash the data member while extracting and compare with datahash.
	dataHash := ""
	if v := info["datahash"]; len(v) > 0 {
		dataHash = v[0]
	}
	hr := &hashingReader{r: af.dataReader}
	x := &archive.Extractor{Root: root}
	z, err := gzip.NewReader(hr)
	if err != nil {
		return nil, fmt.Errorf("apk data: %w", err)
	}
	if err := x.Tar(z, nil); err != nil {
		return nil, err
	}
	io.Copy(io.Discard, hr)
	if dataHash != "" && hr.sum() != dataHash {
		return nil, fmt.Errorf("%s: data hash mismatch", p.NV())
	}
	ex := &backend.Extracted{Entries: x.Entries, Skipped: x.Skipped}
	phases := map[string]string{
		".pre-install": "pre-install", ".post-install": "post-install",
		".pre-upgrade": "pre-upgrade", ".post-upgrade": "post-upgrade",
		".pre-deinstall": "pre-remove", ".post-deinstall": "post-remove",
	}
	for n, ph := range phases {
		if b, ok := af.ctrlFiles[n]; ok {
			ex.Scripts = append(ex.Scripts, backend.Script{Phase: ph, Body: string(b), Args: []string{p.Version}})
		}
	}
	return ex, nil
}

type hashingReader struct {
	r io.Reader
	h hash.Hash
}

func (h *hashingReader) Read(p []byte) (int, error) {
	if h.h == nil {
		h.h = sha256.New()
	}
	n, err := h.r.Read(p)
	h.h.Write(p[:n])
	return n, err
}

func (h *hashingReader) sum() string {
	if h.h == nil {
		return ""
	}
	return hex.EncodeToString(h.h.Sum(nil))
}
