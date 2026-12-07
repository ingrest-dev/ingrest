#!/bin/sh
set -u
root=$(cd "$(dirname "$0")/.." && pwd)
scale=${1:-1}
stamp=$(date +%Y%m%d-%H%M)
out="$root/.dev/race-soak/$stamp"
report="$root/docs.local/reports/race-soak-$stamp.md"
mkdir -p "$out" "$root/docs.local/reports"
cd "$root" || exit 1
commit=$(git rev-parse --short HEAD)

plan="jobs;^(TestJobsLinearizable|TestJobsExclusiveGate)\$;$((5000 * scale));1
firewall;^TestFirewallConcurrentEdits\$;$((2000 * scale));1
shield;^TestShieldConcurrentEdits\$;$((1500 * scale));1
egress;^TestEgressConcurrentEdits\$;$((2000 * scale));1
backups;^TestBackupSetConcurrentEdits\$;$((1500 * scale));1
sites;^TestSitesConcurrentEdits\$;$((500 * scale));1
apps;^TestDeployKeyNeverSharedUnderRace\$;-;$((100 * scale))
shield;^(TestEditDuringTrustedSwitchLeavesFreshRender|TestEditRacingSiteDeleteMatchesSerialOrder)\$;100;$((50 * scale))
jobs;.;100;$((10 * scale))
firewall;.;100;$((3 * scale))
shield;.;100;$((3 * scale))
egress;.;100;$((3 * scale))
backups;.;100;$((2 * scale))"

{
	echo "# Race soak $stamp"
	echo
	echo "Commit \`$commit\`, scale $scale, logs \`.dev/race-soak/$stamp/\`."
	echo
} >"$report"

for pkg in jobs firewall shield egress backups sites apps; do
	echo "build $pkg" >>"$out/progress"
	if ! CGO_ENABLED=1 go test -race -c -o "$out/$pkg.test" "./internal/$pkg" >"$out/build-$pkg.log" 2>&1; then
		echo "- BUILD FAILED \`$pkg\`: see \`build-$pkg.log\`" >>"$report"
	fi
done

echo "| Package | Tests | Checks | Count | Result | Time |" >>"$report"
echo "|---|---|---|---|---|---|" >>"$report"
n=0
echo "$plan" | while IFS=';' read -r pkg run checks count; do
	n=$((n + 1))
	log="$out/$n-$pkg.log"
	echo "$(date +%T) start $n $pkg $run" >>"$out/progress"
	start=$(date +%s)
	rapid="-rapid.checks=$checks"
	[ "$checks" = "-" ] && rapid="-test.v"
	(cd "internal/$pkg" && "$out/$pkg.test" -test.run "$run" -test.count "$count" -test.timeout 3h "$rapid" -test.v) >"$log" 2>&1
	rc=$?
	secs=$(($(date +%s) - start))
	res=PASS
	[ "$rc" -ne 0 ] && res="**FAIL**"
	cell=$(printf "%s" "$run" | sed "s/|/\\\\|/g")
	echo "| $pkg | \`$cell\` | $checks | $count | $res | $((secs / 60))m$((secs % 60))s |" >>"$report"
	if [ "$rc" -ne 0 ]; then
		{
			echo
			echo "### FAIL $n: $pkg \`$run\` (log \`$n-$pkg.log\`)"
			echo '```'
			grep -E -- '^--- FAIL|Original traceback|failed after|not linearizable|invariants|DATA RACE|differ|refused|in batch|panic:|rapid.failfile' "$log" | head -40
			echo '```'
		} >>"$out/failures.md"
	fi
	echo "$(date +%T) done $n $res" >>"$out/progress"
done

echo >>"$report"
if [ -s "$out/failures.md" ]; then
	echo "## Failures" >>"$report"
	cat "$out/failures.md" >>"$report"
else
	echo "All runs passed." >>"$report"
fi
echo "$(date +%T) report $report" >>"$out/progress"
