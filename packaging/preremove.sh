#!/bin/sh
set -e

case "$1" in
remove | 0)
	if [ -d /run/systemd/system ]; then
		/usr/bin/ingrest service uninstall || true
	fi
	echo "ingrest: data stays in /opt/ingrest; the web server and containers keep running until removed"
	echo "ingrest: for a clean removal run ingrest uninstall --purge --yes before removing the package"
	;;
esac
