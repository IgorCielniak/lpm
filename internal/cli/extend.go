package cli

import (
	"sort"
)

// Extension points: packages with more commands (kernelcmd, lfscmd) hook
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
