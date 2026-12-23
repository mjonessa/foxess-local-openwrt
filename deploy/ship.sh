#!/usr/bin/env bash
# make prerelease / make final (RELEASING.md): a whole release in one
# command — preflight, tag, then deploy/publish.sh (build dist/, push,
# wait for the CI draft, wait for the signature, verify, upload,
# publish). The one manual step is signing: publish.sh prints the
# `make sign` command once dist/ is built and takes the signature
# whenever it lands — during the CI wait or after its prompt.
#
#   deploy/ship.sh pre     # vX.Y.Z-rc.N: the next version's next rc
#   deploy/ship.sh final   # vX.Y.Z: the release commit, main and the tag
#
# Preflight, before anything is tagged: a clean main that is not behind
# origin/main, a writer token, CHANGELOG.md passes `changelog check
# -tags`, `go test ./...` passes (SKIP_TESTS=1 skips it: CI runs the
# tests on the tag anyway), and a Greptile review of everything since
# the last final tag blocks on findings (GREPTILE_SKIP=1 skips it; an
# unreachable Greptile — no CLI, no login, no network — warns and
# continues). A final also needs the newest rc of its
# version to have been cut from HEAD — it ships exactly what that rc
# tested (NO_RC=1 overrides it). BUMP=minor|major raises the version
# (deploy/tag.sh). REPO, DIST, POLL and CI_TIMEOUT pass through to
# publish.sh.
#
# A failure after the tag is made leaves the local tag (and, for a
# final, the release commit) in place, and prints the command that
# resumes: `make publish VERSION=…` is safe to re-run.
set -euo pipefail
cd "$(dirname "$0")/.."

die() { echo "ship: $*" >&2; exit 1; }

mode="${1:-}"
case "$mode" in
pre | final) ;;
*) die "usage: $0 pre|final" ;;
esac
DIST="${DIST:-dist}"

REPO="${REPO:-$(git remote get-url origin 2>/dev/null | sed -E 's#^(git@|https://)github\.com[:/]##; s#\.git$##')}"
[ -n "$REPO" ] || die "REPO (owner/repo) is required, or set the origin remote"
command -v gh >/dev/null || die "gh is required (with a write token)"

# gh and its git credential helper use GH_TOKEN; this machine holds the
# repo's writer token as GH_FOXESS_LOCAL (the publish.sh convention)
if [ -n "${GH_FOXESS_LOCAL:-}" ]; then
	GH_TOKEN="$GH_FOXESS_LOCAL"
elif [ -z "${GH_TOKEN:-}" ]; then
	GH_TOKEN="${GITHUB_TOKEN:-}"
fi
[ -n "${GH_TOKEN:-}" ] ||
	die "no writer token in the environment (GH_FOXESS_LOCAL, GH_TOKEN or GITHUB_TOKEN)"
export GH_TOKEN
pushperm="$(gh api "repos/$REPO" --jq '.permissions.push // false' 2>/dev/null || echo false)"
[ "$pushperm" = "true" ] || die "the token cannot write to $REPO"
gh auth setup-git >/dev/null
remote="https://github.com/$REPO.git"

# ---- preflight (nothing is tagged yet) ----
[ -z "$(git status --porcelain)" ] || die "the working tree has changes: commit or stash them first"
branch="$(git symbolic-ref --short HEAD 2>/dev/null || true)"
[ "$branch" = main ] || die "on '${branch:-a detached HEAD}', not main"

echo "==> fetching main and the tags from $REPO"
git fetch -q "$remote" main --tags
upstream="$(git rev-parse FETCH_HEAD)"
git merge-base --is-ancestor "$upstream" HEAD ||
	die "main is behind or has diverged from $REPO's main: pull/rebase first"

echo "==> checking CHANGELOG.md"
go run ./tools/changelog check -tags || die "CHANGELOG.md fails the check (see above)"

if [ "${SKIP_TESTS:-}" != 1 ]; then
	echo "==> go test ./..."
	testlog="$(mktemp -t foxess-ship-test.XXXXXX)"
	if ! go test ./... >"$testlog" 2>&1; then
		# name what failed (a flaky test must be found, not retried away)
		grep -E '^[[:space:]]*(--- FAIL|FAIL|panic:|WARNING: DATA RACE)' "$testlog" | sed 's/^/    /' >&2 || true
		die "the tests fail: go test ./... (full output: $testlog)"
	fi
	rm -f "$testlog"
fi

last="$(git tag -l 'v*.*.*' | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | sort -V | tail -1 || true)"
next="$(go run ./tools/changelog next -from "$last" ${BUMP:+-bump "$BUMP"})" || die "no version (see above)"

if [ "$mode" = final ] && [ "${NO_RC:-}" != 1 ]; then
	rc="$(git tag -l "$next-rc.*" | sort -V | tail -1 || true)"
	[ -n "$rc" ] || die "no prerelease of $next yet: make prerelease first (NO_RC=1 to release without one)"
	[ "$(git rev-parse "$rc^{commit}")" = "$(git rev-parse HEAD)" ] ||
		die "HEAD has changes since $rc: make prerelease again, so the final ships what an rc tested (NO_RC=1 overrides)"
	[ "$(gh release view "$rc" --repo "$REPO" --json isDraft --jq .isDraft 2>/dev/null)" = false ] ||
		die "$rc is not published on GitHub: finish it first (make publish VERSION=$rc)"
	echo "    $next ships $rc's commit"
fi

# Greptile gates the release on its review of everything since the
# last final tag (deploy/greptile-review.sh): findings block it.
if [ "${GREPTILE_SKIP:-}" != 1 ]; then
	if [ -n "$last" ]; then
		deploy/greptile-review.sh "$last" ||
			die "Greptile found issues in ${last}..HEAD: fix them, or release anyway with GREPTILE_SKIP=1"
	else
		echo "==> Greptile: no previous final tag — nothing to review yet"
	fi
fi

# ---- tag ----
out="$(mktemp)"
trap 'rm -f "$out"' EXIT
if [ "$mode" = pre ]; then
	TAG_OUT="$out" PRE=1 BUMP="${BUMP:-}" deploy/tag.sh
else
	TAG_OUT="$out" BUMP="${BUMP:-}" deploy/tag.sh
fi
tag="$(cat "$out")"
[ -n "$tag" ] || die "deploy/tag.sh did not report a tag"

resume() {
	echo >&2
	echo "ship: stopped after tagging $tag (kept locally). To resume:" >&2
	[ "$mode" = pre ] || echo "  git push $remote main" >&2
	echo "  make publish VERSION=$tag" >&2
}
trap 'rc=$?; rm -f "$out"; [ "$rc" -eq 0 ] || resume' EXIT

# a final's release commit goes to main before the tag
if [ "$mode" = final ]; then
	echo "==> pushing main"
	git push -q "$remote" main
fi

# ---- build, push the tag, CI draft, signature, verify, publish ----
deploy/publish.sh "$tag" "$REPO" "$DIST"
