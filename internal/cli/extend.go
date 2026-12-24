package cli

import (
	"sort"

	"github.com/IgorCielniak/lpm/internal/forge"
)

// Extension points: packages with more commands (kernelcmd, hostcmd) hook
// into lpm's general commands here, from their init functions. The same
// points are what a plugin would use.

// UpgradeStep is a part of lpm upgrade that another package adds: the
// kernels lpm built, the /opt builds of a Linux From Scratch host. Steps run
// after the stores, programs and native builds, before the host's package
// manager, unless --native-only or -s SOURCE narrows the upgrade; the step
// decides itself what named packages, --builds and -n mean for it.
type UpgradeStep struct {
	Name  string
	Order int // lower runs first
	Run   func(a *App)
}

// DoctorCheck adds lines to lpm doctor, after the native package manager.
type DoctorCheck struct {
	Name  string
	Order int // lower runs first
	Run   func(a *App)
}

var (
	upgradeSteps []UpgradeStep
	doctorChecks []DoctorCheck
)

// RegisterUpgradeStep adds a step to lpm upgrade.
func RegisterUpgradeStep(s UpgradeStep) {
	upgradeSteps = append(upgradeSteps, s)
	sort.SliceStable(upgradeSteps, func(i, j int) bool { return upgradeSteps[i].Order < upgradeSteps[j].Order })
}

// RegisterDoctorCheck adds a check to lpm doctor.
func RegisterDoctorCheck(c DoctorCheck) {
	doctorChecks = append(doctorChecks, c)
	sort.SliceStable(doctorChecks, func(i, j int) bool { return doctorChecks[i].Order < doctorChecks[j].Order })
}

// SourceHost is a kind of build spec whose sources lpm fetches itself
// (recipe:NAME, gentoo:CAT/PN): lpm build and lpm install use it like a
// GitHub repository without releases.
type SourceHost struct {
	// Describe checks the spec and returns a one-line description of it.
	Describe func(a *App, r *forge.Ref) (string, error)
	// Fetch puts the verified sources into srcDir (work is the build's
	// scratch directory).
	Fetch func(a *App, r *forge.Ref, work, srcDir string) error
	// Prebuilt, when set, gives the spec as a ready-to-run program for this
	// machine (a recipe with program = "NAME"), or nil: built from source.
	Prebuilt func(a *App, r *forge.Ref) (*Prebuilt, error)
}

// Prebuilt is a spec whose source is a ready-to-run program: lpm install
// puts it with the release binaries (programs) instead of building it.
type Prebuilt struct {
	Version     string
	Command     string // the command it is exported as
	Description string
	Source      string // where the file comes from (shown)
	Check       string // how it is verified (shown)
	Asset       string // the file's name (recorded)
	// Fetch puts the verified program into dir (as dir/Command when it is a
	// bare binary, else the unpacked archive).
	Fetch func(dir string) error
}

// NativeBuilder builds a spec natively on hosts it knows (lpm build --native
// on Linux From Scratch: into /opt); handled false leaves the build to lpm's
// store builds.
type NativeBuilder func(a *App, r *forge.Ref, info *forge.Repo, rel *forge.Release) (handled bool, err error)

// HostPackages is a set of packages outside lpm's stores that general
// commands (remove, hold, upgrade NAME) also reach: /opt on Linux From
// Scratch ("opt:NAME", and bare names there).
type HostPackages struct {
	Prefix string // "opt": specs PREFIX:NAME
	// Lookup resolves a spec (PREFIX:NAME, or a bare name where the store
	// takes those) to a package name.
	Lookup func(a *App, spec string) (string, bool)
	// Remove shows what goes, asks, and removes the packages.
	Remove func(a *App, names []string) error
	// BuildRef is the source reference a package was built from, for lpm
	// hold ("" when nothing upgrades it).
	BuildRef func(a *App, name string) string
}

var (
	sourceHosts    = map[string]SourceHost{}
	nativeBuilders []NativeBuilder
	hostPackages   []HostPackages
)

// RegisterSourceHost adds a kind of build spec (host is recipe, gentoo …).
func RegisterSourceHost(host string, h SourceHost) { sourceHosts[host] = h }

// RegisterNativeBuilder adds a native builder.
func RegisterNativeBuilder(b NativeBuilder) { nativeBuilders = append(nativeBuilders, b) }

// RegisterHostPackages adds a set of host packages.
func RegisterHostPackages(h HostPackages) { hostPackages = append(hostPackages, h) }

// isHostPrefix reports whether pre is the prefix of a host package set (opt).
func (a *App) isHostPrefix(pre string) bool {
	for _, h := range hostPackages {
		if h.Prefix == pre {
			return true
		}
	}
	return false
}

// hostPackage finds the host package set and name a spec means.
func (a *App) hostPackage(spec string) (*HostPackages, string, bool) {
	for i := range hostPackages {
		if n, ok := hostPackages[i].Lookup(a, spec); ok {
			return &hostPackages[i], n, true
		}
	}
	return nil, "", false
}

// InventorySection is a part of lpm inventory: it prints what it found and
// returns how many things lpm manages and how many it does not yet.
type InventorySection struct {
	Name  string
	Order int // lower first
	Run   func(a *App) (managed, unmanaged int, err error)
}

var inventorySections []InventorySection

// RegisterInventory adds a section to lpm inventory.
func RegisterInventory(s InventorySection) {
	inventorySections = append(inventorySections, s)
	sort.SliceStable(inventorySections, func(i, j int) bool { return inventorySections[i].Order < inventorySections[j].Order })
}
