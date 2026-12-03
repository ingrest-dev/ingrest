#!/bin/sh
set -eu
A=/root/edgelua/api.sh
for n in 1 2 3; do
	docker rm -f be$n >/dev/null 2>&1 || true
	docker run -d --name be$n -l ingrest.http.upstreams.px_app.port=80 -l ingrest.stream.upstreams.tcp_app.port=80 \
		busybox:1.37.0 sh -c "mkdir /w && echo be$n > /w/index.html && seq 1 3000 > /w/big.txt && httpd -f -p 80 -h /w" >/dev/null
done
ip() { docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$1"; }
mkdir -p /srv/sites/st/public && seq 1 5000 > /srv/sites/st/public/big.txt && echo st-ok > /srv/sites/st/public/index.html
cert() {
	$A POST /certificates "{\"name\":\"$1\",\"source\":\"selfsigned\",\"spec\":{\"domains\":[\"$2\"]}}" | jq -r '.certificate.id // .id // .'
}
site() { $A POST /sites "$1" | jq -r '.site.id // .'; }
t=$($A GET /webserver/tuning | jq -c '.quic = true | del(.["$schema"])')
$A PUT /webserver/tuning "$t" | jq -c '{status, detail}'
pkill -f "s_server -accept 127.0.0.1:18443" || true
setsid nohup openssl s_server -accept 127.0.0.1:18443 -cert /opt/ingrest/etc/tls/cert.pem -key /opt/ingrest/etc/tls/key.pem -www >/dev/null 2>&1 < /dev/null &
C1=$(cert edgelua-st st.test.lan); C2=$(cert edgelua-px px.test.lan)
echo "certs $C1 $C2"
sleep 3
site "{\"name\":\"st\",\"type\":\"static\",\"spec\":{\"domains\":[\"st.test.lan\"],\"root\":\"public\",\"compression\":true,\"tls\":{\"certificate\":\"$C1\",\"http3\":true,\"keep_http\":true}}}"
site "{\"name\":\"px\",\"type\":\"proxy\",\"spec\":{\"domains\":[\"px.test.lan\"],\"upstreams\":[{\"name\":\"app\",\"discovery\":true,\"balance\":\"ewma\",\"sticky\":true}],\"proxy\":{\"upstream\":\"app\",\"retry\":true},\"cache\":{\"micro\":true,\"status_header\":true},\"tls\":{\"certificate\":\"$C2\",\"keep_http\":true}}}"
site "{\"name\":\"rr\",\"type\":\"proxy\",\"spec\":{\"domains\":[\"rr.test.lan\"],\"upstreams\":[{\"name\":\"app\",\"servers\":[{\"address\":\"$(ip be1):80\"},{\"address\":\"$(ip be2):80\"}],\"balance\":\"least_conn\",\"sticky\":true}],\"proxy\":{\"upstream\":\"app\"}}}"
site "{\"name\":\"tcp\",\"type\":\"stream\",\"spec\":{\"stream\":{\"port\":15080,\"upstream\":\"app\"},\"upstreams\":[{\"name\":\"app\",\"discovery\":true}]}}"
site "{\"name\":\"pt\",\"type\":\"stream\",\"spec\":{\"domains\":[\"pt.test.lan\"],\"stream\":{\"passthrough\":true,\"port\":443,\"upstream\":\"app\"},\"upstreams\":[{\"name\":\"app\",\"servers\":[{\"address\":\"127.0.0.1:18443\"}]}]}}"
$A GET /sites | jq -r '.items[] | "\(.name) \(.id) \(.status // .state // "")"'
