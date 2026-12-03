#!/bin/bash
set -u
A=/root/edgelua/api.sh
IP=$(hostname -I | awk "{print \$1}")
LOG=/opt/ingrest/edge/logs/error.log
start=$(wc -l <"$LOG")
pass=0 fail=0
ok() { echo "PASS $1"; pass=$((pass + 1)); }
bad() { echo "FAIL $1: $2"; fail=$((fail + 1)); }
expect() { if [ "$2" = "$3" ]; then ok "$1"; else bad "$1" "got '$2' want '$3'"; fi; }
has() { case "$2" in *"$3"*) ok "$1" ;; *) bad "$1" "no '$3' in '$(echo "$2" | head -c 200)'" ;; esac; }
c() { curl -s -m 10 "$@"; }
r() { c --resolve "$1:80:$IP" --resolve "$1:443:$IP" "${@:2}"; }
id() { $A GET /sites | jq -r ".items[]|select(.name==\"$1\")|.id"; }

echo "image: $(docker inspect ingrest-edge -f '{{.Config.Image}}')"
docker exec ingrest-edge nginx -v 2>&1

expect "static http" "$(r st.test.lan http://st.test.lan/)" "st-ok"
for e in br zstd gzip; do
	expect "compression $e" "$(r st.test.lan -o /dev/null -w '%header{content-encoding}' -H "Accept-Encoding: $e" http://st.test.lan/big.txt)" "$e"
done
expect "https st (lua cert)" "$(r st.test.lan -k https://st.test.lan/)" "st-ok"
has "cert by SNI st" "$(echo | openssl s_client -connect $IP:443 -servername st.test.lan 2>/dev/null | openssl x509 -noout -subject 2>/dev/null)" "st.test.lan"
has "cert by SNI px" "$(echo | openssl s_client -connect $IP:443 -servername px.test.lan 2>/dev/null | openssl x509 -noout -subject 2>/dev/null)" "px.test.lan"
h3=$(for i in $(seq 1 12); do r st.test.lan -m 10 -k --http3-only -o /dev/null -w '%{http_version}/%{http_code}/%{time_total} ' https://st.test.lan/; done)
has "http3 st (any of 12)" "$h3" "3/200"
echo "INFO http3 attempts: $h3"
has "http3 alt-svc" "$(r st.test.lan -k -o /dev/null -w '%header{alt-svc}' https://st.test.lan/)" "h3"

seen=$(for i in $(seq 1 30); do r px.test.lan "http://px.test.lan/?n=$i"; done | sort -u | tr '\n' ' ')
has "proxy discovery be1" "$seen" "be1"
has "proxy discovery be3" "$seen" "be3"
ck=$(r px.test.lan -D - -o /dev/null "http://px.test.lan/?n=x$RANDOM$RANDOM" | grep -i '^set-cookie: ingrest_' | head -1 | sed 's/^[^:]*: //; s/;.*//' | tr -d '\r')
has "sticky cookie" "$ck" "ingrest_"
one=$(for i in $(seq 1 15); do r px.test.lan -H "Cookie: $ck" "http://px.test.lan/?s=$i$RANDOM"; done | sort -u | wc -l)
expect "sticky pins one backend" "$one" "1"
has "micro cache header" "$(r px.test.lan -o /dev/null -D - http://px.test.lan/ | tr -d '\r' | grep -i x-cache-status)" "X-Cache-Status"
expect "https px" "$(r px.test.lan -k https://px.test.lan/big.txt?k=1 | wc -l)" "3000"

v0=$($A GET /webserver | jq -r .config)
docker rm -f be4 >/dev/null 2>&1
docker run -d --name be4 -l ingrest.http.upstreams.px_app.port=80 busybox:1.37.0 sh -c 'mkdir /w && echo be4 > /w/index.html && httpd -f -p 80 -h /w' >/dev/null
found=no
for i in $(seq 1 40); do
	r px.test.lan "http://px.test.lan/?d=$i" | grep -q be4 && { found=yes; break; }
	sleep 0.5
done
expect "discovery adds be4 live" "$found" "yes"
expect "no reload for discovery" "$($A GET /webserver | jq -r .config)" "$v0"
docker stop be4 >/dev/null
errs=0
for i in $(seq 1 30); do [ "$(r px.test.lan -m 70 -o /dev/null -w '%{http_code}' "http://px.test.lan/?e=$i")" = 200 ] || errs=$((errs + 1)); done
expect "backend gone, retries" "$errs" "0"
docker rm -f be4 >/dev/null

seen=$(for i in $(seq 1 20); do r rr.test.lan http://rr.test.lan/; done | sort -u | tr '\n' ' ')
expect "lua least_conn both" "$seen" "be1 be2 "

seen=$(for i in $(seq 1 20); do c http://$IP:15080/; done | sort -u | tr '\n' ' ')
has "stream discovery" "$seen" "be"
fp() { echo | openssl s_client -connect $IP:443 -servername "$1" 2>/dev/null | openssl x509 -noout -fingerprint -sha256 2>/dev/null; }
expect "sni passthrough to a tls backend" "$(fp pt.test.lan)" "$(openssl x509 -in /opt/ingrest/etc/tls/cert.pem -noout -fingerprint -sha256)"
echo "INFO unknown SNI gets: $(echo | openssl s_client -connect $IP:443 -servername nope.test.lan 2>/dev/null | openssl x509 -noout -subject 2>&1 | head -1)"
expect "default server http unknown host" "$(c -o /dev/null -w '%{http_code}' -H 'Host: nope.test.lan' http://$IP/)" "000"

body=$(r st.test.lan -w '\n%{http_code}' http://st.test.lan/missing)
has "stub 404 code" "$body" "404"
has "stub 404 page" "$body" 'class="code'

curl -s --unix-socket /run/ingrest-edge/api/api.sock http://edge/stats >/tmp/stats.json
has "http /stats" "$(jq -c 'keys' /tmp/stats.json 2>&1)" "["
has "http /stats px" "$(cat /tmp/stats.json)" "px"
has "stream stats" "$(python3 -c 'import socket;s=socket.socket(socket.AF_UNIX);s.connect("/run/ingrest-edge/api/stream.sock");print(s.recv(4000)[:400])')" "tcp_app"

ST=$(id st)
$A PUT /shield/sites/$ST '{"mode":"challenge"}' >/dev/null
sleep 2
page=$(r st.test.lan http://st.test.lan/)
has "pow challenge page" "$page" "var C="
sol=$(printf '%s' "$page" | python3 -c '
import sys, re, hashlib
p = sys.stdin.read()
C = re.search(r"var C=\"([^\"]+)\"", p).group(1)
B = int(re.search(r"[,;]B=(\d+)", p).group(1))
n = 0
while True:
    h = hashlib.sha256(f"{C}.{n}".encode()).digest()
    if (int.from_bytes(h[:4], "big") >> (32 - B) if B else 0) == 0:
        print(f"{C}.{n}"); break
    n += 1
')
cookie=$(r st.test.lan -X POST -H "X-Ingrest-Pow: $sol" -D - -o /dev/null http://st.test.lan/.ingrest/pow | tr -d '\r' | grep -i '^set-cookie' | sed 's/^[^:]*: //; s/;.*//')
has "pow verify cookie" "$cookie" "="
expect "pow pass" "$(r st.test.lan -H "Cookie: $cookie" http://st.test.lan/)" "st-ok"
rule=$($A POST /shield/rules '{"name":"vm","action":"block","conditions":[{"field":"path","op":"starts","values":["/zz-blocked"]}]}' | jq -r .rule.id)
$A PUT /shield/sites/$ST '{"mode":"on"}' >/dev/null
sleep 2
expect "shield rule blocks" "$(r st.test.lan -o /dev/null -w '%{http_code}' http://st.test.lan/zz-blocked)" "403"
$A DELETE /shield/rules/$rule >/dev/null
$A PUT /shield/sites/$ST '{"mode":"off"}' >/dev/null

ALOG=/opt/ingrest/edge/logs/access.log
ja4of() {
	local v=""
	for i in $(seq 1 20); do
		v=$(grep -F "$1" "$ALOG" | tail -1 | jq -r .ja4)
		[ -n "$v" ] && break
		sleep 0.5
	done
	echo "$v"
}
solve() {
	python3 -c '
import sys, re, hashlib
p = sys.stdin.read()
C = re.search(r"var C=\"([^\"]+)\"", p).group(1)
B = int(re.search(r"[,;]B=(\d+)", p).group(1))
n = 0
while True:
    h = hashlib.sha256(f"{C}.{n}".encode()).digest()
    if (int.from_bytes(h[:4], "big") >> (32 - B) if B else 0) == 0:
        print(f"{C}.{n}"); break
    n += 1
'
}
odd() {
	python3 - "$IP" "$@" <<'PY'
import socket, ssl, sys
ip, method, path, header = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4] if len(sys.argv) > 4 else ""
ctx = ssl.create_default_context()
ctx.check_hostname = False
ctx.verify_mode = ssl.CERT_NONE
ctx.set_ciphers("ECDHE+AESGCM")
s = ctx.wrap_socket(socket.create_connection((ip, 443), 10), server_hostname="st.test.lan")
req = f"{method} {path} HTTP/1.1\r\nHost: st.test.lan\r\nConnection: close\r\nContent-Length: 0\r\n"
if header:
    req += header + "\r\n"
s.sendall((req + "\r\n").encode())
data = b""
while chunk := s.recv(65536):
    data += chunk
print(data.decode(errors="replace"))
PY
}
$A PUT /shield/fingerprints '{"enabled":true}' >/dev/null
$A PUT /shield/sites/$ST '{"mode":"challenge"}' >/dev/null
sleep 2
q=$RANDOM$RANDOM
r st.test.lan -k -o /dev/null "https://st.test.lan/?ja4h2=$q"
r st.test.lan -k --http1.1 -o /dev/null "https://st.test.lan/?ja4h1=$q"
for i in $(seq 1 12); do r st.test.lan -k --http3-only -o /dev/null "https://st.test.lan/?ja4h3=$q" && break; done
r st.test.lan -o /dev/null "http://st.test.lan/?ja4plain=$q"
has "ja4 h2 through the SNI router" "$(ja4of "ja4h2=$q" | grep -E '^t13d[0-9]{4}h2_[0-9a-f]{12}_[0-9a-f]{12}$')" "t13d"
has "ja4 h1" "$(ja4of "ja4h1=$q" | grep -E '^t13d[0-9]{4}h1_')" "h1_"
has "ja4 h3" "$(ja4of "ja4h3=$q" | grep -E '^q13d[0-9]{4}h3_')" "q13d"
sleep 2
expect "ja4 empty over plain http" "$(grep -F "ja4plain=$q" "$ALOG" | tail -1 | jq -r .ja4)" ""
expect "pow cookie from before fingerprints refused for curl" "$(r st.test.lan -k -H "Cookie: __Host-$cookie" -o /dev/null -w '%{http_code}' https://st.test.lan/)" "403"
sol=$(odd GET / | solve)
own=$(odd POST /.ingrest/pow "X-Ingrest-Pow: $sol" | tr -d '\r' | grep -i '^set-cookie' | sed 's/^[^:]*: //; s/;.*//')
has "pow cookie for an unknown stack" "$own" "__Host-ingrest_pow="
has "pow pass on the same stack" "$(odd GET / "Cookie: $own")" "st-ok"
has "pow cookie handed to curl asks again" "$(r st.test.lan -k -H "Cookie: $own" https://st.test.lan/)" "var C="
sol=$(r st.test.lan -k https://st.test.lan/ | solve)
mine=$(r st.test.lan -k -X POST -H "X-Ingrest-Pow: $sol" -D - -o /dev/null https://st.test.lan/.ingrest/pow | tr -d '\r' | grep -i '^set-cookie' | sed 's/^[^:]*: //; s/;.*//')
expect "pow pass for curl with its own cookie" "$(r st.test.lan -k -H "Cookie: $mine" https://st.test.lan/)" "st-ok"
expect "curl cookie over h3" "$(for i in $(seq 1 12); do o=$(r st.test.lan -k --http3-only -H "Cookie: $mine" https://st.test.lan/) && { echo "$o"; break; }; done)" "st-ok"
$A PUT /shield/sites/$ST '{"mode":"off"}' >/dev/null
$A PUT /shield/fingerprints '{"enabled":false}' >/dev/null

PX=$(id px)
conf=$($A GET /sites/$PX/config)
upd=$($A GET /sites | jq -r ".items[]|select(.name==\"px\")|.updated_at")
broken=$(echo "$conf" | jq -c --arg u "$upd" '{conf: (.content | sub("}\\s*$"; "    location = /broken { proxy_pass http://no-such-host.invalid; }\n}\n")), base_updated_at: $u}')
res=$($A PUT /sites/$PX/conf "$broken")
expect "nginx -t refuses broken conf" "$(echo "$res" | jq -r '.status')" "422"
echo "INFO refusal: $(echo "$res" | jq -c "[.detail, .errors[]?.message]" | head -c 300)"
expect "site alive after refusal" "$(r px.test.lan -o /dev/null -w '%{http_code}' http://px.test.lan/)" "200"

new=$(tail -n +"$((start + 1))" "$LOG")
expect "no alert/crit/segfault in error.log" "$(echo "$new" | grep -cE '\[(alert|crit|emerg)\]|signal 11|core dumped')" "0"
echo "--- error.log [error]/[warn] lines during the run:"
echo "$new" | grep -E '\[(error|warn)\]' | sed -E 's/^[0-9\/ :]+//' | cut -c1-220 | sort | uniq -c | sort -rn | head -15
echo "pass=$pass fail=$fail"
