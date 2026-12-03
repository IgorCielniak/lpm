// Package all registers every backend.
package all

import (
	_ "github.com/IgorCielniak/getod/internal/backend/apk"
	_ "github.com/IgorCielniak/getod/internal/backend/deb"
	_ "github.com/IgorCielniak/getod/internal/backend/gentoo"
	_ "github.com/IgorCielniak/getod/internal/backend/pacman"
	_ "github.com/IgorCielniak/getod/internal/backend/rpm"
	_ "github.com/IgorCielniak/getod/internal/backend/xbps"
)
