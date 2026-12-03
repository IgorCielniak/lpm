// Package all registers every backend.
package all

import (
	_ "github.com/IgorCielniak/lpm/internal/backend/apk"
	_ "github.com/IgorCielniak/lpm/internal/backend/deb"
	_ "github.com/IgorCielniak/lpm/internal/backend/gentoo"
	_ "github.com/IgorCielniak/lpm/internal/backend/pacman"
	_ "github.com/IgorCielniak/lpm/internal/backend/rpm"
	_ "github.com/IgorCielniak/lpm/internal/backend/xbps"
)
