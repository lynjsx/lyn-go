#!/usr/bin/env bash
# Runs every test of the root module, counts which statements of lyn/, src/, internal/ and cmd/ they reach (also those that
# another package's tests reach) and fails when that is under the minimum. CI runs it on every push.
#
#   scripts/coverage.sh [profile]      default: cover.out; look at it with `go tool cover -html=cover.out`
#
# The minimums are just under what the tests reach. When a change brings one down, test the new code; raise them
# when the number goes up.
set -euo pipefail
cd "$(dirname "$0")/.."

MIN_ALL=97.5      # the whole library
MIN_CONSOLES=97.7 # Lyn Studio, the Admin Console and what reads and writes a project's files
CONSOLES='^(internal/|src/(dev|ui|scaffold)/|src/cli/(scaffold|crud)|src/db/project|src/cache/listing|lyn/(app|request_notes))'

profile=${1:-cover.out}
go test -count=1 -covermode=atomic -coverpkg=./lyn/...,./src/...,./internal/...,./cmd/... -coverprofile="$profile" ./... |
	sed 's/	coverage: .*//' | grep -v 'no test files' || { echo "the tests failed" >&2; exit 1; }

# A block is in the profile once per test binary; it counts when any of them reached it.
awk -v min_all="$MIN_ALL" -v min_consoles="$MIN_CONSOLES" -v consoles="$CONSOLES" '
	/^mode:/ { next }
	{
		sub(/^github\.com\/lynjsx\/lyn-go\//, "")
		statements[$1] = $2
		if ($3 > 0) reached[$1] = 1
	}
	function report(name, got, of, min) {
		share = of ? 100 * got / of : 0
		printf "%-28s %6.2f%% of %d statements (minimum %s%%)\n", name, share, of, min
		return share + 0 >= min + 0
	}
	END {
		for (b in statements) {
			all += statements[b]
			if (b in reached) all_got += statements[b]
			if (b ~ consoles) {
				part += statements[b]
				if (b in reached) part_got += statements[b]
			}
		}
		ok = report("Whole library", all_got, all, min_all)
		if (!report("Studio, Admin, project files", part_got, part, min_consoles)) ok = 0
		if (!ok) print "Coverage is under the minimum: scripts/coverage.sh"
		exit !ok
	}' "$profile"
