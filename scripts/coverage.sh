#!/usr/bin/env bash
# Measure test coverage across the whole module.
#
# Uses -coverpkg so a package gets credit for lines the integration tests
# (internal/integration) and other packages' tests run, not only its own
# tests. Pass -unit to measure each package by its own tests alone.
#
# Writes coverage/coverage.out and coverage/coverage.html, and prints
# per-package totals sorted by uncovered statements.
#
#   scripts/coverage.sh            # combined
#   scripts/coverage.sh -unit      # per-package tests only
#   scripts/coverage.sh ./internal/tui/...   # limit which tests run
set -euo pipefail

cd "$(dirname "$0")/.."

mode=combined
if [[ "${1:-}" == "-unit" ]]; then
	mode=unit
	shift
fi
pkgs=("$@")
if [[ ${#pkgs[@]} -eq 0 ]]; then
	pkgs=(./internal/... ./cmd/...)
fi

mkdir -p coverage
out=coverage/coverage.out

args=(-count=1 -coverprofile="$out")
if [[ $mode == combined ]]; then
	args+=(-coverpkg=./internal/...,./cmd/...)
fi

go test "${args[@]}" "${pkgs[@]}"

go tool cover -html="$out" -o coverage/coverage.html

# A block can appear once per test binary with -coverpkg; count it covered
# if any binary ran it.
awk '
NR == 1 { next }
{
	n = split($1, a, ":"); key = $1
	stmts[key] = $2
	if ($3 > 0) hit[key] = 1
}
END {
	for (k in stmts) {
		split(k, a, ":"); f = a[1]
		sub("^github.com/joshw/zephyrlily/", "", f)
		sub("/[^/]*$", "", f)
		total[f] += stmts[k]; all += stmts[k]
		if (k in hit) { cov[f] += stmts[k]; allcov += stmts[k] }
	}
	for (p in total)
		printf "%-32s %6d stmts %6d missed %6.1f%%\n", p, total[p], total[p] - cov[p], 100 * cov[p] / total[p]
	printf "TOTAL %s %6.1f%%\n", "'"$mode"'", 100 * allcov / all > "/dev/stderr"
}' "$out" | sort -k4 -rn

echo "HTML report: coverage/coverage.html"
