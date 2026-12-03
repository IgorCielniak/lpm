package deb

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/IgorCielniak/getod/internal/archive"
	"github.com/IgorCielniak/getod/internal/pkg"
)

var errStop = errors.New("stop")

// ReadPackage reads the control file of a .deb (the same fields the
// Packages index carries).
func (Backend) ReadPackage(file string) (*pkg.Package, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var control []byte
	err = archive.ReadAr(f, func(e *archive.ArEntry) error {
		if !strings.HasPrefix(e.Name, "control.tar") {
			return nil
		}
		c, err := archive.ReadTarFiles(e.Data, func(n string) bool { return n == "control" })
		if err != nil {
			return fmt.Errorf("control: %w", err)
		}
		control = c["control"]
		return errStop
	})
	if err != nil && !errors.Is(err, errStop) {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if control == nil {
		return nil, fmt.Errorf("%s: no control file", file)
	}
	var p *pkg.Package
	ParseStanzas(bytes.NewReader(control), func(s Stanza) {
		if p == nil {
			s["Filename"] = filepath.Base(file)
			p = stanzaToPkg(s)
		}
	})
	if p == nil || p.Version == "" {
		return nil, fmt.Errorf("%s: incomplete control file", file)
	}
	if fi, err := os.Stat(file); err == nil {
		p.Size = fi.Size()
	}
	return p, nil
}
