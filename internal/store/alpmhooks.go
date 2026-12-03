package store

import (
	"bufio"
	"bytes"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Arch packages leave cache regeneration (CA bundle, MIME database, GIO
// modules, pixbuf loaders, schemas, …) to pacman's transaction hooks in
// usr/share/libalpm/hooks. getod runs the matching PostTransaction hooks of a
// pacman store after the package scripts, like pacman does.

type alpmTrigger struct {
	ops     map[string]bool // Install, Upgrade, Remove
	pkgType bool            // Type = Package (else Path)
	targets []string
}

type alpmHook struct {
	name         string
	triggers     []alpmTrigger
	post         bool
	exec         string
	needsTargets bool
}

// hookChange is what a transaction did to one package.
type hookChange struct {
	pkg   string
	op    string // Install, Upgrade, Remove
	files []string
}

func parseALPMHook(name string, data []byte) *alpmHook {
	h := &alpmHook{name: name}
	var cur *alpmTrigger
	section := ""
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		if line[0] == '[' {
			section = strings.Trim(line, "[]")
			if section == "Trigger" {
				h.triggers = append(h.triggers, alpmTrigger{ops: map[string]bool{}})
				cur = &h.triggers[len(h.triggers)-1]
			}
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch section {
		case "Trigger":
			switch k {
			case "Operation":
				cur.ops[v] = true
			case "Type":
				cur.pkgType = v == "Package"
			case "Target":
				cur.targets = append(cur.targets, v)
			}
		case "Action":
			switch k {
			case "When":
				h.post = v == "PostTransaction"
			case "Exec":
				h.exec = v
			case "NeedsTargets":
				h.needsTargets = true
			}
		}
	}
	return h
}

// matchTargets applies alpm's target rules: patterns in order, a "!"
// pattern excludes what earlier ones matched.
func matchTargets(targets []string, s string) bool {
	ok := false
	for _, t := range targets {
		neg := strings.HasPrefix(t, "!")
		if m, _ := path.Match(strings.TrimPrefix(t, "!"), s); m {
			ok = !neg
		}
	}
	return ok
}

// matches returns the hook's targets hit by the changes (sorted, unique).
func (h *alpmHook) matches(changes []hookChange) []string {
	hit := map[string]bool{}
	for _, tr := range h.triggers {
		for _, c := range changes {
			if !tr.ops[c.op] {
				continue
			}
			if tr.pkgType {
				if matchTargets(tr.targets, c.pkg) {
					hit[c.pkg] = true
				}
				continue
			}
			for _, f := range c.files {
				if f = strings.TrimPrefix(f, "/"); matchTargets(tr.targets, f) {
					hit[f] = true
				}
			}
		}
	}
	out := make([]string, 0, len(hit))
	for t := range hit {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// skipHook: hooks that act on the host (services, udev, kernel modules) or
// that getod already runs itself (linker cache, fonts, schemas, locales,
// sysusers).
func skipHook(exec string) bool {
	for _, s := range []string{"systemd-hook", "systemctl", "udevadm", "depmod", "mkinitcpio", "dracut", "grub",
		"ldconfig", "fc-cache", "glib-compile-schemas", "locale-gen"} {
		if strings.Contains(exec, s) {
			return true
		}
	}
	return false
}

// alpmHookRuns returns the PostTransaction hooks of a pacman store that the
// changes trigger, in pacman's order (by file name; /etc overrides /usr).
func (s *Store) alpmHookRuns(changes []hookChange) []scriptRun {
	if s.Src.Backend != "pacman" || len(changes) == 0 {
		return nil
	}
	files := map[string]string{}
	for _, dir := range []string{"usr/share/libalpm/hooks", "etc/pacman.d/hooks"} {
		ents, _ := os.ReadDir(filepath.Join(s.Root, dir))
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".hook") {
				files[e.Name()] = filepath.Join(s.Root, dir, e.Name())
			}
		}
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []scriptRun
	for _, n := range names {
		data, err := os.ReadFile(files[n])
		if err != nil || len(data) == 0 { // an empty file in /etc masks the hook
			continue
		}
		h := parseALPMHook(strings.TrimSuffix(n, ".hook"), data)
		if !h.post || h.exec == "" || skipHook(h.exec) {
			continue
		}
		targets := h.matches(changes)
		if len(targets) == 0 {
			continue
		}
		body := "#!/bin/sh\n"
		if h.needsTargets {
			body += "printf '%s\\n' " + strings.Join(quoteAll(targets), " ") + " | " + h.exec + "\n"
		} else {
			body += h.exec + "\n"
		}
		out = append(out, scriptRun{label: "hook " + h.name, body: body})
	}
	return out
}

func quoteAll(v []string) []string {
	out := make([]string, len(v))
	for i, x := range v {
		out[i] = shq(x)
	}
	return out
}
