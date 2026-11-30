package runtime

import (
	"debug/elf"
	"errors"
	"io"
	"os"
	goruntime "runtime"
	"strings"
)

// ElfInterp returns the PT_INTERP of an ELF file ("" for static binaries).
func ElfInterp(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	ef, err := elf.NewFile(f)
	if err != nil {
		return "", errors.New("not an ELF file")
	}
	for _, p := range ef.Progs {
		if p.Type == elf.PT_INTERP {
			b, err := io.ReadAll(p.Open())
			if err != nil {
				return "", err
			}
			return strings.TrimRight(string(b), "\x00"), nil
		}
	}
	return "", nil
}

func muslArch() string {
	switch goruntime.GOARCH {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	case "arm":
		return "armhf"
	case "386":
		return "i386"
	}
	return goruntime.GOARCH
}
