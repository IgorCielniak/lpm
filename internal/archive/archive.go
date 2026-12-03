// Package archive reads the container formats used by Linux packages
// (ar, tar with gz/xz/zst/bz2, cpio) and extracts them safely into a root.
package archive

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

// Decompress wraps r in a decompressor chosen by magic bytes. Unknown data is
// returned as-is.
func Decompress(r io.Reader) (io.ReadCloser, error) {
	br := bufio.NewReaderSize(r, 64*1024)
	magic, _ := br.Peek(6)
	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		z, err := gzip.NewReader(br)
		if err != nil {
			return nil, err
		}
		return z, nil
	case bytes.HasPrefix(magic, []byte{0xfd, '7', 'z', 'X', 'Z', 0}):
		if rc, ok := externalXZ(br); ok {
			return rc, nil
		}
		z, err := xz.NewReader(br)
		if err != nil {
			return nil, err
		}
		return io.NopCloser(z), nil
	case bytes.HasPrefix(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		z, err := zstd.NewReader(br, zstd.WithDecoderMaxMemory(1<<31))
		if err != nil {
			return nil, err
		}
		return z.IOReadCloser(), nil
	case bytes.HasPrefix(magic, []byte("BZh")):
		return io.NopCloser(bzip2.NewReader(br)), nil
	case bytes.HasPrefix(magic, []byte{0x5d, 0, 0}): // legacy lzma
		z, err := xz.NewReader(br) // will fail; lzma-alone is very rare
		if err != nil {
			return nil, fmt.Errorf("lzma-alone compression unsupported")
		}
		return io.NopCloser(z), nil
	}
	return io.NopCloser(br), nil
}

// ---------------------------------------------------------------- ar

// ArEntry is a member of an ar archive.
type ArEntry struct {
	Name string
	Size int64
	Data io.Reader
}

// ReadAr iterates over ar members, calling fn for each. fn must consume (or
// ignore) Data before returning.
func ReadAr(r io.Reader, fn func(*ArEntry) error) error {
	br := bufio.NewReader(r)
	magic := make([]byte, 8)
	if _, err := io.ReadFull(br, magic); err != nil || string(magic) != "!<arch>\n" {
		return errors.New("not an ar archive")
	}
	hdr := make([]byte, 60)
	for {
		if _, err := io.ReadFull(br, hdr); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		name := strings.TrimRight(strings.TrimSpace(string(hdr[0:16])), "/")
		size, err := strconv.ParseInt(strings.TrimSpace(string(hdr[48:58])), 10, 64)
		if err != nil {
			return fmt.Errorf("ar: bad size for %q", name)
		}
		lr := &io.LimitedReader{R: br, N: size}
		if err := fn(&ArEntry{Name: name, Size: size, Data: lr}); err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, lr); err != nil {
			return err
		}
		if size%2 == 1 {
			br.ReadByte()
		}
	}
}

// ---------------------------------------------------------------- cpio (newc)

// CpioEntry is a member of a newc/crc cpio archive.
type CpioEntry struct {
	Name     string
	Mode     uint32
	Size     int64
	Nlink    uint32
	Ino      uint32
	Linkname string
	Data     io.Reader
}

// ReadCpio iterates a "070701"/"070702" cpio stream.
func ReadCpio(r io.Reader, fn func(*CpioEntry) error) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var off int64
	skip := func(n int64) error {
		_, err := io.CopyN(io.Discard, br, n)
		off += n
		return err
	}
	pad := func() error {
		if m := off % 4; m != 0 {
			return skip(4 - m)
		}
		return nil
	}
	hdr := make([]byte, 110)
	for {
		if _, err := io.ReadFull(br, hdr); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		off += 110
		if m := string(hdr[:6]); m != "070701" && m != "070702" {
			return fmt.Errorf("cpio: bad magic %q", m)
		}
		field := func(i int) uint32 {
			v, _ := strconv.ParseUint(string(hdr[6+i*8:14+i*8]), 16, 32)
			return uint32(v)
		}
		ino, mode, nlink, fsize, namesize := field(0), field(1), field(4), field(6), field(11)
		nameb := make([]byte, namesize)
		if _, err := io.ReadFull(br, nameb); err != nil {
			return err
		}
		off += int64(namesize)
		if err := pad(); err != nil {
			return err
		}
		name := strings.TrimRight(string(nameb), "\x00")
		if name == "TRAILER!!!" {
			return nil
		}
		e := &CpioEntry{Name: name, Mode: mode, Size: int64(fsize), Nlink: nlink, Ino: ino}
		if mode&0o170000 == 0o120000 { // symlink: data is target
			lb := make([]byte, fsize)
			if _, err := io.ReadFull(br, lb); err != nil {
				return err
			}
			off += int64(fsize)
			e.Linkname = string(lb)
			e.Data = bytes.NewReader(nil)
			if err := fn(e); err != nil {
				return err
			}
		} else {
			lr := &io.LimitedReader{R: br, N: int64(fsize)}
			e.Data = lr
			if err := fn(e); err != nil {
				return err
			}
			rest := lr.N
			off += int64(fsize) - rest
			if err := skip(rest); err != nil {
				return err
			}
		}
		if err := pad(); err != nil {
			return err
		}
	}
}

// ---------------------------------------------------------------- external xz

var (
	xzOnce sync.Once
	xzPath string
)

// externalXZ decompresses through the system's xz (liblzma is ~3x faster
// than the pure-Go decoder) when it is installed. GETOD_PURE_GO=1 disables it.
func externalXZ(r io.Reader) (io.ReadCloser, bool) {
	xzOnce.Do(func() {
		if os.Getenv("GETOD_PURE_GO") != "" {
			return
		}
		for _, n := range []string{"xz", "unxz"} {
			if p, err := exec.LookPath(n); err == nil {
				xzPath = p
				return
			}
		}
	})
	if xzPath == "" {
		return nil, false
	}
	cmd := exec.Command(xzPath, "-dc")
	if filepath.Base(xzPath) == "unxz" {
		cmd = exec.Command(xzPath, "-c")
	}
	cmd.Stdin = r
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, false
	}
	return &procReader{r: out, cmd: cmd, stderr: &stderr}, true
}

type procReader struct {
	r      io.ReadCloser
	cmd    *exec.Cmd
	stderr *bytes.Buffer
	done   bool
	err    error
}

func (p *procReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if err == io.EOF && !p.done {
		p.done = true
		if werr := p.cmd.Wait(); werr != nil {
			p.err = fmt.Errorf("xz: %v: %s", werr, strings.TrimSpace(p.stderr.String()))
			return n, p.err
		}
	}
	return n, err
}

func (p *procReader) Close() error {
	if !p.done {
		p.done = true
		p.r.Close()
		p.cmd.Process.Kill()
		p.cmd.Wait()
	}
	return nil
}
