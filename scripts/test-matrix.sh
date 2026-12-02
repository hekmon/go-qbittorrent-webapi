#!/usr/bin/env bash
#
# Runs the integration tests of the library against real qBittorrent servers (one Docker container per
# qBittorrent version), then prints a per-version PASS/FAIL summary.
#
# Usage: scripts/test-matrix.sh [options] [version...] [-- go test args...]
#
#   version            one or more of the supported versions (default: all of them)
#   -k, --keep         keep the containers after the run (for debugging): their address and the file holding
#                      their password are printed, remove them with the printed command
#   -j, --parallel     test the versions in parallel (default: one after the other)
#   -s, --strict       also fail a version on any skipped test that is not a version gate
#   -n, --no-internet  prove that the suite needs no internet access: the servers run on an internal Docker
#                      network (no route out, checked in each container; a relay container forwards the WebUI
#                      ports) and the tests run with HTTP(S) proxies refusing every non-local request. The test
#                      process itself runs on the host: the proxies only stop the HTTP clients that honour them
#                      (the default client of the library, http.DefaultTransport); a raw dial, a DNS lookup or
#                      an http.Transport without Proxy would still reach the internet from it
#   -h, --help         show this help
#   --                 everything after it is passed to `go test` (e.g. -- -run TestTorrentsDomain)
#
# The tests run verbose (go test -v, in the log files) with the race detector: the summary lists the skipped tests
# of each version, either "version gate" (the server version lacks the feature: the skip message starts with
# "[version gate] <test name>:", see skipVersionGate in integration_test.go) or "unexpected" (any other skip,
# e.g. a missing optional fixture). --strict makes an unexpected skip fail the version.
#
# The servers never contact the public network: each one starts from a qBittorrent.conf without DHT, LSD, PeX,
# port forwarding nor peer country resolution, and the tests only use the fixtures of testdata/ provisioned in its
# container (an SMTP sink, an HTTP tracker, an HTTP server of .torrent files and RSS feeds, and a second
# qBittorrent instance seeding the fixture torrents).
#
# Requirements: bash, docker, curl and the Go toolchain (with cgo, for -race). Each server listens on its own
# localhost port (QBT_MATRIX_BASE_PORT, default 18480, then +1 per version). The exit status is non-zero if any
# version failed. scripts/release-check.sh runs the offline checks of a release (gofmt, vet, other architectures).

set -u -o pipefail

image="qbittorrentofficial/qbittorrent-nox"
allVersions="5.0.0 5.1.2 5.2.4 5.3.1"
basePort="${QBT_MATRIX_BASE_PORT:-18480}"
fixturesDir="/qbtapi-fixtures" # testdata/ is copied there, in each container
creatorSource="$fixturesDir/creator-source.bin"
searchPlugin="$fixturesDir/qbtapi_dummy.py"
searchPlugin2="$fixturesDir/qbtapi_dummy2.py" # a copy under another name and site URL (the server tells the plugins of the results by their site URL)
smtpServer="127.0.0.1:2525"                   # SMTP sink running inside each container (testdata/smtp_sink.py)
smtpSpool="$fixturesDir/mail"
trackerServer="127.0.0.1:6970" # HTTP tracker running inside each container (testdata/tracker.py)
trackerSpool="$fixturesDir/announces"
fixturesServer="127.0.0.1:6980" # HTTP server of the fixtures (testdata/fixture_server.py)
seederWebUI="127.0.0.1:6981"    # seeding qBittorrent instance: WebUI (localhost, no authentication)
seederPeer="127.0.0.1:6882"     # seeding qBittorrent instance: torrenting port
invalidIPFilter="$fixturesDir/invalid-filter.p2b"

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
	sed -n '3,34p' "$0" | sed 's/^# \{0,1\}//'
}

# ── arguments ────────────────────────────────────────────────
keep=0
parallel=0
strict=0
noInternet=0
versions=()
goArgs=()
while [ $# -gt 0 ]; do
	case "$1" in
	-k | --keep) keep=1 ;;
	-j | --parallel) parallel=1 ;;
	-s | --strict) strict=1 ;;
	-n | --no-internet) noInternet=1 ;;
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
for tool in docker curl go awk; do
	if ! command -v "$tool" >/dev/null; then
		echo "$tool is required" >&2
		exit 2
	fi
done

repoRoot="$(cd "$(dirname "$0")/.." && pwd)"
runID="$$-$RANDOM" # the PID alone could be the one of an older run whose containers were kept (-k)
workDir="$(mktemp -d "${TMPDIR:-/tmp}/qbtapi-matrix.XXXXXX")"
network=""
relay=""

# cleanup removes the containers and the network of this run, found by their label (qbtapi-matrix=<run ID>): also
# the one a signal interrupting "docker create" leaves behind before the script knows its name. A signal does not
# interrupt it; without -k, it fails the run if anything of the run is left (by label or by name).
cleanup() {
	trap '' INT TERM
	local names networks
	names="$(docker ps -a --filter "label=qbtapi-matrix=$runID" --format '{{.Names}}' 2>/dev/null | tr '\n' ' ')"
	networks="$(docker network ls --filter "label=qbtapi-matrix=$runID" --format '{{.Name}}' 2>/dev/null | tr '\n' ' ')"
	names="${names% }" networks="${networks% }"
	if [ -z "$names" ] && [ -z "$networks" ]; then
		leftovers
		return
	fi
	if [ "$keep" -eq 1 ]; then
		echo
		echo "containers kept (passwords in $workDir/<version>.pass):"
		for name in $names; do
			echo "  $name  $(docker port "$name" 2>/dev/null | head -n 1)"
		done
		# the servers of --no-internet publish no port (the relay forwards them): their addresses
		for i in "${!ports[@]}"; do
			echo "  qBittorrent ${versions[i]}: http://127.0.0.1:${ports[i]}"
		done
		echo "remove them with: docker rm -f $names${networks:+ && docker network rm $networks}"
	else
		# shellcheck disable=SC2086 # the names hold no space: one argument each
		[ -z "$names" ] || docker rm -f $names >/dev/null 2>&1
		# shellcheck disable=SC2086
		[ -z "$networks" ] || docker network rm $networks >/dev/null 2>&1
		leftovers
	fi
}

# leftovers fails the run (from the EXIT trap) when a container or the network of this run is still there.
leftovers() {
	local left
	left="$(
		docker ps -aq --filter "label=qbtapi-matrix=$runID"
		docker ps -aq --filter "name=^qbtapi-matrix-$runID-"
		docker network ls -q --filter "label=qbtapi-matrix=$runID"
		docker network ls -q --filter "name=^qbtapi-matrix-$runID\$"
	)"
	if [ -n "$left" ]; then
		echo "cleanup failed: containers or networks of this run are left (docker ps -a --filter label=qbtapi-matrix=$runID)" >&2
		exit 1
	fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# containerName returns the name of the container of a version: the ID of this run makes it unique.
containerName() {
	echo "qbtapi-matrix-$runID-${1//./}"
}

# ── servers ──────────────────────────────────────────────────
# hermeticConfig prints the qBittorrent.conf a server starts from: the one the image entrypoint and qBittorrent
# write on a first start (created in a throwaway container without network), without DHT, LSD, PeX, port
# forwarding nor peer country resolution (the GeoIP database download), so that the server never contacts the
# public network, even at startup.
hermeticConfig() { # image reference, WebUI port
	docker run --rm --network none --label "qbtapi-matrix=$runID" -e QBT_LEGAL_NOTICE=confirm -e QBT_WEBUI_PORT="$2" --entrypoint sh "$1" \
		-c '/entrypoint.sh --version >/dev/null 2>&1; cat /config/qBittorrent/config/qBittorrent.conf' |
		iniSet 'BitTorrent|Session\DHTEnabled=false' 'BitTorrent|Session\LSDEnabled=false' \
			'BitTorrent|Session\PeXEnabled=false' 'Network|PortForwardingEnabled=false' \
			'Preferences|Connection\ResolvePeerCountries=false'
}

# iniSet sets keys ("section|key=value" arguments) in the QSettings INI file read on stdin.
iniSet() {
	QBTAPI_INI_SETTINGS="$(printf '%s\n' "$@")" awk '
		BEGIN {
			n = split(ENVIRON["QBTAPI_INI_SETTINGS"], settings, "\n")
			for (i = 1; i <= n; i++) {
				if (settings[i] == "") continue
				bar = index(settings[i], "|")
				section = substr(settings[i], 1, bar - 1)
				line = substr(settings[i], bar + 1)
				if (!(section in lines)) order[++sections] = section
				lines[section] = lines[section] line "\n"
				owned[section SUBSEP substr(line, 1, index(line, "=") - 1)] = 1
			}
		}
		/^\[.*\]$/ {
			current = substr($0, 2, length($0) - 2)
			print
			if (current in lines) { printf "%s", lines[current]; done[current] = 1 }
			next
		}
		index($0, "=") && ((current SUBSEP substr($0, 1, index($0, "=") - 1)) in owned) { next }
		{ print }
		END {
			for (i = 1; i <= sections; i++) if (!(order[i] in done)) printf "\n[%s]\n%s", order[i], lines[order[i]]
		}'
}

startServer() { # version port
	local version="$1" port="$2" name ref
	name="$(containerName "$version")"
	ref="$image:$(imageTag "$version")"
	if ! docker image inspect "$ref" >/dev/null 2>&1 && ! docker pull -q "$ref" >/dev/null; then
		echo "pulling $ref failed" >&2
		return 1
	fi
	mkdir -p "$workDir/$version-profile/qBittorrent/config" || return 1
	if ! hermeticConfig "$ref" "$port" >"$workDir/$version-profile/qBittorrent/config/qBittorrent.conf"; then
		echo "$version: generating the server configuration failed" >&2
		return 1
	fi
	# the WebUI validates the Host header: the inner port must be the outer one
	local networking=(-p "127.0.0.1:$port:$port")
	if [ -n "$network" ]; then
		networking=(--network "$network")
	fi
	if ! docker create --name "$name" --label "qbtapi-matrix=$runID" -e QBT_LEGAL_NOTICE=confirm \
		-e QBT_WEBUI_PORT="$port" "${networking[@]}" "$ref" >/dev/null; then
		echo "creating the container of $ref failed" >&2
		return 1
	fi
	if ! docker cp -q "$workDir/$version-profile/." "$name:/config" || ! docker start "$name" >/dev/null; then
		echo "starting $ref failed" >&2
		return 1
	fi
}

# startRelay starts the relay of --no-internet: published on the default bridge, attached to the internal network.
startRelay() { # version port pairs...
	local specs=() publish=() ref
	ref="$image:$(imageTag "$1")"
	relay="qbtapi-matrix-$runID-relay"
	while [ $# -gt 0 ]; do
		specs+=("$2:$(containerName "$1"):$2")
		publish+=(-p "127.0.0.1:$2:$2")
		shift 2
	done
	if ! docker create --name "$relay" --label "qbtapi-matrix=$runID" "${publish[@]}" --entrypoint python3 "$ref" \
		-u /qbtapi-relay.py "${specs[@]}" >/dev/null; then
		echo "creating the relay container failed" >&2
		return 1
	fi
	docker cp -q "$repoRoot/testdata/tcp_relay.py" "$relay:/qbtapi-relay.py" &&
		docker network connect "$network" "$relay" && docker start "$relay" >/dev/null
}

# seederConfig prints the qBittorrent.conf of the seeding instance (the old WebUI key names: qBittorrent ≥ 5.3
# migrates them).
seederConfig() {
	printf '%s\n' '[BitTorrent]' 'Session\DHTEnabled=false' 'Session\LSDEnabled=false' 'Session\PeXEnabled=false' \
		'Session\QueueingSystemEnabled=false' '' '[LegalNotice]' 'Accepted=true' '' '[Network]' \
		'PortForwardingEnabled=false' '' '[Preferences]' 'Connection\ResolvePeerCountries=false' \
		'WebUI\LocalHostAuth=false'
}

# noRoute checks, inside a container, that the internet is not reachable (no route, no name resolution).
noRoute() { # container
	docker exec "$1" python3 -c '
import socket, sys
for target in (("1.1.1.1", 443), ("8.8.8.8", 53), ("2606:4700:4700::1111", 443)):
    try:
        socket.create_connection(target, 3).close()
    except OSError:
        continue
    sys.exit("%s is reachable" % (target,))
try:
    socket.getaddrinfo("example.com", 443)
except OSError:
    sys.exit(0)
sys.exit("example.com resolves")'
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
	if [ -n "$network" ]; then
		if ! noRoute "$name"; then
			echo "$version: the server can reach the internet" >&2
			return 1
		fi
		noRouteChecked+=("$version")
	fi
	# default save path (owned by the server user), the fixtures and their servers
	if ! docker exec -u 0 "$name" sh -c "mkdir -p /downloads $fixturesDir && chown qbtUser:qbtUser /downloads" ||
		! docker cp -q "$repoRoot/testdata/." "$name:$fixturesDir/" ||
		! docker exec -u 0 "$name" chown -R qbtUser:qbtUser "$fixturesDir" ||
		! seederConfig | docker exec -i -u qbtUser "$name" sh -c "mkdir -p $fixturesDir/seeder/qBittorrent/config &&
			cat >$fixturesDir/seeder/qBittorrent/config/qBittorrent.conf" ||
		! docker exec -u qbtUser "$name" sh -c "mkdir -p $smtpSpool $trackerSpool &&
			head -c 262144 /dev/zero | tr '\\000' q >$creatorSource &&
			sed 's/qbtapi_dummy/qbtapi_dummy2/; s/qbtapi dummy/qbtapi dummy 2/; s|example.invalid|example2.invalid|g' $searchPlugin >$searchPlugin2 &&
			printf 'qbtapi: not a PeerGuardian P2B file\\n' >$invalidIPFilter &&
			python3 $fixturesDir/fixtures.py $fixturesDir/generated $fixturesDir/torrents" ||
		! docker exec -d -u qbtUser "$name" python3 "$fixturesDir/smtp_sink.py" "$smtpServer" "$smtpSpool" ||
		! docker exec -d -u qbtUser "$name" python3 "$fixturesDir/tracker.py" "$trackerServer" "$trackerSpool" ||
		! docker exec -d -u qbtUser "$name" python3 "$fixturesDir/fixture_server.py" "$fixturesServer" "$fixturesDir/generated/torrents"; then
		echo "$version: provisioning the server failed" >&2
		return 1
	fi
	# the seeding instance: the seeded fixtures, from the generated content (it announces to the tracker)
	if ! docker exec -d -u qbtUser "$name" qbittorrent-nox --profile="$fixturesDir/seeder" --confirm-legal-notice \
		--webui-port="${seederWebUI##*:}" --torrenting-port="${seederPeer##*:}" --save-path="$fixturesDir/generated/seed" \
		--add-stopped=false --skip-dialog=true "$fixturesDir/generated/torrents/qbtapi-seeded.torrent" \
		"$fixturesDir/generated/torrents/qbtapi-partial.torrent" "$fixturesDir/generated/torrents/qbtapi-single.bin.torrent" ||
		! docker exec -u qbtUser "$name" python3 "$fixturesDir/fixtures.py" --wait-seeder "http://$seederWebUI" 60; then
		echo "$version: starting the seeding instance failed" >&2
		return 1
	fi
}

# ── tests ────────────────────────────────────────────────────
runTests() { # version port
	local version="$1" port="$2" isolation=()
	if [ -n "$network" ]; then
		# any HTTP(S) request of the test process to a non-local host fails (Go never proxies loopback
		# addresses), and the go command uses the module cache only
		isolation=(HTTP_PROXY=http://127.0.0.1:9 HTTPS_PROXY=http://127.0.0.1:9 http_proxy=http://127.0.0.1:9
			https_proxy=http://127.0.0.1:9 NO_PROXY= no_proxy= GOPROXY=off GOTOOLCHAIN=local)
	fi
	(
		cd "$repoRoot" &&
			env ${isolation[@]+"${isolation[@]}"} \
				QBT_ADDR="http://127.0.0.1:$port" QBT_USER="admin" QBT_PASS="$(cat "$workDir/$version.pass")" \
				QBT_TEST_CREATOR_SOURCE="$creatorSource" QBT_TEST_SEARCH_PLUGIN="$searchPlugin" \
				QBT_TEST_SEARCH_PLUGIN_2="$searchPlugin2" \
				QBT_TEST_SMTP_SERVER="$smtpServer" QBT_TEST_SMTP_SPOOL="$smtpSpool" \
				QBT_TEST_TRACKER="$trackerServer" QBT_TEST_TRACKER_SPOOL="$trackerSpool" \
				QBT_TEST_FIXTURES_URL="http://$fixturesServer" QBT_TEST_SEEDER="$seederPeer" \
				QBT_TEST_INVALID_IP_FILTER="$invalidIPFilter" QBT_TEST_LATEST_VERSION="${allVersions##* }" \
				QBT_TEST_OLDEST_VERSION="${allVersions%% *}" \
				go test -race -count=1 -timeout 30m -v ${goArgs[@]+"${goArgs[@]}"} ./...
	)
}

if [ "$noInternet" -eq 1 ]; then
	network="qbtapi-matrix-$runID"
	if ! docker network create --internal --label "qbtapi-matrix=$runID" "$network" >/dev/null; then
		echo "creating the internal network failed" >&2
		network=""
		exit 1
	fi
fi
ports=()
failedStart=()
noRouteChecked=()
relayPorts=()
for i in "${!versions[@]}"; do
	ports[i]=$((basePort + i))
	if startServer "${versions[i]}" "${ports[i]}"; then
		relayPorts+=("${versions[i]}" "${ports[i]}")
	else
		failedStart+=("${versions[i]}")
	fi
done
if [ -n "$network" ] && [ ${#relayPorts[@]} -gt 0 ] && ! startRelay "${relayPorts[@]}"; then
	echo "starting the relay failed" >&2
	exit 1
fi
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
if [ -n "$network" ]; then
	echo "no internet: the servers run on the internal network $network (no route out checked: ${noRouteChecked[*]-none}), the tests behind refusing proxies"
fi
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
