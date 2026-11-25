#!/usr/bin/env bash
#
# Runs the integration tests of the library against real qBittorrent servers (one Docker container per
# qBittorrent version), then prints a per-version PASS/FAIL summary.
#
# Usage: scripts/test-matrix.sh [options] [version...] [-- go test args...]
#
#   version         one or more of the supported versions (default: all of them)
#   -k, --keep      keep the containers after the run (for debugging): their address and the file holding
#                   their password are printed, remove them with the printed command
#   -j, --parallel  test the versions in parallel (default: one after the other)
#   -s, --strict    also fail a version on any skipped test that is not a version gate
#   -h, --help      show this help
#   --              everything after it is passed to `go test` (e.g. -- -run TestTorrentsDomain)
#
# The tests run verbose (go test -v, in the log files): the summary lists the skipped tests of each version,
# either "version gate" (the server version lacks the feature: the skip message starts with
# "[version gate] <test name>:", see skipVersionGate in integration_test.go) or "unexpected" (any other
# skip, e.g. a missing optional fixture). --strict makes an unexpected skip fail the version.
#
# Requirements: bash, docker, curl and the Go toolchain. Each server listens on its own localhost port
# (QBT_MATRIX_BASE_PORT, default 18480, then +1 per version). The exit status is non-zero if any version failed.

set -u -o pipefail

image="qbittorrentofficial/qbittorrent-nox"
allVersions="5.0.0 5.1.2 5.2.4 5.3.1"
basePort="${QBT_MATRIX_BASE_PORT:-18480}"
fixturesDir="/qbtapi-fixtures"
creatorSource="$fixturesDir/creator-source.bin"
searchPlugin="$fixturesDir/qbtapi_dummy.py"
smtpServer="127.0.0.1:2525" # SMTP sink running inside each container (testdata/smtp_sink.py)
smtpSpool="$fixturesDir/mail"
trackerServer="127.0.0.1:6970" # HTTP tracker running inside each container (testdata/tracker.py)
trackerSpool="$fixturesDir/announces"

# imageTag returns the exact (pinned) image tag of a qBittorrent version.
imageTag() {
	case "$1" in
	5.0.0) echo "5.0.0-1" ;;
	5.1.2) echo "5.1.2-2" ;;
	5.2.4) echo "5.2.4-1" ;;
	5.3.1) echo "5.3.1-1" ;;
	*) return 1 ;;
	esac
}

usage() {
	sed -n '3,23p' "$0" | sed 's/^# \{0,1\}//'
}

# ── arguments ────────────────────────────────────────────────
keep=0
parallel=0
strict=0
versions=()
goArgs=()
while [ $# -gt 0 ]; do
	case "$1" in
	-k | --keep) keep=1 ;;
	-j | --parallel) parallel=1 ;;
	-s | --strict) strict=1 ;;
	-h | --help)
		usage
		exit 0
		;;
	--)
		shift
		goArgs=("$@")
		break
		;;
	*)
		if ! imageTag "$1" >/dev/null; then
			echo "unknown option or unsupported version: $1 (supported versions: $allVersions)" >&2
			exit 2
		fi
		versions+=("$1")
		;;
	esac
	shift
done
if [ ${#versions[@]} -eq 0 ]; then
	read -r -a versions <<<"$allVersions"
fi
for tool in docker curl go; do
	if ! command -v "$tool" >/dev/null; then
		echo "$tool is required" >&2
		exit 2
	fi
done

repoRoot="$(cd "$(dirname "$0")/.." && pwd)"
runID="$$"
workDir="$(mktemp -d "${TMPDIR:-/tmp}/qbtapi-matrix.XXXXXX")"
containers=()

cleanup() {
	if [ ${#containers[@]} -eq 0 ]; then
		return
	fi
	if [ "$keep" -eq 1 ]; then
		echo
		echo "containers kept (passwords in $workDir/<version>.pass):"
		for name in "${containers[@]}"; do
			echo "  $name  $(docker port "$name" 2>/dev/null | head -n 1)"
		done
		echo "remove them with: docker rm -f ${containers[*]}"
	else
		docker rm -f "${containers[@]}" >/dev/null 2>&1
	fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# containerName returns the name of the container of a version: the PID of this run makes it unique.
containerName() {
	echo "qbtapi-matrix-$runID-${1//./}"
}

# ── servers ──────────────────────────────────────────────────
startServer() { # version port
	local version="$1" port="$2" name ref
	name="$(containerName "$version")"
	ref="$image:$(imageTag "$version")"
	if ! docker image inspect "$ref" >/dev/null 2>&1 && ! docker pull -q "$ref" >/dev/null; then
		echo "pulling $ref failed" >&2
		return 1
	fi
	# the WebUI validates the Host header: the inner port must be the outer one
	if ! docker run -d --name "$name" --label "qbtapi-matrix=$runID" \
		-e QBT_LEGAL_NOTICE=confirm -e QBT_WEBUI_PORT="$port" \
		-p "127.0.0.1:$port:$port" "$ref" >/dev/null; then
		echo "starting $ref failed" >&2
		return 1
	fi
	containers+=("$name")
}

provisionServer() { # version port
	local version="$1" port="$2" name password="" i
	name="$(containerName "$version")"
	# wait for the WebUI and its temporary password (never printed)
	for i in $(seq 1 120); do
		if [ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/api/v2/app/version")" != "000" ]; then
			password="$(docker logs "$name" 2>&1 | sed -n 's/.*temporary password is provided for this session: *//p' | tail -n 1 | tr -d '\r')"
			if [ -n "$password" ]; then
				break
			fi
		fi
		sleep 0.5
	done
	if [ -z "$password" ]; then
		echo "$version: the WebUI did not answer or no temporary password was logged" >&2
		return 1
	fi
	(umask 077 && printf '%s' "$password" >"$workDir/$version.pass")
	# default save path (owned by the server user) and the optional test fixtures
	if ! docker exec -u 0 "$name" sh -c "mkdir -p /downloads $smtpSpool $trackerSpool && chown qbtUser:qbtUser /downloads $smtpSpool $trackerSpool &&
		head -c 262144 /dev/zero | tr '\\000' q >$creatorSource" ||
		! docker cp -q "$repoRoot/testdata/qbtapi_dummy.py" "$name:$searchPlugin" ||
		! docker cp -q "$repoRoot/testdata/smtp_sink.py" "$name:$fixturesDir/smtp_sink.py" ||
		! docker cp -q "$repoRoot/testdata/tracker.py" "$name:$fixturesDir/tracker.py" ||
		! docker exec -u 0 "$name" chmod -R a+rX "$fixturesDir" ||
		! docker exec -d -u qbtUser "$name" python3 "$fixturesDir/smtp_sink.py" "$smtpServer" "$smtpSpool" ||
		! docker exec -d -u qbtUser "$name" python3 "$fixturesDir/tracker.py" "$trackerServer" "$trackerSpool"; then
		echo "$version: provisioning the server failed" >&2
		return 1
	fi
}

# ── tests ────────────────────────────────────────────────────
runTests() { # version port
	local version="$1" port="$2"
	(
		cd "$repoRoot" &&
			QBT_ADDR="http://127.0.0.1:$port" QBT_USER="admin" QBT_PASS="$(cat "$workDir/$version.pass")" \
				QBT_TEST_CREATOR_SOURCE="$creatorSource" QBT_TEST_SEARCH_PLUGIN="$searchPlugin" \
				QBT_TEST_SMTP_SERVER="$smtpServer" QBT_TEST_SMTP_SPOOL="$smtpSpool" \
				QBT_TEST_TRACKER="$trackerServer" QBT_TEST_TRACKER_SPOOL="$trackerSpool" \
				go test -count=1 -v ${goArgs[@]+"${goArgs[@]}"} ./...
	)
}

ports=()
failedStart=()
for i in "${!versions[@]}"; do
	ports[i]=$((basePort + i))
	startServer "${versions[i]}" "${ports[i]}" || failedStart+=("${versions[i]}")
done
results=()
for i in "${!versions[@]}"; do
	version="${versions[i]}"
	results[i]="FAIL (server setup)"
	case " ${failedStart[*]-} " in *" $version "*) continue ;; esac
	if provisionServer "$version" "${ports[i]}"; then
		results[i]="ready"
	fi
done

echo "logs: $workDir"
for i in "${!versions[@]}"; do
	[ "${results[i]}" = "ready" ] || continue
	version="${versions[i]}"
	log="$workDir/$version.log"
	if [ "$parallel" -eq 1 ]; then
		echo "── qBittorrent $version (http://127.0.0.1:${ports[i]}) started in the background"
		runTests "$version" "${ports[i]}" >"$log" 2>&1 &
		pids[i]=$!
	else
		echo "── qBittorrent $version (http://127.0.0.1:${ports[i]})"
		# the log keeps the verbose output, the console only the failures and the package results
		runTests "$version" "${ports[i]}" 2>&1 | tee "$log" | grep -v -E '^ *(=== (RUN|PAUSE|CONT|NAME)|--- (PASS|SKIP))'
		if [ "${PIPESTATUS[0]}" -eq 0 ]; then results[i]="PASS"; else results[i]="FAIL"; fi
	fi
done
if [ "$parallel" -eq 1 ]; then
	for i in "${!versions[@]}"; do
		[ "${results[i]}" = "ready" ] || continue
		if wait "${pids[i]}"; then results[i]="PASS"; else results[i]="FAIL"; fi
	done
fi

# ── summary ──────────────────────────────────────────────────
# skippedTests prints the names of the skipped tests of a log, gatedTests the ones skipped by a version gate.
skippedTests() { sed -n 's/^ *--- SKIP: \([^ ]*\) .*/\1/p' "$1" | sort -u; }
gatedTests() { sed -n 's/.*\[version gate\] \([^:]*\):.*/\1/p' "$1" | sort -u; }

echo
echo "── summary"
status=0
for i in "${!versions[@]}"; do
	version="${versions[i]}"
	log="$workDir/$version.log"
	skipped=()
	unexpected=()
	if [ -f "$log" ]; then
		while IFS= read -r name; do
			[ -n "$name" ] || continue
			if gatedTests "$log" | grep -qxF -- "$name"; then
				skipped+=("$name (version gate)")
			else
				skipped+=("$name (unexpected)")
				unexpected+=("$name")
			fi
		done < <(skippedTests "$log")
	fi
	if [ "$strict" -eq 1 ] && [ "${results[i]}" = "PASS" ] && [ ${#unexpected[@]} -gt 0 ]; then
		results[i]="FAIL (strict)"
	fi
	note=""
	if [ -f "$log" ]; then
		note="(${#skipped[@]} skipped, ${#unexpected[@]} unexpected, log: $log)"
	fi
	printf '%-6s %-20s %s\n' "$version" "${results[i]}" "$note"
	for name in ${skipped[@]+"${skipped[@]}"}; do
		printf '         skip: %s\n' "$name"
	done
	[ "${results[i]}" = "PASS" ] || status=1
done
exit "$status"
