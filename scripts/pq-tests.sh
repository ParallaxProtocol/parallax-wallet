#!/usr/bin/env bash
# Prints a `go test` name pattern over the backend's quantum-safe accounts'
# tests, those in backend/pq*_test.go: most of the backend's test time,
# SLH-DSA signing on a development chain. CI runs the backend without them
# (-skip) and runs them apart, in shards side by side (-run).
#
#   scripts/pq-tests.sh        all of them
#   scripts/pq-tests.sh I N    shard I of N (from 1), every Nth in file order
set -euo pipefail
cd "$(dirname "$0")/.."

names=$(sed -n 's/^func \(Test[A-Za-z0-9_]*\)(.*/\1/p' backend/pq*_test.go | grep -vx TestMain)
if [ $# -eq 2 ]; then
	names=$(printf '%s\n' "$names" | awk -v i="$1" -v n="$2" '(NR - 1) % n == i - 1')
elif [ $# -ne 0 ]; then
	echo "usage: $0 [I N]" >&2
	exit 2
fi
[ -n "$names" ] || { echo "$0: no tests" >&2; exit 1; }
printf '^(%s)$\n' "$(printf '%s\n' "$names" | paste -sd'|' -)"
