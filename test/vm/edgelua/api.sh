#!/bin/sh
m=$1 p=$2
shift 2
if [ $# -gt 0 ]; then
	curl -s --unix-socket /run/ingrest/ingrest.sock -X "$m" -H 'Content-Type: application/json' -d "$1" "http://panel/api/v1$p"
else
	curl -s --unix-socket /run/ingrest/ingrest.sock -X "$m" "http://panel/api/v1$p"
fi
