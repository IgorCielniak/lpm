package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/IgorCielniak/lpm/internal/build"
)

func TestOverrideTemplate(t *testing.T) {
	body := fmt.Sprintf(overrideTemplate, "github:a/b", strings.Join(build.Systems, " "))
	// every example uncommented (the prose lines stay comments)
	var on []string
	for _, l := range strings.Split(body, "\n") {
		if r, ok := strings.CutPrefix(l, "# "); ok && (strings.Contains(r, " = ") || strings.HasPrefix(r, "[") ||
			strings.HasPrefix(r, "make") || r == `"""`) {
			l = r
		}
		on = append(on, l)
	}
	dir := t.TempDir()
	for name, text := range map[string]string{"as-shipped": body, "uncommented": strings.Join(on, "\n")} {
		p := filepath.Join(dir, name+".toml")
		os.WriteFile(p, []byte(text), 0o644)
		o, err := build.LoadOverride(p)
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, text)
		}
		if name == "uncommented" && (o.System != "cmake" || o.Subdir != "src" || !strings.Contains(o.Steps, "make install") ||
			o.Env["CFLAGS"] != "-O2" || len(o.DistroDeps["deb"]) != 1) {
			t.Errorf("uncommented template: %+v", o)
		}
	}
}
