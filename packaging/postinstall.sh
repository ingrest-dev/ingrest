#!/bin/sh
set -e

if [ ! -d /run/systemd/system ]; then
	echo "ingrest: systemd is not running; run 'ingrest init' and 'ingrest service install' later"
	exit 0
fi

upgrade=0
case "$1" in
configure) [ -n "$2" ] && upgrade=1 ;;
2) upgrade=1 ;;
esac

if [ "$upgrade" -eq 1 ] && systemctl is-enabled --quiet ingrest.service 2>/dev/null; then
	/usr/bin/ingrest service install
	exit 0
fi

/usr/bin/ingrest init --quiet
/usr/bin/ingrest service install
/usr/bin/ingrest init
