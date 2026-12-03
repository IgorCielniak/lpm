package gentoo

// Portage keeps one directory per installed package in /var/db/pkg
// (CATEGORY/PF): the build's metadata (the same files a GPKG carries in
// metadata.tar), CONTENTS (every installed path, with MD5 and mtime of
// files) and COUNTER. lpm writes that directory as part of the package, so
// Gentoo's own tools in a store (portage, equery, qlist, has_version in
// ebuilds) see what is installed, and removing or upgrading the package
// removes it.
//
// The ebuild's pkg_postinst, pkg_prerm and pkg_postrm phases become package
// scripts: bash sources the environment the package was built with
// (environment.bz2, which holds the ebuild's and its eclasses' functions)
// after a prelude defining the helpers portage itself provides (einfo,
// use, has_version, ver_test, …), then calls the phase function.
//
// pkg_preinst runs late: in the post-install script, right before
// pkg_postinst and in the same shell (eclasses such as xdg pass variables
// from one to the other), with ${D}/${ED} a hard-link image of the
// package's files made from CONTENTS; a die there only warns. pkg_config
// becomes a "config" script that lpm reconfigure runs.

import (
	"bytes"
	"compress/bzip2"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/backend"
	"github.com/IgorCielniak/lpm/internal/lazyre"
)

// vdbDir is the package's directory in /var/db/pkg, relative to the root.
func vdbDir(md map[string][]byte) string {
	cat, pf := mdValue(md, "CATEGORY"), mdValue(md, "PF")
	if cat == "" || pf == "" || strings.ContainsAny(cat+pf, "/\x00") || cat == ".." || pf == ".." {
		return ""
	}
	return "var/db/pkg/" + cat + "/" + pf
}

func mdValue(md map[string][]byte, k string) string {
	return strings.TrimSpace(string(md["metadata/"+k]))
}

// writeVDB writes the /var/db/pkg entry into root (the staging tree) for
// the image entries just extracted, and returns the entries it added.
func writeVDB(root string, md map[string][]byte, image []archive.Entry) ([]archive.Entry, error) {
	dir := vdbDir(md)
	if dir == "" {
		return nil, nil
	}
	contents, err := contentsFile(root, image)
	if err != nil {
		return nil, err
	}
	var out []archive.Entry
	parts := strings.Split(dir, "/")
	for i := range parts {
		out = append(out, archive.Entry{Path: strings.Join(parts[:i+1], "/"), Kind: archive.KDir})
	}
	if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
		return nil, err
	}
	files := map[string][]byte{"CONTENTS": contents, "COUNTER": []byte(fmt.Sprintf("%d\n", time.Now().Unix()))}
	for k, v := range md {
		name := strings.TrimPrefix(k, "metadata/")
		if name == k || name == "" || strings.Contains(name, "/") {
			continue
		}
		files[name] = v
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(root, dir, n), files[n], 0o644); err != nil {
			return nil, err
		}
		out = append(out, archive.Entry{Path: dir + "/" + n, Kind: archive.KFile})
	}
	return out, nil
}

// contentsFile renders CONTENTS: "dir /p", "obj /p <md5> <mtime>",
// "sym /p -> <target> <mtime>".
func contentsFile(root string, image []archive.Entry) ([]byte, error) {
	var b bytes.Buffer
	for _, e := range image {
		p := filepath.Join(root, e.Path)
		abs := "/" + strings.TrimPrefix(path.Clean("/"+e.Path), "/")
		switch e.Kind {
		case archive.KDir:
			fmt.Fprintf(&b, "dir %s\n", abs)
		case archive.KLink:
			t, err := os.Readlink(p)
			if err != nil {
				continue
			}
			fi, _ := os.Lstat(p)
			fmt.Fprintf(&b, "sym %s -> %s %d\n", abs, t, mtime(fi))
		case archive.KFile:
			f, err := os.Open(p)
			if err != nil {
				continue
			}
			h := md5.New()
			_, err = io.Copy(h, f)
			fi, _ := f.Stat()
			f.Close()
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(&b, "obj %s %s %d\n", abs, hex.EncodeToString(h.Sum(nil)), mtime(fi))
		}
	}
	return b.Bytes(), nil
}

func mtime(fi os.FileInfo) int64 {
	if fi == nil {
		return 0
	}
	return fi.ModTime().Unix()
}

// ebuildScripts turns the phases the ebuild defines into package scripts.
func ebuildScripts(md map[string][]byte) []backend.Script {
	envBz := md["metadata/environment.bz2"]
	if len(envBz) == 0 {
		return nil
	}
	defined := " " + mdValue(md, "DEFINED_PHASES") + " "
	has := func(ph string) bool { return strings.Contains(defined, " "+ph+" ") }
	var env []byte
	var out []backend.Script
	for _, ph := range []struct{ phase, fn, lpm, versionVar string }{
		{"postinst", "pkg_postinst", "post-install", "REPLACING_VERSIONS"},
		{"prerm", "pkg_prerm", "pre-remove", "REPLACED_BY_VERSION"},
		{"postrm", "pkg_postrm", "post-remove", "REPLACED_BY_VERSION"},
		{"config", "pkg_config", "config", ""},
	} {
		preinst := ph.phase == "postinst" && has("preinst")
		if !has(ph.phase) && !preinst {
			continue
		}
		if env == nil {
			b, err := io.ReadAll(bzip2.NewReader(bytes.NewReader(envBz)))
			if err != nil {
				return nil // a broken environment: no phases rather than half of one
			}
			// the builder's locale (en_US.utf8, …) is not in the store
			env = builderLocale().ReplaceAll(b, nil)
		}
		var s strings.Builder
		s.WriteString("#!/bin/bash\n# written by lpm: runs the ebuild's " + ph.fn + " the way portage would\n")
		fmt.Fprintf(&s, "EBUILD_PHASE=%s\nEBUILD_PHASE_FUNC=%s\n", ph.phase, ph.fn)
		if ph.versionVar != "" {
			fmt.Fprintf(&s, "%s=\"${1-}\"\n", ph.versionVar)
		}
		s.WriteString(ebuildPrelude)
		s.WriteString("\n# ---- the build environment\n")
		s.Write(env)
		s.WriteString("\n# ---- run the phase\n" + ebuildEpilogue)
		if preinst {
			s.WriteString(preinstRun)
		}
		if has(ph.phase) {
			fmt.Fprintf(&s, "if declare -F %s >/dev/null; then %s; fi\n", ph.fn, ph.fn)
		}
		out = append(out, backend.Script{Phase: ph.lpm, Body: s.String()})
	}
	return out
}

var builderLocale = lazyre.New(`(?m)^declare -[-a-zA-Z]* (?:LANG|LANGUAGE|LC_[A-Z]+)=.*\n`)

// ebuildPrelude defines what portage provides to phase functions. It uses
// bash builtins only (no coreutils needed) except ver_test (sort -V).
const ebuildPrelude = `
export ROOT=/ EROOT=/ EPREFIX= SYSROOT=/ ESYSROOT=/ BROOT= T=/tmp HOME=/tmp TMPDIR=/tmp
: "${__lpm_vdb:=/var/db/pkg}"
einfo() { printf ' * %s\n' "$*"; }
einfon() { printf ' * %s' "$*"; }
elog() { einfo "$@"; }
ewarn() { printf ' * %s\n' "$*" >&2; }
eerror() { printf ' * ERROR: %s\n' "$*" >&2; }
eqawarn() { :; }
ebegin() { einfo "$* ..."; }
eend() { local r=${1:-0}; shift; [[ $r == 0 ]] || ewarn "${*:-failed}"; return "$r"; }
die() { eerror "${CATEGORY}/${PF}: ${EBUILD_PHASE_FUNC}: $*"; exit 1; }
assert() { local s=("${PIPESTATUS[@]}") x; for x in "${s[@]}"; do [[ $x == 0 ]] || die "$@"; done; }
nonfatal() { "$@"; }
has() { local n=$1 x; shift; for x; do [[ $x == "$n" ]] && return 0; done; return 1; }
hasv() { has "$@" && printf '%s\n' "$1"; }
hasq() { has "$@"; }
use() { local f=$1 inv=; if [[ $f == !* ]]; then inv=1; f=${f#!}; fi
	if has "$f" ${USE}; then [[ -z $inv ]]; else [[ -n $inv ]]; fi; }
usev() { use "$1" && printf '%s\n' "${2:-${1#!}}"; }
useq() { use "$@"; }
usex() { if use "$1"; then printf '%s\n' "${2-yes}${4-}"; else printf '%s\n' "${3-no}${5-}"; fi; }
in_iuse() { local f; for f in ${IUSE}; do [[ ${f#[+-]} == "$1" ]] && return 0; done; return 1; }
get_libdir() { local v=LIBDIR_${ABI:-${DEFAULT_ABI:-default}}; printf '%s\n' "${!v:-lib}"; }
debug-print() { :; }
debug-print-function() { :; }
debug-print-section() { :; }
__lpm_atom_dirs() {
	local a=$1 cat pn
	a=${a#[<>=~!]}; a=${a#[<>=~!]}; a=${a%%[:[]*}; a=${a%\*}
	cat=${a%%/*}; pn=${a#*/}
	if [[ $pn =~ ^(.+)-([0-9][^-]*(-r[0-9]+)?)$ ]]; then pn=${BASH_REMATCH[1]}; fi
	local d
	for d in "$__lpm_vdb/$cat/$pn"-[0-9]*; do
		[[ -d $d ]] && printf '%s\n' "${d#$__lpm_vdb/}"
	done
}
has_version() { [[ $1 == -* ]] && shift; [[ -n $(__lpm_atom_dirs "$1") ]]; }
best_version() { [[ $1 == -* ]] && shift; local l; l=$(__lpm_atom_dirs "$1"); printf '%s\n' "${l##*$'\n'}"; }
__lpm_ver_split() {
	local v=$1; comp=()
	while [[ -n $v ]]; do
		if [[ $v =~ ^([^A-Za-z0-9]*)([A-Za-z]+|[0-9]+) ]]; then
			comp+=("${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}"); v=${v:${#BASH_REMATCH[0]}}
		else
			comp+=("$v" ""); break
		fi
	done
	comp+=("")
}
__lpm_ver_range() {
	local r=$1 max=$2
	if [[ $r == *-* ]]; then start=${r%%-*}; end=${r#*-}; [[ -z $end ]] && end=$max; else start=$r; end=$r; fi
	(( end > max )) && end=$max
}
ver_cut() {
	local comp start end i out=
	__lpm_ver_split "${2-${PV}}"
	__lpm_ver_range "$1" $(( (${#comp[@]} - 1) / 2 ))
	for (( i = start * 2 - 1; i <= end * 2 - 1; i++ )); do out+=${comp[i]}; done
	printf '%s\n' "$out"
}
ver_rs() {
	local comp start end i
	local v=${PV}
	(( $# % 2 == 1 )) && v=${!#}
	__lpm_ver_split "$v"
	local max=$(( (${#comp[@]} - 1) / 2 ))
	while (( $# > 1 )); do
		__lpm_ver_range "$1" "$max"
		for (( i = start; i <= end; i++ )); do
			(( i > 0 && i < max )) && comp[i*2]=$2
			(( i == 0 )) && comp[0]=$2
		done
		shift 2
	done
	local IFS=; printf '%s\n' "${comp[*]}"
}
ver_test() {
	local a b op
	if (( $# == 2 )); then a=${PVR}; op=$1; b=$2; else a=$1; op=$2; b=$3; fi
	local first; first=$(printf '%s\n%s\n' "$a" "$b" | sort -V | head -n1)
	case $op in
		-eq) [[ $a == "$b" ]] ;;
		-ne) [[ $a != "$b" ]] ;;
		-lt) [[ $a != "$b" && $first == "$a" ]] ;;
		-le) [[ $a == "$b" || $first == "$a" ]] ;;
		-gt) [[ $a != "$b" && $first == "$b" ]] ;;
		-ge) [[ $a == "$b" || $first == "$b" ]] ;;
		*) die "ver_test: bad operator $op" ;;
	esac
}
`

// preinstRun runs pkg_preinst against an image of the installed files.
const preinstRun = `if declare -F pkg_preinst >/dev/null; then
	__lpm_img=$(mktemp -d /tmp/lpm-image.XXXXXX) || __lpm_img=/tmp/lpm-image.$$
	mkdir -p "$__lpm_img"
	while IFS= read -r __l; do
		__t=${__l%% *}; __r=${__l#* }
		case $__t in
		dir) mkdir -p "$__lpm_img$__r" ;;
		obj) __p=${__r% * *}; mkdir -p "$__lpm_img${__p%/*}"
			ln "$__p" "$__lpm_img$__p" 2>/dev/null || cp -p "$__p" "$__lpm_img$__p" ;;
		sym) __p=${__r%% -> *}; __d=${__r#* -> }; mkdir -p "$__lpm_img${__p%/*}"
			ln -s "${__d% *}" "$__lpm_img$__p" ;;
		esac
	done < "$__lpm_vdb/$CATEGORY/$PF/CONTENTS"
	D=$__lpm_img/ ED=$__lpm_img/
	EBUILD_PHASE=preinst EBUILD_PHASE_FUNC=pkg_preinst
	__lpm_die=$(declare -f die)
	die() { ewarn "${CATEGORY}/${PF}: pkg_preinst: $* (ignored)"; return 1; }
	pkg_preinst
	eval "$__lpm_die"
	rm -rf "$__lpm_img"
	unset D ED __lpm_img __lpm_die __l __t __r __p __d
	EBUILD_PHASE=postinst EBUILD_PHASE_FUNC=pkg_postinst
fi
`

// ebuildEpilogue restores what the environment must not override.
const ebuildEpilogue = `export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
ROOT=/ EROOT=/ EPREFIX= SYSROOT=/ ESYSROOT=/ BROOT= T=/tmp HOME=/tmp TMPDIR=/tmp 2>/dev/null
cd / 2>/dev/null
`
