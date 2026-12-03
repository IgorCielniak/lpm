package pkg

// lix is getod's on-disk index format. It is memory-mapped and read lazily:
// opening costs one mmap, a lookup is a binary search plus decoding just the
// records it touches, and search scans names and descriptions in place.
//
// Layout (little endian):
//
//	magic "LPMIX\x02\n"
//	header: u32 fields + 4 length-prefixed strings (source backend flavor arch) + i64 updated
//	strings: u32 count, u32 offsets[count+1], bytes
//	records: u32 count, u32 offsets[count+1], bytes (varint-encoded packages)
//	names:    u32 count, entries {name, first, count, version, desc} (u32 each), sorted by name
//	provides: u32 slots (power of two), slots {name, start, count} as an
//	          open-addressing hash table (FNV-1a, linear probing; count 0 =
//	          empty), then u32 count, record ids
//	essential: u32 count, record ids
//	search:   u32 offsets[names+1] into a blob of "name\0description\n" per
//	          names-table entry, ASCII lower-cased, then the blob itself
//
// Records of one name are adjacent and newest first, so Lookup returns a
// slice range.

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/IgorCielniak/getod/internal/version"
)

// lixMagic is "LPMIX", the format version, "\n". Versions only ever append
// sections, so a reader accepts every version from lixMinVersion on.
var lixMagic = []byte("LPMIX\x04\n")

const lixMinVersion = 3

type lixWriter struct {
	buf  []byte
	ids  map[string]uint32
	strs []string
	// filled by record for the package just encoded
	head [3]uint32 // name, version, description ids
	keys []uint32  // provide-name and absolute file path ids
}

func (w *lixWriter) sid(s string) uint32 {
	if s == "" {
		return 0 // the empty string is always id 0
	}
	if id, ok := w.ids[s]; ok {
		return id
	}
	id := uint32(len(w.strs))
	w.ids[s] = id
	w.strs = append(w.strs, s)
	return id
}

func putU32(b []byte, v uint32) []byte { return binary.LittleEndian.AppendUint32(b, v) }

func (w *lixWriter) uv(v uint64)  { w.buf = binary.AppendUvarint(w.buf, v) }
func (w *lixWriter) str(s string) { w.uv(uint64(w.sid(s))) }
func (w *lixWriter) strs_(l []string) {
	w.uv(uint64(len(l)))
	for _, s := range l {
		w.str(s)
	}
}

var opCode = map[version.Op]byte{version.Any: 0, version.EQ: 1, version.LT: 2, version.LE: 3, version.GT: 4, version.GE: 5, version.NE: 6, version.Fuz: 7}
var codeOp = []version.Op{version.Any, version.EQ, version.LT, version.LE, version.GT, version.GE, version.NE, version.Fuz}

func (w *lixWriter) cons(l []version.Constraint) {
	w.uv(uint64(len(l)))
	for _, c := range l {
		w.str(c.Name)
		w.buf = append(w.buf, opCode[c.Op])
		w.str(c.Version)
		w.str(c.Arch)
	}
}

func (w *lixWriter) record(p *Package) {
	for i, s := range [...]string{p.Name, p.Version, p.Arch, p.Source, p.Repo, p.Description, p.URL, p.License,
		p.Maintainer, p.Section, p.Filename, p.BaseURL, p.Checksum, p.Priority, p.Origin, p.MultiArch, p.Signature} {
		id := w.sid(s)
		w.uv(uint64(id))
		switch i {
		case 0:
			w.head[0] = id
		case 1:
			w.head[1] = id
		case 5:
			w.head[2] = id
		}
	}
	w.strs_(p.Groups)
	w.uv(uint64(p.Size))
	w.uv(uint64(p.InstalledSize))
	if p.Essential {
		w.buf = append(w.buf, 1)
	} else {
		w.buf = append(w.buf, 0)
	}
	w.uv(uint64(len(p.Depends)))
	for _, d := range p.Depends {
		w.cons(d)
	}
	w.keys = w.keys[:0]
	w.uv(uint64(len(p.Provides)))
	for _, c := range p.Provides {
		id := w.sid(c.Name)
		w.keys = append(w.keys, id)
		w.uv(uint64(id))
		w.buf = append(w.buf, opCode[c.Op])
		w.str(c.Version)
		w.str(c.Arch)
	}
	w.cons(p.Conflicts)
	w.cons(p.Replaces)
	w.uv(uint64(len(p.Files)))
	for _, f := range p.Files {
		id := w.sid(f)
		if strings.HasPrefix(f, "/") {
			w.keys = append(w.keys, id)
		}
		w.uv(uint64(id))
	}
}

// WriteLix writes ix to path atomically.
func WriteLix(ix *Index, path string) error {
	sch := version.ForBackend(ix.Backend)
	pkgs := append([]*Package(nil), ix.Packages...)
	sort.SliceStable(pkgs, func(i, j int) bool {
		if pkgs[i].Name != pkgs[j].Name {
			return pkgs[i].Name < pkgs[j].Name
		}
		return sch.Compare(pkgs[i].Version, pkgs[j].Version) > 0
	})
	w := &lixWriter{ids: make(map[string]uint32, len(pkgs)*4), buf: make([]byte, 0, len(pkgs)*96)}
	w.strs, w.ids[""] = append(w.strs, ""), 0 // id 0 is the empty string
	// one pass: encode records, and collect the names table (one entry per
	// name, pointing at its newest record), the provides (one (key, record)
	// pair per distinct key of each package) and the essential packages
	type nameEnt struct{ name, first, count, ver, desc uint32 }
	type provPair struct{ k, r uint32 }
	recOff := make([]uint32, 0, len(pkgs)+1)
	names := make([]nameEnt, 0, len(pkgs))
	pairs := make([]provPair, 0, len(pkgs)*4)
	var essential []uint32
	for i, p := range pkgs {
		recOff = append(recOff, uint32(len(w.buf)))
		w.record(p)
		first := i == 0 || pkgs[i-1].Name != p.Name
		if first {
			names = append(names, nameEnt{w.head[0], uint32(i), 1, w.head[1], w.head[2]})
			if p.Essential {
				essential = append(essential, uint32(i))
			}
		} else {
			names[len(names)-1].count++
		}
		slices.Sort(w.keys)
		for _, k := range slices.Compact(w.keys) {
			pairs = append(pairs, provPair{k, uint32(i)})
		}
	}
	recOff = append(recOff, uint32(len(w.buf)))
	recData := w.buf
	// group the pairs by key (in order of first appearance; records stay
	// in order within a key) with a counting sort
	const unused = ^uint32(0)
	slot := make([]uint32, len(w.strs))
	for i := range slot {
		slot[i] = unused
	}
	var distinct []uint32
	for _, pr := range pairs {
		if slot[pr.k] == unused {
			slot[pr.k] = uint32(len(distinct))
			distinct = append(distinct, pr.k)
		}
	}
	start := make([]uint32, len(distinct)+1)
	for _, pr := range pairs {
		start[slot[pr.k]+1]++
	}
	for i := 1; i < len(start); i++ {
		start[i] += start[i-1]
	}
	groupStart := append([]uint32(nil), start[:len(distinct)]...)
	sorted := make([]provPair, len(pairs))
	for _, pr := range pairs {
		g := slot[pr.k]
		sorted[start[g]] = pr
		start[g]++
	}
	pairs = sorted
	nslots := 1
	for nslots < 2*len(distinct) {
		nslots <<= 1
	}
	table := make([]uint32, 3*nslots)
	for g, k := range distinct {
		h := fnv1a(w.strs[k]) & uint64(nslots-1)
		for table[3*h+2] != 0 {
			h = (h + 1) & uint64(nslots-1)
		}
		cnt := uint32(len(pairs))
		if g+1 < len(distinct) {
			cnt = groupStart[g+1]
		}
		table[3*h], table[3*h+1], table[3*h+2] = k, groupStart[g], cnt-groupStart[g]
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	out := bufio.NewWriterSize(f, 1<<20)
	var scratch [8]byte
	u := func(v uint32) {
		binary.LittleEndian.PutUint32(scratch[:4], v)
		out.Write(scratch[:4])
	}
	out.Write(lixMagic)
	for _, s := range []string{ix.Source, ix.Backend, ix.Flavor, ix.Arch} {
		u(uint32(len(s)))
		out.WriteString(s)
	}
	binary.LittleEndian.PutUint64(scratch[:], uint64(ix.Updated.UnixNano()))
	out.Write(scratch[:8])
	// strings
	u(uint32(len(w.strs)))
	off := uint32(0)
	for _, s := range w.strs {
		u(off)
		off += uint32(len(s))
	}
	u(off)
	for _, s := range w.strs {
		out.WriteString(s)
	}
	// records
	u(uint32(len(pkgs)))
	for _, o := range recOff {
		u(o)
	}
	out.Write(recData)
	// names (pkgs are sorted by name, so this table is too)
	u(uint32(len(names)))
	for _, n := range names {
		u(n.name)
		u(n.first)
		u(n.count)
		u(n.ver)
		u(n.desc)
	}
	// provides: hash table, then the record list it indexes
	u(uint32(nslots))
	for _, x := range table {
		u(x)
	}
	u(uint32(len(pairs)))
	for _, pr := range pairs {
		u(pr.r)
	}
	// essential
	u(uint32(len(essential)))
	for _, r := range essential {
		u(r)
	}
	// search blob
	var blob []byte
	soff := make([]uint32, 0, len(names)+1)
	for _, n := range names {
		soff = append(soff, uint32(len(blob)))
		blob = appendLower(blob, w.strs[n.name])
		blob = append(blob, 0)
		blob = appendLower(blob, w.strs[n.desc])
		blob = append(blob, '\n')
	}
	soff = append(soff, uint32(len(blob)))
	for _, o := range soff {
		u(o)
	}
	out.Write(blob)
	if err := out.Flush(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------------------------------------------------------------- reader

type lixView struct {
	data      []byte
	strOff    []byte // (n+1) u32
	strData   []byte
	nRec      int
	recOff    []byte
	recData   []byte
	nNames    int
	names     []byte // 20 bytes each
	nProv     int
	prov      []byte // hash table: nProv slots of 12 bytes
	provList  []byte
	essential []byte
	version   byte
	searchOff []byte // (nNames+1) u32 offsets into search
	search    []byte // lower-cased "name\0desc\n" per names-table entry

	mu    sync.Mutex
	cache map[uint32]*Package
}

func u32(b []byte, i int) uint32 { return binary.LittleEndian.Uint32(b[i*4:]) }

// str returns string id i without copying (the mapping lives as long as
// the process).
func (v *lixView) str(i uint32) string {
	a, e := binary.LittleEndian.Uint32(v.strOff[i*4:]), binary.LittleEndian.Uint32(v.strOff[i*4+4:])
	if a == e {
		return ""
	}
	return unsafe.String(&v.strData[a], int(e-a))
}

var errBadLix = errors.New("corrupt index (run getod update --force)")

// OpenLix maps an index file.
func OpenLix(path string) (*Index, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.Size() < int64(len(lixMagic))+40 {
		return nil, errBadLix
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, int(fi.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		data, err = os.ReadFile(path) // no mmap (unusual filesystems)
		if err != nil {
			return nil, err
		}
	}
	ix, err := parseLix(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return ix, nil
}

func parseLix(data []byte) (ix *Index, err error) {
	defer func() {
		if recover() != nil {
			ix, err = nil, errBadLix
		}
	}()
	if len(data) < len(lixMagic) || !bytes.HasPrefix(data, lixMagic[:5]) || data[6] != '\n' ||
		data[5] < lixMinVersion || data[5] > lixMagic[5] {
		return nil, errBadLix
	}
	ver := data[5]
	p := len(lixMagic)
	readStr := func() string {
		n := int(binary.LittleEndian.Uint32(data[p:]))
		s := string(data[p+4 : p+4+n])
		p += 4 + n
		return s
	}
	ix = &Index{}
	ix.Source, ix.Backend, ix.Flavor, ix.Arch = readStr(), readStr(), readStr(), readStr()
	ix.Updated = time.Unix(0, int64(binary.LittleEndian.Uint64(data[p:])))
	p += 8
	v := &lixView{data: data, cache: map[uint32]*Package{}}
	n := int(binary.LittleEndian.Uint32(data[p:]))
	p += 4
	v.strOff = data[p : p+(n+1)*4]
	p += (n + 1) * 4
	total := int(binary.LittleEndian.Uint32(v.strOff[n*4:]))
	v.strData = data[p : p+total]
	p += total
	v.nRec = int(binary.LittleEndian.Uint32(data[p:]))
	p += 4
	v.recOff = data[p : p+(v.nRec+1)*4]
	p += (v.nRec + 1) * 4
	rtotal := int(binary.LittleEndian.Uint32(v.recOff[v.nRec*4:]))
	v.recData = data[p : p+rtotal]
	p += rtotal
	v.nNames = int(binary.LittleEndian.Uint32(data[p:]))
	p += 4
	v.names = data[p : p+v.nNames*20]
	p += v.nNames * 20
	v.nProv = int(binary.LittleEndian.Uint32(data[p:]))
	p += 4
	if v.nProv&(v.nProv-1) != 0 {
		return nil, errBadLix
	}
	v.prov = data[p : p+v.nProv*12]
	p += v.nProv * 12
	nl := int(binary.LittleEndian.Uint32(data[p:]))
	p += 4
	v.provList = data[p : p+nl*4]
	p += nl * 4
	ne := int(binary.LittleEndian.Uint32(data[p:]))
	p += 4
	v.essential = data[p : p+ne*4]
	p += ne * 4
	if ver >= 4 {
		v.searchOff = data[p : p+(v.nNames+1)*4]
		p += (v.nNames + 1) * 4
		v.search = data[p : p+int(u32(v.searchOff, v.nNames))]
	}
	v.version = ver
	ix.view = v
	return ix, nil
}

// OldFormat reports whether ix was read from an index file written in an
// older (still readable) format version; rewriting it enables newer sections.
func (ix *Index) OldFormat() bool { return ix.view != nil && ix.view.version < lixMagic[5] }

type recReader struct {
	v *lixView
	b []byte
	p int
}

func (r *recReader) uv() uint64 {
	x, n := binary.Uvarint(r.b[r.p:])
	r.p += n
	return x
}
func (r *recReader) str() string { return r.v.str(uint32(r.uv())) }
func (r *recReader) strs() []string {
	n := int(r.uv())
	if n == 0 {
		return nil
	}
	out := make([]string, n)
	for i := range out {
		out[i] = r.str()
	}
	return out
}
func (r *recReader) cons() []version.Constraint {
	n := int(r.uv())
	if n == 0 {
		return nil
	}
	out := make([]version.Constraint, n)
	for i := range out {
		out[i].Name = r.str()
		op := r.b[r.p]
		r.p++
		if int(op) < len(codeOp) {
			out[i].Op = codeOp[op]
		}
		out[i].Version = r.str()
		out[i].Arch = r.str()
	}
	return out
}

// record decodes record i (cached, so pointers stay stable for the solver).
func (v *lixView) record(i uint32) *Package {
	v.mu.Lock()
	defer v.mu.Unlock()
	if p := v.cache[i]; p != nil {
		return p
	}
	a, e := binary.LittleEndian.Uint32(v.recOff[i*4:]), binary.LittleEndian.Uint32(v.recOff[i*4+4:])
	r := &recReader{v: v, b: v.recData[a:e]}
	p := &Package{}
	f := []*string{&p.Name, &p.Version, &p.Arch, &p.Source, &p.Repo, &p.Description, &p.URL, &p.License,
		&p.Maintainer, &p.Section, &p.Filename, &p.BaseURL, &p.Checksum, &p.Priority, &p.Origin, &p.MultiArch, &p.Signature}
	for _, s := range f {
		*s = r.str()
	}
	p.Groups = r.strs()
	p.Size = int64(r.uv())
	p.InstalledSize = int64(r.uv())
	p.Essential = r.b[r.p] == 1
	r.p++
	nd := int(r.uv())
	if nd > 0 {
		p.Depends = make([]Dep, nd)
		for j := range p.Depends {
			p.Depends[j] = r.cons()
		}
	}
	p.Provides = r.cons()
	p.Conflicts = r.cons()
	p.Replaces = r.cons()
	p.Files = r.strs()
	v.cache[i] = p
	return p
}

// findName returns the names-table position of name, or -1.
func (v *lixView) findName(name string) int {
	i := sort.Search(v.nNames, func(i int) bool { return v.str(u32(v.names, i*5)) >= name })
	if i < v.nNames && v.str(u32(v.names, i*5)) == name {
		return i
	}
	return -1
}

func (v *lixView) lookup(name string) []*Package {
	i := v.findName(name)
	if i < 0 {
		return nil
	}
	first, count := u32(v.names, i*5+1), u32(v.names, i*5+2)
	out := make([]*Package, count)
	for k := uint32(0); k < count; k++ {
		out[k] = v.record(first + k)
	}
	return out
}

func fnv1a(s string) uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}

func (v *lixView) providers(name string) []*Package {
	if v.nProv == 0 {
		return nil
	}
	mask := v.nProv - 1
	i := int(fnv1a(name) & uint64(mask))
	for {
		if u32(v.prov, i*3+2) == 0 {
			return nil // empty slot: not present
		}
		if v.str(u32(v.prov, i*3)) == name {
			break
		}
		i = (i + 1) & mask
	}
	start, count := u32(v.prov, i*3+1), u32(v.prov, i*3+2)
	out := make([]*Package, count)
	for k := uint32(0); k < count; k++ {
		out[k] = v.record(u32(v.provList, int(start+k)))
	}
	return out
}

// EachName calls fn with every package name, its newest version and that
// version's description, without decoding records. fn returns false to stop.
func (ix *Index) EachName(fn func(name, version, desc string) bool) {
	if v := ix.view; v != nil {
		for i := 0; i < v.nNames; i++ {
			if !fn(v.str(u32(v.names, i*5)), v.str(u32(v.names, i*5+3)), v.str(u32(v.names, i*5+4))) {
				return
			}
		}
		return
	}
	if ix.byName == nil {
		ix.Build()
	}
	names := make([]string, 0, len(ix.byName))
	for n := range ix.byName {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := ix.byName[n][0]
		if !fn(n, p.Version, p.Description) {
			return
		}
	}
}

// EachPrefix calls fn for every package name starting with prefix, in
// sorted order, until fn returns false. The name may point into the mapped
// index: clone it to keep it.
func (ix *Index) EachPrefix(prefix string, fn func(name string) bool) {
	if v := ix.view; v != nil {
		i := sort.Search(v.nNames, func(i int) bool { return v.str(u32(v.names, i*5)) >= prefix })
		for ; i < v.nNames; i++ {
			n := v.str(u32(v.names, i*5))
			if !strings.HasPrefix(n, prefix) || !fn(n) {
				return
			}
		}
		return
	}
	ix.EachName(func(n, _, _ string) bool {
		if !strings.HasPrefix(n, prefix) {
			return n < prefix
		}
		return fn(n)
	})
}

// Len is the number of packages (all versions).
func (ix *Index) Len() int {
	if ix.view != nil {
		return ix.view.nRec
	}
	return len(ix.Packages)
}

// HasName reports whether a package is called name.
func (ix *Index) HasName(name string) bool {
	if ix.view != nil {
		return ix.view.findName(name) >= 0
	}
	return len(ix.Lookup(name)) > 0
}

// All returns every package (decoding the whole index if lazily loaded).
func (ix *Index) All() []*Package {
	if ix.view == nil {
		return ix.Packages
	}
	if ix.Packages == nil || len(ix.Packages) != ix.view.nRec {
		ix.Packages = make([]*Package, ix.view.nRec)
		for i := range ix.Packages {
			ix.Packages[i] = ix.view.record(uint32(i))
		}
	}
	return ix.Packages
}

// Essentials returns the newest version of every essential package.
func (ix *Index) Essentials() []*Package {
	if v := ix.view; v != nil {
		out := make([]*Package, len(v.essential)/4)
		for i := range out {
			out[i] = v.record(u32(v.essential, i))
		}
		return out
	}
	var out []*Package
	for _, p := range ix.Packages {
		if p.Essential && ix.Newest(p.Name) == p {
			out = append(out, p)
		}
	}
	return out
}

func appendLower(b []byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 32
		} else if c == '\n' || c == 0 {
			c = ' ' // keep entry separators unambiguous
		}
		b = append(b, c)
	}
	return b
}

// EachMatch calls fn for every package name whose name or newest
// description contains q, ignoring ASCII case (q must be lower case), with
// the newest version. A lazily loaded index answers with one scan of a
// contiguous lower-cased blob. fn returns false to stop.
func (ix *Index) EachMatch(q string, fn func(name, version, desc string) bool) {
	v := ix.view
	if v == nil || v.search == nil || strings.ContainsAny(q, "\x00\n") { // no blob, or separators in q: compare per entry
		ix.EachName(func(name, ver, desc string) bool {
			if containsLower(name, q) || containsLower(desc, q) {
				return fn(name, ver, desc)
			}
			return true
		})
		return
	}
	if q == "" {
		ix.EachName(fn)
		return
	}
	blob := unsafe.String(unsafe.SliceData(v.search), len(v.search))
	rare := rarestByte(q)
	for pos := 0; pos < len(blob); {
		k := indexAnchored(blob[pos:], q, rare)
		if k < 0 {
			return
		}
		hit := pos + k
		// the entry containing the hit: last offset <= hit
		i := sort.Search(v.nNames, func(i int) bool { return int(u32(v.searchOff, i+1)) > hit })
		if i >= v.nNames {
			return
		}
		if !fn(v.str(u32(v.names, i*5)), v.str(u32(v.names, i*5+3)), v.str(u32(v.names, i*5+4))) {
			return
		}
		pos = int(u32(v.searchOff, i+1)) // continue with the next entry
	}
}

func containsLower(s, q string) bool {
	if len(q) > len(s) {
		return false
	}
	for i := 0; i+len(q) <= len(s); i++ {
		j := 0
		for ; j < len(q); j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 32
			}
			if c != q[j] {
				break
			}
		}
		if j == len(q) {
			return true
		}
	}
	return false
}

// byteRank orders bytes by how common they are in package names and
// descriptions (higher = more common), roughly English letter frequency.
var byteRank = func() (r [256]byte) {
	for i := range r {
		r[i] = 1 // punctuation, digits, non-ASCII: rare
	}
	common := " etaoinsrlcdhupmgfy-bwvk.x0123456789jqz" // most common first
	for i := 0; i < len(common); i++ {
		r[common[i]] = byte(255 - i)
	}
	return r
}()

// rarestByte returns the position of q's least common byte.
func rarestByte(q string) int {
	k := 0
	for i := 1; i < len(q); i++ {
		if byteRank[q[i]] < byteRank[q[k]] {
			k = i
		}
	}
	return k
}

// indexAnchored is strings.Index(s, q), searching for q[k] (a rare byte)
// with the vectorized IndexByte and verifying around it.
func indexAnchored(s, q string, k int) int {
	c := q[k]
	for i := k; i < len(s); {
		j := strings.IndexByte(s[i:], c)
		if j < 0 {
			return -1
		}
		i += j
		if start := i - k; start+len(q) <= len(s) && s[start:start+len(q)] == q {
			return start
		}
		i++
	}
	return -1
}
