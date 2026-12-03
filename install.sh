#!/bin/sh
# lpm installer: downloads the lpm binary for this machine from the GitHub
# releases, checks the release signature and the binary's checksum, and
# installs it.
#
#   curl -fsSL https://github.com/IgorCielniak/lpm/releases/latest/download/install.sh | sh
#   sh install.sh [--version vX.Y.Z] [--dir DIR]
#
# Environment (instead of the options): LPM_VERSION, LPM_INSTALL_DIR.
# LPM_ALLOW_UNSIGNED=1 accepts releases without a signature (v0.4.0 and older).
# Without openssl (3.0 or newer) the signature cannot be checked: the installer
# says so and relies on the checksum, unless LPM_REQUIRE_SIGNATURE=1.
set -eu

REPO_URL=${LPM_INSTALL_BASE:-https://github.com/IgorCielniak/lpm/releases}
VERSION=${LPM_VERSION:-latest}
DIR=${LPM_INSTALL_DIR:-}

# the Ed25519 key that signs SHA256SUMS (also built into lpm self-update)
PUBKEY='-----BEGIN PUBLIC KEY-----
MCowBQYDK2VwAyEAmqpSVsvGhe4pgZmeWLLT2Vv3HlDFlVKoWgZseTCIAD4=
-----END PUBLIC KEY-----'

say() { printf '%s\n' "$*"; }
die() { printf 'lpm install: %s\n' "$*" >&2; exit 1; }

while [ $# -gt 0 ]; do
	case $1 in
		--version) [ $# -ge 2 ] || die "--version needs a tag"; VERSION=$2; shift 2 ;;
		--version=*) VERSION=${1#*=}; shift ;;
		--dir) [ $# -ge 2 ] || die "--dir needs a directory"; DIR=$2; shift 2 ;;
		--dir=*) DIR=${1#*=}; shift ;;
		-h|--help) sed -n '2,12p' "$0" 2>/dev/null | sed 's/^# \{0,1\}//'; exit 0 ;;
		*) die "unknown option $1" ;;
	esac
done

# ---- which binary
os=$(uname -s)
[ "$os" = Linux ] || die "lpm runs on Linux (and Android in Termux), not $os"
android=no
if [ -n "${TERMUX_VERSION:-}" ] || [ "$(uname -o 2>/dev/null)" = Android ]; then
	android=yes
fi
case $(uname -m) in
	x86_64|amd64) arch=amd64 ;;
	aarch64|arm64) arch=arm64 ;;
	armv7*|armv8l|armhf) arch=armv7 ;;
	i386|i486|i586|i686) arch=386 ;;
	riscv64) arch=riscv64 ;;
	*) die "no lpm build for $(uname -m)" ;;
esac
if [ $android = yes ]; then
	[ $arch = arm64 ] || die "lpm on Android needs a 64-bit ARM device (this is $(uname -m))"
	asset=lpm-android-arm64
else
	asset=lpm-linux-$arch
fi

# ---- where to
if [ -z "$DIR" ]; then
	if [ $android = yes ] && [ -n "${PREFIX:-}" ]; then
		DIR=$PREFIX/bin
	elif [ "$(id -u)" = 0 ]; then
		DIR=/usr/local/bin
	else
		DIR=${HOME:?HOME is not set}/.local/bin
	fi
fi

# ---- download tools
if command -v curl >/dev/null 2>&1; then
	fetch() { curl -fsSL --retry 3 -o "$2" "$1"; }
	probe() { curl -fsSL --retry 3 -o /dev/null "$1" 2>/dev/null; }
elif command -v wget >/dev/null 2>&1; then
	fetch() { wget -q -O "$2" "$1"; }
	probe() { wget -q -O /dev/null "$1" 2>/dev/null; }
else
	die "needs curl or wget"
fi
if command -v sha256sum >/dev/null 2>&1; then
	sha256() { sha256sum "$1" | cut -d' ' -f1; }
elif command -v shasum >/dev/null 2>&1; then
	sha256() { shasum -a 256 "$1" | cut -d' ' -f1; }
elif command -v openssl >/dev/null 2>&1; then
	sha256() { openssl dgst -sha256 -r "$1" | cut -d' ' -f1; }
else
	die "needs sha256sum, shasum or openssl to check the download"
fi

if [ "$VERSION" = latest ]; then
	base=$REPO_URL/latest/download
else
	base=$REPO_URL/download/$VERSION
fi

tmp=$(mktemp -d 2>/dev/null || mktemp -d -t lpm-install)
trap 'rm -rf "$tmp"' EXIT INT TERM

say "downloading $asset ($VERSION)"
fetch "$base/SHA256SUMS" "$tmp/SHA256SUMS" || die "no release $VERSION at $REPO_URL (or no network)"

# ---- signature over SHA256SUMS
if probe "$base/SHA256SUMS.sig"; then
	fetch "$base/SHA256SUMS.sig" "$tmp/SHA256SUMS.sig"
	printf '%s\n' "$PUBKEY" > "$tmp/key.pem"
	if command -v openssl >/dev/null 2>&1 &&
		openssl pkeyutl -verify -pubin -inkey "$tmp/key.pem" -rawin -in "$tmp/SHA256SUMS" -sigfile "$tmp/SHA256SUMS.sig" >/dev/null 2>&1; then
		say "signature: good (lpm release key)"
	elif command -v openssl >/dev/null 2>&1 && openssl version 2>/dev/null | grep -q '^OpenSSL [3-9]'; then
		die "the release signature does not match lpm's key: refusing to install"
	elif [ "${LPM_REQUIRE_SIGNATURE:-}" = 1 ]; then
		die "cannot check the signature (needs openssl 3.0 or newer)"
	else
		say "warning: cannot check the signature here (needs openssl 3.0 or newer); relying on the checksum"
	fi
elif [ "${LPM_ALLOW_UNSIGNED:-}" = 1 ]; then
	say "warning: release $VERSION is not signed; relying on the checksum"
else
	die "release $VERSION is not signed (set LPM_ALLOW_UNSIGNED=1 for v0.4.0 and older)"
fi

# ---- the binary
want=$(awk -v f="$asset" '$2 == f || $2 == "*" f { print $1; exit }' "$tmp/SHA256SUMS")
[ -n "$want" ] || die "release $VERSION has no $asset"
fetch "$base/$asset" "$tmp/lpm" || die "download of $asset failed"
got=$(sha256 "$tmp/lpm")
[ "$got" = "$want" ] || die "checksum mismatch for $asset (got $got, want $want)"
chmod 755 "$tmp/lpm"

mkdir -p "$DIR" || die "cannot create $DIR"
# copy next to the target, then rename: never a half-written lpm
cp "$tmp/lpm" "$DIR/.lpm-install.$$" || die "$DIR is not writable (try --dir, or run as root)"
mv -f "$DIR/.lpm-install.$$" "$DIR/lpm"
say "installed $DIR/lpm"

case ":${PATH:-}:" in
	*":$DIR:"*) say "run: lpm doctor" ;;
	*) say "$DIR is not in your PATH; add it, e.g.:"
	   say "  echo 'export PATH=\"$DIR:\$PATH\"' >> ~/.profile"
	   say "then run: lpm doctor" ;;
esac
