#!/bin/sh
set -eu

REPO="ingrest-dev/ingrest"
ROOT=/opt/ingrest
BIN="$ROOT/bin/ingrest"
LINK=/usr/local/bin/ingrest
CONFIG="${INGREST_CONFIG:-$ROOT/etc/config.yaml}"

die() {
	echo "install: $*" >&2
	exit 1
}

[ "$(id -u)" -eq 0 ] || die "run as root"
command -v systemctl >/dev/null 2>&1 || die "systemd is required"

os="$([ -r /etc/os-release ] && (. /etc/os-release && echo "$ID:$VERSION_ID"))"
case "$os" in
debian:12 | debian:13 | ubuntu:24.04 | ubuntu:26.04) ;;
*)
	[ "${INGREST_UNSUPPORTED_OS:-}" = 1 ] || die "${os:-this system} is not supported (Debian 12, 13, Ubuntu 24.04, 26.04); set INGREST_UNSUPPORTED_OS=1 to install anyway"
	echo "install: warning: ${os:-unknown system} is not supported, continuing" >&2
	;;
esac

case "$(uname -m)" in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) die "unsupported architecture $(uname -m)" ;;
esac

if [ "${INGREST_UPGRADE:-1}" = 1 ] && command -v apt-get >/dev/null 2>&1; then
	echo "install: upgrading system packages (INGREST_UPGRADE=0 skips this)"
	export DEBIAN_FRONTEND=noninteractive
	apt-get -q -o Dpkg::Use-Pty=0 update || die "apt-get update failed"
	apt-get -q -y -o Dpkg::Use-Pty=0 -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold full-upgrade || die "apt-get full-upgrade failed"
fi

tmp="$(mktemp -d)"
trap 'rm -r "$tmp"' EXIT

if [ -n "${INGREST_BINARY:-}" ]; then
	cp "$INGREST_BINARY" "$tmp/ingrest"
else
	version="${INGREST_VERSION:-latest}"
	if [ "$version" = latest ]; then
		base="https://github.com/$REPO/releases/latest/download"
	else
		base="https://github.com/$REPO/releases/download/v${version#v}"
	fi
	file="ingrest_linux_$arch"
	curl -fsSL -o "$tmp/$file" "$base/$file"
	curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt"
	(cd "$tmp" && grep " $file\$" checksums.txt | sha256sum -c -) || die "checksum mismatch"
	mv "$tmp/$file" "$tmp/ingrest"
fi

install -d -m 0755 "$ROOT" "$ROOT/bin"
install -m 0755 "$tmp/ingrest" "$BIN.new"
mv "$BIN.new" "$BIN"
"$BIN" version >/dev/null 2>&1 || die "$BIN does not run (is $ROOT on a noexec mount?)"
ln -sfn "$BIN" "$LINK"

for rt in ${INGREST_RUNTIME-docker}; do
	[ "$rt" = none ] && continue
	[ "$rt" = docker ] && command -v docker >/dev/null 2>&1 && continue
	"$BIN" runtime install "$rt" || die "installing $rt failed"
done
if [ "$(cat /sys/module/apparmor/parameters/enabled 2>/dev/null)" = Y ] && [ -d /sys/kernel/security/apparmor ] &&
	! command -v apparmor_parser >/dev/null 2>&1 && command -v apt-get >/dev/null 2>&1; then
	apt-get install -y -q apparmor >/dev/null || echo "install: warning: apparmor was not installed; the web server runs without kernel rules" >&2
fi

"$BIN" init --config "$CONFIG" --quiet
"$BIN" service install --config "$CONFIG"
if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
	echo "install: warning: ufw is active; run 'ufw disable' before turning on the ingrest firewall" >&2
fi
"$BIN" doctor --config "$CONFIG" || true
kernel="$(ls /boot/vmlinuz-* 2>/dev/null | sed 's|^/boot/vmlinuz-||' | sort -V | tail -n 1)"
if [ -e /var/run/reboot-required ] || { [ -n "$kernel" ] && [ "$kernel" != "$(uname -r)" ]; }; then
	echo "install: the system upgrade needs a reboot (a new kernel or libc); reboot when convenient" >&2
fi
echo
"$BIN" init --config "$CONFIG"
