#!/usr/bin/env bash
# deploy/greptile-review.sh: the release's Greptile gate (RELEASING.md,
# D-023). It reviews everything since a base ref — by default the newest
# final release tag — with the Greptile CLI, and blocks on findings: it
# exits 1 when the review reports any. An operational failure (no CLI,
# no login, repo not connected, network or API error, unparseable
# output) prints a warning and exits 0: an external service must not
# hold a release hostage. ship.sh calls it from the preflight with the
# tag it computed; GREPTILE_SKIP=1 there skips the step entirely.
#
#   deploy/greptile-review.sh [base-ref]
#
# Needs once: npm install -g greptile (Node 22+), greptile login, this
# repo connected to the Greptile org, and jq on the release machine.
set -euo pipefail

warn() { echo "greptile-review: warning: $*" >&2; }

# An operational failure warns and lets the release continue; only
# findings block it.
skip() { warn "$*"; exit 0; }

base="${1:-$(git tag -l 'v*.*.*' | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | sort -V | tail -1 || true)}"
if [ -z "$base" ]; then
	echo "greptile-review: no previous final tag to compare against — skipping"
	exit 0
fi

command -v greptile >/dev/null 2>&1 ||
	skip "the greptile CLI is not installed (npm install -g greptile) — releasing without the review"
command -v jq >/dev/null 2>&1 || skip "jq is not installed — releasing without the review"

json="$(mktemp)"
err="$(mktemp)"
trap 'rm -f "$json" "$err"' EXIT

echo "==> Greptile: reviewing ${base}..HEAD (takes minutes, server-side)"
rc=0
greptile review -b "$base" --agent --json --no-color >"$json" 2>"$err" || rc=$?
[ "$rc" -eq 0 ] ||
	skip "greptile review failed (exit $rc): $(head -c 300 "$err" | tr '\n' ' ') — releasing without it"

# The CLI exits 0 even when the review has findings: the verdict is in
# the JSON, not the exit code.
verdict="$(jq -r '
	if .status != "COMPLETED" then
		"operational: \(.failureReason // .skipReason // .status // "unknown")"
	elif (.result.findings | type) != "array" then
		"operational: a COMPLETED review with no findings list"
	else
		"\(.result.findings | length)"
	end' "$json" 2>/dev/null)" ||
	skip "could not parse the review JSON — releasing without it"

case "$verdict" in
operational:*) skip "the review did not complete (${verdict#operational:}) — releasing without it" ;;
esac

if [ "$verdict" = 0 ]; then
	echo "    Greptile: no findings in ${base}..HEAD"
	exit 0
fi

echo "==> Greptile found $verdict issue(s) in ${base}..HEAD:"
jq -r '.result.findings[] |
	"  \(.severity // "?") \(.filePath // "?"):\(.lineStart // "?") \(.title // "")"' "$json"
score="$(jq -r '.result.confidenceScore // empty' "$json")"
if [ -n "$score" ]; then
	echo "    confidence: $score/5"
fi
rid="$(jq -r '.id // empty' "$json")"
echo "    details: greptile review get ${rid:-unknown}"
exit 1