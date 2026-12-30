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
# A completed verdict is recorded for the exact range and commit
# (.cache/greptile-review.json by default; GREPTILE_CACHE_FILE
# overrides): preflight replays it - clean or blocking - instead of
# spending credits on the same diff again. GREPTILE_FORCE=1 re-reviews;
# an operational failure is never recorded, so it stays retryable.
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

head_sha="$(git rev-parse HEAD)"
cache="${GREPTILE_CACHE_FILE:-$(git rev-parse --show-toplevel)/.cache/greptile-review.json}"

json="$(mktemp)"
err="$(mktemp)"
trap 'rm -f "$json" "$err"' EXIT

if [ "${GREPTILE_FORCE:-0}" != 1 ] && [ -f "$cache" ]; then
	entry="$(jq -c --arg b "$base" --arg h "$head_sha" \
		'select(.base == $b and .head == $h)' "$cache" 2>/dev/null || true)"
	if [ -n "$entry" ]; then
		verdict="$(jq -r '.verdict // empty' <<<"$entry" 2>/dev/null || true)"
		if [ "$verdict" = 0 ]; then
			echo "==> Greptile: ${base}..HEAD was already reviewed clean at ${head_sha:0:10} ($(jq -r '.at // "?"' <<<"$entry")) - skipping; GREPTILE_FORCE=1 re-reviews"
			exit 0
		elif [ "$verdict" -ge 1 ] 2>/dev/null; then
			echo "==> Greptile found $verdict issue(s) in ${base}..HEAD (cached from ${head_sha:0:10}, $(jq -r '.at // "?"' <<<"$entry")) - not spending credits again:"
			jq -r '.findings[] | "  \(.severity) \(.filePath):\(.lineStart) \(.title)"' <<<"$entry"
			score="$(jq -r '.confidence // empty' <<<"$entry")"
			if [ -n "$score" ]; then
				echo "    confidence: $score/5"
			fi
			echo "    details: greptile review get $(jq -r '.id // "unknown"' <<<"$entry")"
			exit 1
		fi
		# A malformed entry is not trusted: fall through to a fresh review.
	fi
fi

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
	elif (.result.body // "" | test("does not establish whether|No review verdict was reached")) then
		"operational: the review reached no verdict"
	else
		"\(.result.findings | length)"
	end' "$json" 2>/dev/null)" ||
	skip "could not parse the review JSON — releasing without it"

# jq succeeds on an empty file with an empty verdict: the CLI printed
# nothing, which is an operational failure, not a findings count
[ -n "$verdict" ] ||
	skip "the review returned no verdict (empty output) — releasing without it"

case "$verdict" in
operational:*) skip "the review did not complete (${verdict#operational:}) — releasing without it" ;;
esac

# Record the verdict for this exact range and commit: preflight does
# not spend credits on a range it has already reviewed. Only a
# completed verdict is recorded - an operational failure stays
# retryable.
rid="$(jq -r '.id // empty' "$json")"
if mkdir -p "$(dirname "$cache")" 2>/dev/null; then
	if jq -n --arg b "$base" --arg h "$head_sha" --argjson v "$verdict" \
		--arg id "$rid" --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
		--arg c "$(jq -r '.result.confidenceScore // empty | tostring' "$json")" \
		--argjson f "$(jq -c '[.result.findings[] |
			{severity: (.severity // "?"), filePath: (.filePath // "?"),
			 lineStart: (.lineStart // "?"), title: (.title // "")}]' "$json")" \
		'{base: $b, head: $h, verdict: $v, id: $id, at: $at, confidence: $c, findings: $f}' \
		>"$cache.tmp" 2>/dev/null && mv "$cache.tmp" "$cache" 2>/dev/null; then
		:
	else
		rm -f "$cache.tmp"
	fi
fi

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
echo "    details: greptile review get ${rid:-unknown}"
exit 1