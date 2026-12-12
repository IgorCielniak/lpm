package build

import (
	"os"
	"os/user"
	"strconv"
)

// User is who runs build steps: under sudo, doas or pkexec the invoking
// user, otherwise the current one.
type User struct {
	UID, GID uint32
	Home     string
	Name     string
	Drop     bool // run the steps as UID/GID (lpm runs as root for another user)
}

// Invoker returns the user build steps run as.
func Invoker() User {
	u := User{UID: uint32(os.Geteuid()), GID: uint32(os.Getegid()), Home: os.Getenv("HOME"), Name: "root"}
	if cu, err := user.Current(); err == nil {
		u.Name, u.Home = cu.Username, cu.HomeDir
	}
	if os.Geteuid() != 0 {
		return u
	}
	// the user who ran sudo, doas or pkexec
	var su *user.User
	switch {
	case os.Getenv("SUDO_UID") != "":
		su, _ = user.LookupId(os.Getenv("SUDO_UID"))
	case os.Getenv("DOAS_USER") != "":
		su, _ = user.Lookup(os.Getenv("DOAS_USER"))
	case os.Getenv("PKEXEC_UID") != "":
		su, _ = user.LookupId(os.Getenv("PKEXEC_UID"))
	}
	if su == nil {
		return u
	}
	uid, err1 := strconv.ParseUint(su.Uid, 10, 32)
	gid, err2 := strconv.ParseUint(su.Gid, 10, 32)
	if err1 != nil || err2 != nil || uid == 0 {
		return u
	}
	return User{UID: uint32(uid), GID: uint32(gid), Home: su.HomeDir, Name: su.Username, Drop: true}
}
