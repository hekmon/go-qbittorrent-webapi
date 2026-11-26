#!/usr/bin/env bash
#
# Runs the offline checks of a release (no qBittorrent server needed), then prints a PASS/FAIL summary:
#
#   gofmt        no file to reformat (gofmt -l .)
#   vet          go vet ./...
#   vet-386      GOOS=linux GOARCH=386 go vet ./... (32-bit: int is 32 bits there)
#   race         go test -race -count=1 ./... (the offline tests, the fuzz seed corpora, the examples compiled)
#   linux-amd64  the offline tests built for linux/amd64 (a static binary), run in a Docker container
#   linux-386    the same for linux/386
#
# The linux runs catch what a single architecture hides (e.g. float conversions that differ on amd64), on an
# arm64 host too: Docker Desktop runs the amd64 and 386 binaries through its emulation.
#
# Usage: scripts/release-check.sh [-h]
#
# Requirements: bash, the Go toolchain (with cgo, for -race) and docker for the linux runs (the image
# alpine:3.22, pulled if missing). The QBT_* variables are unset: the integration tests run with
# scripts/test-matrix.sh (a release needs both).

set -u -o pipefail

case "${1-}" in
-h | --help)
	sed -n '3,19p' "$0" | sed 's/^# \{0,1\}//'
	exit 0
	;;
"") ;;
*)
	echo "unknown argument: $1" >&2
	exit 2
	;;
esac
for tool in go docker; do
	if ! command -v "$tool" >/dev/null; then
		echo "$tool is required" >&2
		exit 2
	fi
done

runImage="alpine:3.22"
repoRoot="$(cd "$(dirname "$0")/.." && pwd)"
workDir="$(mktemp -d "${TMPDIR:-/tmp}/qbtapi-release-check.XXXXXX")"
cd "$repoRoot" || exit 2
# offline only: no variable of the integration tests
for variable in $(env | sed -n 's/^\(QBT_[A-Z0-9_]*\)=.*/\1/p'); do
	unset "$variable"
done

names=()
results=()
# check runs a named step, its output in the log of the step
check() { # name command...
	local name="$1"
	shift
	echo "── $name: $*"
	if "$@" >"$workDir/$name.log" 2>&1; then
		results+=("PASS")
	else
		results+=("FAIL")
		tail -n 30 "$workDir/$name.log"
	fi
	names+=("$name")
}

unformatted() {
	local files
	files="$(gofmt -l .)" || return 1
	[ -z "$files" ] || {
		echo "files to reformat: $files"
		return 1
	}
}

# linuxTests builds the offline tests for linux/<arch> and runs them in a container (the repository mounted
# read-only as the working directory: the tests read testdata/)
linuxTests() { # arch
	local binary="$workDir/qbtapi-$1.test"
	CGO_ENABLED=0 GOOS=linux GOARCH="$1" go test -c -o "$binary" . || return 1
	if ! docker image inspect "$runImage" >/dev/null 2>&1 && ! docker pull -q "$runImage" >/dev/null; then
		echo "pulling $runImage failed"
		return 1
	fi
	docker run --rm --network none -v "$workDir:/qbtapi-bin:ro" -v "$repoRoot:/qbtapi-src:ro" -w /qbtapi-src "$runImage" \
		"/qbtapi-bin/qbtapi-$1.test" -test.count=1 -test.v
}

echo "logs: $workDir"
check gofmt unformatted
check vet go vet ./...
check vet-386 env GOOS=linux GOARCH=386 go vet ./...
check race go test -race -count=1 ./...
check linux-amd64 linuxTests amd64
check linux-386 linuxTests 386

echo
echo "── summary"
status=0
for i in "${!names[@]}"; do
	printf '%-12s %s\n' "${names[i]}" "${results[i]}"
	[ "${results[i]}" = "PASS" ] || status=1
done
exit "$status"
