package store

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/IgorCielniak/getod/internal/archive"
)

// ensureShell makes /bin/sh exist: some distros (Void, Arch) manage it as an
// alternative or a separate package that may not be installed yet.
func (s *Store) ensureShell() {
	if p, err := archive.ResolveAll(s.Root, "bin/sh"); err == nil && fileExists(p) {
		return
	}
	for _, cand := range []string{"usr/bin/dash", "bin/dash", "usr/bin/bash", "bin/bash", "bin/busybox", "usr/bin/busybox"} {
		if p, err := archive.ResolveAll(s.Root, cand); err == nil && fileExists(p) {
			dst, err := archive.Resolve(s.Root, "bin/sh")
			if err != nil {
				return
			}
			os.MkdirAll(filepath.Dir(dst), 0o755)
			os.Remove(dst)
			os.Symlink("/"+cand, dst)
			return
		}
	}
}

type account struct {
	kind, name, id, gecos, home, shell string
}

// parseSysusers reads systemd sysusers.d entries ("u", "g" lines).
func parseSysusers(path string) []account {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []account
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := splitQuoted(strings.TrimSpace(sc.Text()))
		if len(fs) < 2 || strings.HasPrefix(fs[0], "#") {
			continue
		}
		a := account{kind: strings.TrimSuffix(fs[0], "!"), name: fs[1], id: "-", home: "/", shell: "/usr/sbin/nologin"}
		if len(fs) > 2 {
			a.id = fs[2]
		}
		if len(fs) > 3 && fs[3] != "-" {
			a.gecos = fs[3]
		}
		if len(fs) > 4 && fs[4] != "-" {
			a.home = fs[4]
		}
		if len(fs) > 5 && fs[5] != "-" {
			a.shell = fs[5]
		}
		if a.kind == "u" || a.kind == "g" {
			out = append(out, a)
		}
	}
	return out
}

func splitQuoted(s string) []string {
	var out []string
	var cur strings.Builder
	inQ := false
	for _, r := range s {
		switch {
		case r == '"':
			inQ = !inQ
		case (r == ' ' || r == '\t') && !inQ:
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func readIDs(path string) (names map[string]bool, ids map[int]bool, lines []string) {
	names, ids = map[string]bool{}, map[int]bool{}
	b, _ := os.ReadFile(path)
	for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		if l == "" {
			continue
		}
		lines = append(lines, l)
		f := strings.Split(l, ":")
		if len(f) > 2 {
			names[f[0]] = true
			if n, err := strconv.Atoi(f[2]); err == nil {
				ids[n] = true
			}
		}
	}
	return
}

// sysusers creates the users and groups declared in sysusers.d, which
// distros normally create with systemd-sysusers from a hook.
func (s *Store) sysusers() {
	var accts []account
	for _, d := range []string{"usr/lib/sysusers.d", "etc/sysusers.d"} {
		ents, _ := os.ReadDir(filepath.Join(s.Root, d))
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".conf") {
				accts = append(accts, parseSysusers(filepath.Join(s.Root, d, e.Name()))...)
			}
		}
	}
	if len(accts) == 0 {
		return
	}
	pw, gr := filepath.Join(s.Root, "etc/passwd"), filepath.Join(s.Root, "etc/group")
	uNames, uIDs, uLines := readIDs(pw)
	gNames, gIDs, gLines := readIDs(gr)
	gidOf := map[string]string{}
	for _, l := range gLines {
		if f := strings.Split(l, ":"); len(f) > 2 {
			gidOf[f[0]] = f[2]
		}
	}
	next := func(used map[int]bool) int {
		for i := 999; i > 100; i-- {
			if !used[i] {
				used[i] = true
				return i
			}
		}
		return 65000
	}
	changed := false
	addGroup := func(name, id string) string {
		if gNames[name] {
			return gidOf[name]
		}
		n, err := strconv.Atoi(id)
		if err != nil || gIDs[n] {
			n = next(gIDs)
		}
		gIDs[n] = true
		gNames[name] = true
		gidOf[name] = strconv.Itoa(n)
		gLines = append(gLines, fmt.Sprintf("%s:x:%d:", name, n))
		changed = true
		return gidOf[name]
	}
	for _, a := range accts {
		if a.kind == "g" {
			addGroup(a.name, a.id)
		}
	}
	for _, a := range accts {
		if a.kind != "u" || uNames[a.name] {
			continue
		}
		uid, gid := a.id, ""
		if i := strings.IndexByte(uid, ':'); i >= 0 {
			uid, gid = uid[:i], uid[i+1:]
		}
		n, err := strconv.Atoi(uid)
		if err != nil || uIDs[n] {
			n = next(uIDs)
		}
		uIDs[n] = true
		uNames[a.name] = true
		if gid == "" || gid == "-" {
			gid = addGroup(a.name, strconv.Itoa(n))
		} else if _, err := strconv.Atoi(gid); err != nil {
			gid = addGroup(gid, "-")
		}
		uLines = append(uLines, fmt.Sprintf("%s:x:%d:%s:%s:%s:%s", a.name, n, gid, a.gecos, a.home, a.shell))
		changed = true
	}
	if changed {
		os.WriteFile(pw, []byte(strings.Join(uLines, "\n")+"\n"), 0o644)
		os.WriteFile(gr, []byte(strings.Join(gLines, "\n")+"\n"), 0o644)
	}
}
