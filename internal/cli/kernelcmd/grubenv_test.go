package kernelcmd

import (
	"strings"
	"syscall"
	"testing"
)

// TestGrubCanWrite: GRUB cannot write grubenv on btrfs or a device-mapper
// device; on this machine's root (when it is one of those) lpm kernel try refuses.
func TestGrubCanWrite(t *testing.T) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil {
		t.Skip(err)
	}
	src := mountSource("/")
	plain := st.Type != 0x9123683E && !strings.HasPrefix(src, "/dev/mapper/") && !strings.HasPrefix(src, "/dev/dm-")
	if err := grubCanWrite("/"); (err == nil) != plain {
		t.Errorf("/ (%s, type %x): %v", src, st.Type, err)
	}
}
