package rpm

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/IgorCielniak/getod/internal/pkg"
	"github.com/IgorCielniak/getod/internal/version"
)

// Main header tags read from local .rpm files.
const (
	tagName           = 1000
	tagVersion        = 1001
	tagRelease        = 1002
	tagEpoch          = 1003
	tagSummary        = 1004
	tagSize           = 1009
	tagLicense        = 1014
	tagPackager       = 1015
	tagGroup          = 1016
	tagURL            = 1020
	tagArch           = 1022
	tagSourceRPM      = 1044
	tagProvideName    = 1047
	tagRequireFlags   = 1048
	tagRequireName    = 1049
	tagRequireVersion = 1050
	tagConflictFlags  = 1053
	tagConflictName   = 1054
	tagConflictVer    = 1055
	tagObsoleteName   = 1090
	tagProvideFlags   = 1112
	tagProvideVersion = 1113
	tagObsoleteFlags  = 1114
	tagObsoleteVer    = 1115
	tagDirIndexes     = 1116
	tagBaseNames      = 1117
	tagDirNames       = 1118
	tagLongSize       = 5009

	senseLess    = 0x02
	senseGreater = 0x04
	senseEqual   = 0x08
	senseRpmlib  = 1 << 24
)

// ReadPackage reads the main header of an .rpm.
func (Backend) ReadPackage(file string) (*pkg.Package, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 64*1024)
	lead := make([]byte, 96)
	if _, err := io.ReadFull(br, lead); err != nil || lead[0] != 0xed || lead[1] != 0xab {
		return nil, fmt.Errorf("%s: not an rpm", file)
	}
	if _, _, err := readHeader(br, true); err != nil {
		return nil, fmt.Errorf("%s: signature header: %w", file, err)
	}
	h, _, err := readHeader(br, false)
	if err != nil {
		return nil, fmt.Errorf("%s: header: %w", file, err)
	}
	p := headerToPkg(h)
	if p.Name == "" || p.Version == "" {
		return nil, fmt.Errorf("%s: incomplete header", file)
	}
	p.Filename = filepath.Base(file)
	if fi, err := os.Stat(file); err == nil {
		p.Size = fi.Size()
	}
	return p, nil
}

// headerToPkg maps an rpm header onto the fields primary.xml carries.
func headerToPkg(h *header) *pkg.Package {
	epoch := ""
	if e, ok := h.int32v(tagEpoch); ok {
		epoch = strconv.Itoa(int(e))
	}
	p := &pkg.Package{
		Name: h.str(tagName), Arch: h.str(tagArch), Version: evr(epoch, h.str(tagVersion), h.str(tagRelease)),
		Description: h.str(tagSummary), URL: h.str(tagURL), Maintainer: h.str(tagPackager),
		License: h.str(tagLicense), Section: h.str(tagGroup),
	}
	if n, ok := h.int64v(tagLongSize); ok {
		p.InstalledSize = n
	} else if n, ok := h.int32v(tagSize); ok {
		p.InstalledSize = int64(uint32(n))
	}
	if s := h.str(tagSourceRPM); s != "" {
		p.Origin = strings.TrimSuffix(s, ".src.rpm")
	}
	p.Provides = h.deps(tagProvideName, tagProvideFlags, tagProvideVersion)
	seen := map[string]bool{}
	names, flags, vers := h.strs(tagRequireName), h.int32s(tagRequireFlags), h.strs(tagRequireVersion)
	for i, n := range names {
		fl := at(flags, i)
		if fl&senseRpmlib != 0 || strings.HasPrefix(n, "rpmlib(") || seen[n] {
			continue
		}
		seen[n] = true
		if strings.HasPrefix(n, "(") {
			p.Depends = append(p.Depends, richDep(n)...)
			continue
		}
		p.Depends = append(p.Depends, pkg.Dep{atom(n, fl, atS(vers, i))})
	}
	p.Conflicts = h.deps(tagConflictName, tagConflictFlags, tagConflictVer)
	p.Replaces = h.deps(tagObsoleteName, tagObsoleteFlags, tagObsoleteVer)
	dirs, idx := h.strs(tagDirNames), h.int32s(tagDirIndexes)
	for i, b := range h.strs(tagBaseNames) {
		if d := at(idx, i); int(d) < len(dirs) && d >= 0 {
			p.Files = append(p.Files, dirs[d]+b)
		}
	}
	return p
}

func (h *header) deps(nameTag, flagTag, verTag int32) []version.Constraint {
	names, flags, vers := h.strs(nameTag), h.int32s(flagTag), h.strs(verTag)
	var out []version.Constraint
	for i, n := range names {
		out = append(out, atom(n, at(flags, i), atS(vers, i)))
	}
	return out
}

func at(l []int32, i int) int32 {
	if i < len(l) {
		return l[i]
	}
	return 0
}

func atS(l []string, i int) string {
	if i < len(l) {
		return l[i]
	}
	return ""
}

// atom builds a constraint from an rpm dependency triple.
func atom(name string, flags int32, ver string) version.Constraint {
	c := version.Constraint{Name: name}
	if ver == "" {
		return c
	}
	switch flags & (senseLess | senseGreater | senseEqual) {
	case senseEqual:
		c.Op = version.EQ
	case senseLess:
		c.Op = version.LT
	case senseLess | senseEqual:
		c.Op = version.LE
	case senseGreater:
		c.Op = version.GT
	case senseGreater | senseEqual:
		c.Op = version.GE
	default:
		return c
	}
	c.Version = ver
	return c
}

// int32s returns every value of an INT32 array tag.
func (h *header) int32s(tag int32) []int32 {
	e, ok := h.entries[tag]
	if !ok || e.typ != 4 || e.off < 0 || e.count < 0 || int(e.off)+4*int(e.count) > len(h.data) {
		return nil
	}
	out := make([]int32, e.count)
	for i := range out {
		out[i] = int32(binary.BigEndian.Uint32(h.data[int(e.off)+4*i:]))
	}
	return out
}

// int64v returns the first value of an INT64 tag.
func (h *header) int64v(tag int32) (int64, bool) {
	e, ok := h.entries[tag]
	if !ok || e.typ != 5 || e.off < 0 || int(e.off)+8 > len(h.data) {
		return 0, false
	}
	return int64(binary.BigEndian.Uint64(h.data[e.off:])), true
}
