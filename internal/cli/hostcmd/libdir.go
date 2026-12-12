package hostcmd

import (
	"regexp"
	"strings"
)

// System builds install libraries into /usr/lib, the one library directory
// of an LFS system. Left alone, CMake (GNUInstallDirs) installs into lib64
// on 64-bit Linux, and meson does once /usr/lib64 is a real directory: the
// steps of a system recipe name the directory.

var (
	// meson setup …, or the older meson --prefix=… without setup
	mesonConfRE = regexp.MustCompile(`\bmeson(\s+setup\b|\s+[^\n]*--prefix)`)
	mesonWordRE = regexp.MustCompile(`\bmeson(\s+setup)?\s`)
	// a cmake configure run: the one that sets the install prefix
	cmakeWordRE = regexp.MustCompile(`\bcmake\s`)
	cmakeNotRE  = regexp.MustCompile(`\bcmake\s+(--build|--install|-E|-P)\b`)
)

// logicalLines splits shell steps into commands as the shell reads them
// (a line ending in \ goes on), with their first physical line's index.
func logicalLines(steps string) (lines []string, starts []int) {
	phys := strings.Split(steps, "\n")
	cur, start := "", 0
	for i, l := range phys {
		if cur == "" {
			start = i
		}
		if strings.HasSuffix(strings.TrimRight(l, " \t"), "\\") {
			cur += strings.TrimSuffix(strings.TrimRight(l, " \t"), "\\") + " "
			continue
		}
		lines, starts = append(lines, cur+l), append(starts, start)
		cur = ""
	}
	if cur != "" {
		lines, starts = append(lines, cur), append(starts, start)
	}
	return lines, starts
}

// libdirKind says which build tool a command configures without naming
// the library directory: "meson", "cmake", or "".
func libdirKind(cmd string) string {
	switch {
	case mesonConfRE.MatchString(cmd) && !strings.Contains(cmd, "--libdir") && !strings.Contains(cmd, "-Dlibdir"):
		return "meson"
	case strings.Contains(cmd, "CMAKE_INSTALL_PREFIX") && cmakeWordRE.MatchString(cmd) && !cmakeNotRE.MatchString(cmd) &&
		!strings.Contains(cmd, "CMAKE_INSTALL_LIBDIR"):
		return "cmake"
	}
	return ""
}

// libdirMissing lists the configure commands of steps that leave the
// library directory to the tool (shortened for a message).
func libdirMissing(steps string) []string {
	var out []string
	lines, _ := logicalLines(steps)
	for _, l := range lines {
		if libdirKind(l) != "" {
			s := strings.Join(strings.Fields(l), " ")
			if len(s) > 90 {
				s = s[:87] + "..."
			}
			out = append(out, s)
		}
	}
	return out
}

// withLibdir names /usr/lib in the configure commands of steps that leave
// it to the tool: meson setup --libdir=lib, cmake -D CMAKE_INSTALL_LIBDIR=lib.
func withLibdir(steps string) string {
	phys := strings.Split(steps, "\n")
	lines, starts := logicalLines(steps)
	for k, l := range lines {
		kind := libdirKind(l)
		if kind == "" {
			continue
		}
		// the tool's name is on one of the command's physical lines
		for i := starts[k]; i < len(phys); i++ {
			if kind == "meson" {
				if loc := mesonWordRE.FindStringIndex(phys[i]); loc != nil {
					phys[i] = phys[i][:loc[1]] + "--libdir=lib " + phys[i][loc[1]:]
					break
				}
			} else if loc := cmakeWordRE.FindStringIndex(phys[i]); loc != nil {
				phys[i] = phys[i][:loc[1]] + "-D CMAKE_INSTALL_LIBDIR=lib " + phys[i][loc[1]:]
				break
			}
			if !strings.HasSuffix(strings.TrimRight(phys[i], " \t"), "\\") {
				break
			}
		}
	}
	return strings.Join(phys, "\n")
}
