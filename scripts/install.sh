#!/bin/sh
set -eu

REPO="ingrest-dev/ingrest"
ROOT=/opt/ingrest
BIN="$ROOT/bin/ingrest"
LINK=/usr/local/bin/ingrest
CONFIG="${INGREST_CONFIG:-$ROOT/etc/config.yaml}"
PUBKEY=RWRjzrUpILsuewiyHaOtSk94R2TK6TLOkvbnmSQVxRaYQhlhztqQq10f
tab="$(printf '\t')"

die() {
	echo "install: $*" >&2
	exit 1
}

verify_sig() {
	d=$1 f=$2 v=${3:-}
	printf '%s' "$PUBKEY" | base64 -d >"$d/pk" 2>/dev/null || return 1
	sed -n 2p "$d/$f.minisig" | base64 -d >"$d/sig" 2>/dev/null || return 1
	sed -n 4p "$d/$f.minisig" | base64 -d >"$d/gsig" 2>/dev/null || return 1
	trusted="$(sed -n 3p "$d/$f.minisig")"
	case "$trusted" in "trusted comment: "*) trusted="${trusted#trusted comment: }" ;; *) return 1 ;; esac
	[ "$(wc -c <"$d/pk")" -eq 42 ] && [ "$(wc -c <"$d/sig")" -eq 74 ] && [ "$(wc -c <"$d/gsig")" -eq 64 ] || return 1
	[ "$(head -c 2 "$d/sig")" = ED ] || return 1
	[ "$(head -c 10 "$d/pk" | tail -c 8 | od -An -tx1)" = "$(head -c 10 "$d/sig" | tail -c 8 | od -An -tx1)" ] || return 1
	{
		printf '\060\052\060\005\006\003\053\145\160\003\041\000'
		tail -c 32 "$d/pk"
	} >"$d/pk.der"
	tail -c 64 "$d/sig" >"$d/sig.raw"
	openssl dgst -blake2b512 -binary "$d/$f" >"$d/hash" || return 1
	openssl pkeyutl -verify -pubin -keyform DER -inkey "$d/pk.der" -rawin -in "$d/hash" -sigfile "$d/sig.raw" >/dev/null 2>&1 || return 1
	{
		cat "$d/sig.raw"
		printf '%s' "$trusted"
	} >"$d/global"
	openssl pkeyutl -verify -pubin -keyform DER -inkey "$d/pk.der" -rawin -in "$d/global" -sigfile "$d/gsig" >/dev/null 2>&1 || return 1
	case "$trusted$tab" in *"${tab}file:$f$tab"*) ;; *) return 1 ;; esac
	[ -z "$v" ] && return 0
	case "$trusted$tab" in *"${tab}version:$v$tab"*) ;; *) return 1 ;; esac
}

signed_version() {
	sed -n 3p "$1" | tr "$tab" '\n' | sed -n 's/^version://p' | head -n 1
}

apt_updated=
apt_get() {
	DEBIAN_FRONTEND=noninteractive LC_ALL=C apt-get -q -y -o Dpkg::Use-Pty=0 -o DPkg::Lock::Timeout=300 \
		-o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold "$@" </dev/null
}

apt_run() {
	tries=0
	while ! apt_get "$@" 2>"$tmp/apt.err"; do
		tries=$((tries + 1))
		if [ "$tries" -ge 60 ] || ! grep -Eq "Could not get lock .*/(lists|archives)/lock" "$tmp/apt.err"; then
			cat "$tmp/apt.err" >&2
			return 1
		fi
		[ "$tries" -gt 1 ] || echo "install: waiting for another apt run to finish" >&2
		sleep 5
	done
	cat "$tmp/apt.err" >&2
}

apt_update() {
	[ -z "$apt_updated" ] || return 0
	apt_run update || return 1
	apt_updated=1
}

apt_install() {
	apt_update >/dev/null || return 1
	apt_run install "$@" >/dev/null
}

need_openssl() {
	if ! command -v openssl >/dev/null 2>&1; then
		command -v apt-get >/dev/null 2>&1 || die "openssl is required to check the release signature"
		apt_install openssl || die "installing openssl failed"
	fi
	if ! openssl dgst -blake2b512 </dev/null >/dev/null 2>&1 || ! openssl pkeyutl -help 2>&1 | grep -q -- -rawin; then
		die "openssl 3.0 or newer with BLAKE2b is required to check the release signature; set INGREST_UNSIGNED=1 to trust the sha256 sums alone"
	fi
}

fetch_release() {
	dir=$1 name=$2 want=$3
	dl="https://github.com/$REPO/releases/download"
	if [ "${INGREST_UNSIGNED:-}" = 1 ]; then
		echo "install: warning: INGREST_UNSIGNED=1, the release signature is not checked" >&2
		base="$dl/v${want#v}"
		[ "$want" = latest ] && base="https://github.com/$REPO/releases/latest/download"
		curl -fsSL -o "$dir/$name" "$base/$name"
		curl -fsSL -o "$dir/checksums.txt" "$base/checksums.txt"
	else
		need_openssl
		pin=${want#v}
		if [ "$want" = latest ]; then
			curl -fsSL -o "$dir/stable.json" "$dl/channels/stable.json" &&
				curl -fsSL -o "$dir/stable.json.minisig" "$dl/channels/stable.json.minisig" ||
				die "cannot fetch the stable channel manifest"
			verify_sig "$dir" stable.json || die "stable.json is not signed by the Ingrest release key ($PUBKEY)"
			pin=$(signed_version "$dir/stable.json.minisig")
		fi
		base="$dl/v$pin"
		curl -fsSL -o "$dir/$name" "$base/$name"
		curl -fsSL -o "$dir/checksums.txt" "$base/checksums.txt"
		curl -fsSL -o "$dir/checksums.txt.minisig" "$base/checksums.txt.minisig" ||
			die "release v$pin has no checksums.txt.minisig; set INGREST_UNSIGNED=1 to trust its sha256 sums alone"
		verify_sig "$dir" checksums.txt "$pin" || die "checksums.txt of v$pin is not signed by the Ingrest release key ($PUBKEY)"
		echo "install: release signature of v$pin checked"
	fi
	(cd "$dir" && grep " $name\$" checksums.txt | sha256sum -c -) || die "checksum mismatch"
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

tmp="$(mktemp -d)"
trap 'rm -r "$tmp"' EXIT

upgrade="${INGREST_UPGRADE:-1}"
if [ -z "${INGREST_UPGRADE:-}" ] && [ -x "$BIN" ] && [ -e /etc/systemd/system/ingrest.service ]; then
	upgrade=0
	echo "install: Ingrest is already installed, system packages stay as they are (INGREST_UPGRADE=1 upgrades them)"
fi
if [ "$upgrade" = 1 ] && command -v apt-get >/dev/null 2>&1; then
	echo "install: upgrading system packages (INGREST_UPGRADE=0 skips this)"
	apt_update || die "apt-get update failed"
	apt_run full-upgrade || die "apt-get full-upgrade failed"
fi

if [ -n "${INGREST_BINARY:-}" ]; then
	cp "$INGREST_BINARY" "$tmp/ingrest"
else
	fetch_release "$tmp" "ingrest_linux_$arch" "${INGREST_VERSION:-latest}"
	mv "$tmp/ingrest_linux_$arch" "$tmp/ingrest"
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
	apt_install apparmor || echo "install: warning: apparmor was not installed; the web server runs without kernel rules" >&2
fi

"$BIN" init --config "$CONFIG" --quiet
"$BIN" service install --config "$CONFIG"
if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q "Status: active"; then
	echo "install: warning: ufw is active; run 'ufw disable' before turning on the ingrest firewall" >&2
fi
"$BIN" doctor --config "$CONFIG" || true
kernel="$(ls /boot/vmlinuz-* 2>/dev/null | sed 's|^/boot/vmlinuz-||' | sort -V | tail -n 1)"
if [ -e /var/run/reboot-required ] || { [ -n "$kernel" ] && [ "$kernel" != "$(uname -r)" ]; }; then
	echo "install: a reboot is pending (a new kernel or libc); reboot when convenient" >&2
fi
echo
echo "Agent skills for Claude Code, Codex and other agents: https://github.com/ingrest-dev/skills"
echo
"$BIN" init --config "$CONFIG"
