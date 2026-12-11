package cli

import (
	"os"
	"testing"
)

// Tests never snapshot the machine running them.
func TestMain(m *testing.M) {
	os.Setenv("LPM_NOSNAP", "1")
	os.Exit(m.Run())
}
