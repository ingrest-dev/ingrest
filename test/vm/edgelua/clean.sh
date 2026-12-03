#!/bin/sh
A=/root/edgelua/api.sh
for n in st px rr tcp pt; do
	id=$($A GET /sites | jq -r ".items[]|select(.name==\"$n\")|.id")
	[ -z "$id" ] || $A DELETE "/sites/$id" >/dev/null
done
for n in edgelua-st edgelua-px; do
	id=$($A GET /certificates | jq -r ".items[]?|select(.name==\"$n\")|.id")
	[ -z "$id" ] || $A DELETE "/certificates/$id" >/dev/null
done
docker rm -f be1 be2 be3 be4 >/dev/null 2>&1 || true
pkill -f "s_server -accept 127.0.0.1:18443" || true
rm -rf /srv/sites/st
t=$($A GET /webserver/tuning | jq -c '.quic = false | del(.["$schema"])')
$A PUT /webserver/tuning "$t" >/dev/null
