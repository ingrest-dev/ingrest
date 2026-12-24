#!/bin/sh
set -eu

: "${TARGET:?ssh target of the Ingrest host, e.g. root@192.0.2.10}"
: "${GEN:?ssh target of the load generator}"
: "${BACKEND:?ssh target of the proxy backend}"
: "${CPU:?CPU line for the report, e.g. AMD Ryzen 7 (Zen 4), up to 4.9 GHz}"

here=$(cd "$(dirname "$0")" && pwd)
out=${OUT:-$here/results-$(date -u +%Y%m%d-%H%M%S)}
secs=${SECS:-30}
warm=${WARM:-5}
vus=${VUS:-64}
base=${BASE:-tuned}
if [ "${QUICK:-0}" = 1 ]; then
	runs=${RUNS:-1}
	modes=${MODES:-"tuned perf shield"}
	cases=${CASES:-"s1k:h2 page-br:h2 proxy:h2 post:h2"}
else
	runs=${RUNS:-3}
	modes=${MODES:-"tuned bare defaults perf shield waf1 waf2 skiplog tuned_end"}
	cases=${CASES:-}
fi
k6=grafana/k6:2.4.0@sha256:d41bb79cd8de5a7ad619b53570e3712633e8bff0937010a5c6c57a4747e7a276
ua="Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"
types="text/plain text/css text/xml text/javascript application/javascript application/json application/xml application/rss+xml application/manifest+json application/ld+json application/xhtml+xml application/wasm image/svg+xml font/ttf font/otf"
edgeconf=/opt/ingrest/edge/conf
template=${TEMPLATE:-starlight}
site=$here/astro-$template.tar.gz
tip=${TARGET#*@}
bip=${BACKEND#*@}
results=$out/results.jsonl
container=ingrest-edge
port=443
mkdir -p "$out"

on() {
	host=$1
	shift
	ssh -o LogLevel=error -o BatchMode=yes "$host" "$@"
}

api() {
	if [ $# -gt 2 ]; then
		printf '%s' "$3" | on "$TARGET" "curl -sS -f --unix-socket /run/ingrest/ingrest.sock -X $1 -H 'Content-Type: application/json' --data-binary @- http://panel/api/v1$2"
	else
		on "$TARGET" "curl -sS -f --unix-socket /run/ingrest/ingrest.sock -X $1 http://panel/api/v1$2"
	fi
}

wait_job() {
	[ -n "$1" ] || return 0
	after=0
	while :; do
		reply=$(api GET "/jobs/$1/wait?timeout_s=55&after=$after") || exit 1
		after=$(printf '%s' "$reply" | jq -r '.next_after // 0')
		[ "$(printf '%s' "$reply" | jq -r .done)" = true ] && break
	done
	state=$(printf '%s' "$reply" | jq -r .job.status)
	[ "$state" = succeeded ] || { echo "job $1: $state" >&2; exit 1; }
}

call() {
	reply=$(api "$@")
	wait_job "$(printf '%s' "$reply" | jq -r '.job_id // empty')"
	printf '%s' "$reply"
}

site_id() { api GET /sites | jq -r --arg n "$1" '.items[] | select(.name == $n) | .id'; }

spec_set() {
	id=$(site_id "$1")
	body=$(api GET "/sites/$id" | jq -c "{type, name, enabled, spec: (.spec | $2)}")
	call PUT "/sites/$id" "$body" >/dev/null
}

setup() {
	if [ ! -f "$site" ]; then
		echo "missing $site: TEMPLATE is starlight or blog" >&2
		exit 1
	fi
	big=$(tar -xzf "$site" -O ./paths.txt | awk -F'\t' '$2 == 1' | sort -t "$(printf '\t')" -k3 -n | tail -n 1 | cut -f1)

	ver=$(on "$TARGET" "docker exec ingrest-edge nginx -v 2>&1" | sed -n 's#.*nginx/\([0-9.]*\).*#\1#p')
	[ -n "$ver" ] || { echo "no edge nginx version" >&2; exit 1; }
	nginx=nginx:$ver
	edge=$(on "$TARGET" "docker inspect -f '{{.Config.Image}}' ingrest-edge")
	echo "edge nginx $ver ($edge), bare and backend image $nginx" >&2

	on "$BACKEND" "mkdir -p /root/bench && cat > /root/bench/backend.conf" <"$here/backend.conf"
	on "$BACKEND" "docker rm -f bench-backend >/dev/null 2>&1; docker run -d --name bench-backend --network host -v /root/bench/backend.conf:/etc/nginx/nginx.conf:ro $nginx >/dev/null"

	if [ -z "$(site_id bench-static)" ]; then
		cert=$(call POST /certificates '{"name":"bench","source":"selfsigned","spec":{"domains":["static.bench.test","proxy.bench.test"]}}' | jq -r .certificate.id)
		call POST /sites "{\"name\":\"bench-static\",\"type\":\"static\",\"spec\":{\"domains\":[\"static.bench.test\"],\"root\":\"public\",\"tls\":{\"certificate\":\"$cert\"}}}" >/dev/null
		call POST /sites "{\"name\":\"bench-proxy\",\"type\":\"proxy\",\"spec\":{\"domains\":[\"proxy.bench.test\"],\"tls\":{\"certificate\":\"$cert\"},\"upstreams\":[{\"name\":\"app\",\"servers\":[{\"address\":\"$bip:8080\"}]}],\"proxy\":{\"upstream\":\"app\"}}}" >/dev/null
	fi
	on "$TARGET" "mkdir -p /root/bench && cat > /root/bench/astro-site.tar.gz" <"$site"
	on "$TARGET" "set -e; d=/srv/sites/bench-static/public; mkdir -p \$d
		head -c 768 /dev/urandom | base64 -w 0 > \$d/1k.html
		rm -rf \$d/astro \$d/fly && mkdir \$d/astro \$d/fly
		tar -xzf /root/bench/astro-site.tar.gz -C \$d/astro
		tar -xzf /root/bench/astro-site.tar.gz -C \$d/fly --exclude='*.gz' --exclude='*.br' --exclude='*.zst'
		rm -f \$d/astro/paths.txt \$d/fly/paths.txt
		chown -R --reference=/srv/sites/bench-static \$d
		cd /root/bench
		[ -f cert.pem ] || openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 30 \
			-subj /CN=static.bench.test -addext subjectAltName=DNS:static.bench.test,DNS:proxy.bench.test \
			-keyout key.pem -out cert.pem 2>/dev/null
		rm -rf public && cp -r \$d public && chown -R root:root public && chmod -R a+rX public
		cp $edgeconf/mime.types mime.types
		mkdir -p logs"
	sed "s/BACKEND/$bip/" "$here/bare.conf" | on "$TARGET" "cat > /root/bench/bare.conf"
	modules=$(on "$TARGET" "grep -E '^load_module .*(brotli|zstd)' $edgeconf/current/edge.conf")
	[ "$(printf '%s\n' "$modules" | wc -l)" -eq 4 ] || { echo "edge has no brotli and zstd modules" >&2; exit 1; }
	printf '%s\n' "$modules" | awk -v t="$types" -v b="$bip" 'NR == FNR { m = m $0 "\n"; next }
		/^MODULES$/ { printf "%s", m; next } { gsub(/TYPES/, t); gsub(/BACKEND/, b); print }' - "$here/tuned.conf" |
		on "$TARGET" "cat > /root/bench/tuned.conf"
	on "$GEN" "mkdir -p /root/bench-k6 && cat > /root/bench-k6/load.js" <"$here/load.js"
	tar -xzf "$site" -O ./paths.txt | on "$GEN" "cat > /root/bench-k6/paths.txt"
	head -c 1000 /dev/zero | tr '\0' x | jq -Rc '{name: "bench", note: .}' | on "$GEN" "cat > /root/bench-k6/body.json"
}

ref() {
	on "$TARGET" "docker rm -f bench-bare bench-tuned >/dev/null 2>&1; rm -f /root/bench/logs/*" || true
	case $1 in
	bare)
		on "$TARGET" "docker run -d --name bench-bare --network host -v /root/bench:/bench:ro -v /root/bench/logs:/bench-logs \
			-v /root/bench/bare.conf:/etc/nginx/nginx.conf:ro $nginx >/dev/null"
		;;
	tuned)
		on "$TARGET" "docker run -d --name bench-tuned --network host -v /root/bench:/bench:ro -v /root/bench/logs:/bench-logs \
			-v $edgeconf/etc/passwd:/etc/passwd:ro -v $edgeconf/etc/group:/etc/group:ro \
			$edge nginx -e stderr -c /bench/tuned.conf -g 'daemon off;' >/dev/null"
		;;
	*) return 0 ;;
	esac
	sleep 2
	on "$TARGET" "docker inspect -f '{{.State.Running}}' bench-$1" | grep -qx true || {
		on "$TARGET" "docker logs bench-$1" >&2
		exit 1
	}
}

shield() {
	for s in bench-static bench-proxy; do
		call PUT "/shield/sites/$(site_id $s)" "{\"mode\":\"$1\"}" >/dev/null
	done
	ids=$(for s in bench-static bench-proxy; do site_id $s; done | jq -Rsc 'split("\n") | map(select(. != ""))')
	for k in generic wordpress-probes; do
		call PUT "/shield/presets/$k" "{\"enabled\":$2,\"sites\":$ids}" >/dev/null
	done
}

modsec() {
	call PUT /webserver/settings "$(api GET /webserver | jq -c --arg on "$1" '.settings | .modules = .modules - ["modsecurity"] + (if $on == "1" then ["modsecurity"] else [] end)')" >/dev/null
}

waf() {
	if [ "$1" = 0 ]; then
		call PUT /shield/waf '{"sites":{},"exclusions":[]}' >/dev/null
		modsec 0
		return
	fi
	modsec 1
	p="{\"mode\":\"block\",\"paranoia\":$1,\"inbound\":5,\"outbound\":4}"
	call PUT /shield/waf "{\"sites\":{\"$(site_id bench-static)\":$p,\"$(site_id bench-proxy)\":$p},\"exclusions\":[]}" >/dev/null
}

static_base='del(.compression, .browser_cache, .logs.skip_static) | .tls.http3 = false'
proxy_base='del(.compression, .cache, .upstreams[0].keepalive) | .tls.http3 = false'
static_perf="$static_base"' | .compression = true | .browser_cache = {"assets": "1y", "media": "1y", "html": "1h"}'
proxy_perf="$proxy_base"' | .compression = true | .cache = {"micro": true} | .upstreams[0].keepalive = 32'

mode() {
	case $1 in
	bare* | tuned*) ;;
	*) ref off && container=ingrest-edge port=443 ;;
	esac
	case $1 in
	bare | bare_end)
		ref bare
		container=bench-bare port=9443
		;;
	tuned | tuned_end)
		ref tuned
		container=bench-tuned port=9443
		;;
	defaults)
		spec_set bench-static "$static_base"
		spec_set bench-proxy "$proxy_base"
		shield off false
		waf 0
		;;
	perf)
		spec_set bench-static "$static_perf"
		spec_set bench-proxy "$proxy_perf"
		shield off false
		waf 0
		;;
	shield | waf1 | waf2)
		spec_set bench-static "$static_perf"
		spec_set bench-proxy "$proxy_perf"
		shield on true
		w=0
		[ "$1" = shield ] || w=${1#waf}
		waf "$w"
		;;
	skiplog)
		spec_set bench-static "$static_perf | .logs = ((.logs // {}) + {skip_static: true})"
		spec_set bench-proxy "$proxy_perf"
		shield on true
		waf 0
		;;
	*)
		echo "unknown mode $1" >&2
		exit 1
		;;
	esac
	sleep 3
}

preflight() {
	for d in astro fly; do
		for e in br zstd gzip; do
			r=$(on "$GEN" "curl -sk -o /dev/null --resolve static.bench.test:$port:$tip -A '$ua' -H 'Accept-Encoding: $e' \
				-w '%{http_code} %header{content-encoding} %header{content-length}' https://static.bench.test:$port/$d$big")
			echo "  $d $e: $r" >&2
			[ "${r%% *}" = 200 ] || { echo "preflight failed for /$d$big" >&2; exit 1; }
		done
		bad=$(on "$GEN" "cut -f1 /root/bench-k6/paths.txt | while read -r p; do
			c=\$(curl -sk -o /dev/null --resolve static.bench.test:$port:$tip -A '$ua' -w '%{http_code}' https://static.bench.test:$port/$d\$p)
			[ \"\$c\" = 200 ] || echo \"\$c /$d\$p\"
		done")
		[ -z "$bad" ] || { printf 'preflight failed:\n%s\n' "$bad" >&2; exit 1; }
	done
}

sample() {
	on "$TARGET" "c=\$(docker inspect -f '{{.Id}}' $container); s=/sys/fs/cgroup/system.slice
		printf '%s %s %s ' \$(awk '/usage_usec/{print \$2}' \$s/docker-\$c.scope/cpu.stat) \$(cat \$s/docker-\$c.scope/memory.current) \$(awk '/usage_usec/{print \$2}' \$s/ingrest.service/cpu.stat)
		awk '/^cpu /{print \$9, \$2+\$3+\$4+\$5+\$6+\$7+\$8+\$9}' /proc/stat"
}

k6run() {
	scen=$1 transport=$2 duration=$3 rate=$4
	host=static.bench.test method=GET enc=identity body= target="-e URLPATH=/1k.html"
	case $scen in
	page-* | fly-*)
		enc=${scen#*-}
		[ "$enc" = id ] && enc=identity
		prefix=/astro
		[ "${scen%%-*}" = fly ] && prefix=/fly
		target="-e PATHS=/s/paths.txt -e PREFIX=$prefix"
		;;
	proxy) host=proxy.bench.test target="-e URLPATH=/" ;;
	post) host=proxy.bench.test target="-e URLPATH=/api" method=POST body=/s/body.json ;;
	esac
	env="-e ORIGIN=https://$host:$port $target -e METHOD=$method -e ENCODING=$enc -e BODY_FILE=$body -e VUS=$vus -e SECS=$duration -e RATE=$rate -e UA='$ua'"
	case $transport in
	h1) env="$env -e GODEBUG=http2client=0" ;;
	newconn) env="$env -e GODEBUG=http2client=0 -e NEWCONN=1" ;;
	esac
	on "$GEN" "docker run --rm --network host --add-host static.bench.test:$tip --add-host proxy.bench.test:$tip -e K6_NO_USAGE_REPORT=true $env -v /root/bench-k6:/s:ro $k6 run --quiet /s/load.js" | tail -n 1
}

measure() {
	m=$1 scen=$2 transport=$3 loop=$4 rate=${5:-}
	set -- $(sample)
	r=$(k6run "$scen" "$transport" "$secs" "$rate")
	set -- "$@" $(sample)
	printf '%s' "$r" | jq -c --arg mode "$m" --arg scen "$scen" --arg tr "$transport" --arg loop "$loop" \
		--argjson c0 "$1" --argjson mem "$7" --argjson p0 "$3" --argjson st0 "$4" --argjson t0 "$5" \
		--argjson c1 "$6" --argjson p1 "$8" --argjson st1 "$9" --argjson t1 "${10}" '
		{mode: $mode, scenario: $scen, transport: $tr, loop: $loop} + . +
		{cpu_ms_per_1k: (if .requests > 0 then ($c1 - $c0) / 1000 / .requests * 1000 else null end),
		 panel_ms_per_1k: (if .requests > 0 then ($p1 - $p0) / 1000 / .requests * 1000 else null end),
		 memory_mb: ($mem / 1048576), steal_pct: (if $t1 > $t0 then ($st1 - $st0) * 100 / ($t1 - $t0) else 0 end)}' | tee -a "$results"
}

mode_cases() {
	if [ -n "$cases" ]; then
		echo "$cases"
		return
	fi
	case $1 in
	tuned) echo "s1k:h2 s1k:h1 s1k:newconn page-br:h2 page-zstd:h2 page-gzip:h2 page-id:h2 fly-br:h2 fly-zstd:h2 fly-gzip:h2 proxy:h2 post:h2" ;;
	bare) echo "s1k:h2 page-id:h2 proxy:h2 post:h2" ;;
	defaults) echo "s1k:h2 s1k:h1 s1k:newconn page-id:h2 proxy:h2 post:h2" ;;
	perf) echo "s1k:h2 page-br:h2 page-zstd:h2 page-gzip:h2 fly-br:h2 fly-zstd:h2 fly-gzip:h2 proxy:h2 post:h2" ;;
	shield) echo "s1k:h2 s1k:newconn page-br:h2 fly-br:h2 proxy:h2 post:h2" ;;
	skiplog) echo "s1k:h2 page-br:h2 fly-br:h2" ;;
	*_end) echo "s1k:h2 page-br:h2" ;;
	*) echo "s1k:h2 page-br:h2 proxy:h2 post:h2" ;;
	esac
}

median() {
	jq -s --arg mode "$1" --arg scen "$2" --arg tr "$3" '[.[] | select(.mode == $mode and .scenario == $scen and .transport == $tr and .loop == "closed") | .rps] | sort | if length > 0 then .[length / 2 | floor] else 0 end' "$results"
}

run_mode() {
	m=$1
	echo "== $m" >&2
	mode "$m"
	preflight
	for c in $(mode_cases "$m"); do
		scen=${c%:*} transport=${c#*:}
		k6run "$scen" "$transport" "$warm" "" >/dev/null
		i=0
		while [ $i -lt "$runs" ]; do
			measure "$m" "$scen" "$transport" closed
			i=$((i + 1))
		done
		rate=$(median "$base" "$scen" "$transport" | jq 'floor / 2 | floor')
		if [ "$rate" -gt 0 ]; then
			measure "$m" "$scen" "$transport" open "$rate"
		fi
	done
}

report() {
	{
		on "$TARGET" "ingrest version; uname -r; nproc; echo 'model name: $CPU'; grep -m1 'cpu MHz' /proc/cpuinfo; docker version --format '{{.Server.Version}}'"
		echo "edge $edge"
		echo "$(basename "$site") $(sha256sum "$site" | cut -d' ' -f1)"
	} >"$out/target.txt"
	BASE=$base MODES=$modes "$here/report.sh" "$out"
}

setup
for m in $modes; do
	run_mode "$m"
done
ref off
report
echo "results in $out" >&2
