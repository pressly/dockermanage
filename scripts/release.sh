#!/usr/bin/env bash

# Release the library and the command in lockstep: one commit, tagged vX.Y.Z for the library and
# cmd/dockermanage/vX.Y.Z for the command. The command's go.mod requires the library at the same
# version. The script does not push; it prints the push command.
#
# Before you run it, rename "## [Unreleased]" in CHANGELOG.md to the new version. The script
# includes that change in the release commit.
#
# Usage: scripts/release.sh vX.Y.Z
set -eo pipefail

DIR="$(CDPATH= cd "$(dirname "${0}")/.." && pwd)"
cd "${DIR}"

LIBRARY_MODULE="github.com/pressly/dockermanage"
COMMAND_DIR="cmd/dockermanage"
MAIN_BRANCH="main"

fail() {
	local message="${1}"
	echo "release: ${message}" >&2
	exit 1
}

[ "${#}" -eq 1 ] || fail "usage: scripts/release.sh vX.Y.Z"
VERSION="${1}"
LIBRARY_TAG="${VERSION}"
COMMAND_TAG="${COMMAND_DIR}/${VERSION}"

[[ "${VERSION}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || fail "version must look like v1.2.3: ${VERSION}"
[ "$(git branch --show-current)" = "${MAIN_BRANCH}" ] || fail "run on the ${MAIN_BRANCH} branch"
for tag in "${LIBRARY_TAG}" "${COMMAND_TAG}"; do
	if git rev-parse -q --verify "refs/tags/${tag}" >/dev/null; then
		fail "tag ${tag} already exists"
	fi
done
# Only CHANGELOG.md may have changes.
if [ -n "$(git status --porcelain -- . ':!CHANGELOG.md')" ]; then
	fail "commit or stash your changes first (only CHANGELOG.md may change)"
fi
# Release only a commit that passed CI, because the release commit itself skips CI.
command -v gh >/dev/null || fail "the GitHub CLI (gh) is required to check CI"
HEAD_SHA="$(git rev-parse HEAD)"
CI_RESULT="$(gh run list --repo pressly/dockermanage --workflow CI --commit "${HEAD_SHA}" --limit 1 \
	--json status,conclusion --jq 'if length == 0 then "no CI run" else .[0] | "\(.status) \(.conclusion)" end')"
[ "${CI_RESULT}" = "completed success" ] ||
	fail "CI has not passed for ${HEAD_SHA:0:7} (${CI_RESULT}); push the commit and wait for CI"
grep -q "^## \[${VERSION}\]" CHANGELOG.md || fail "CHANGELOG.md has no \"## [${VERSION}]\" section"

# Pin the command to the library version that it is released with.
(cd "${COMMAND_DIR}" && GOWORK=off go mod edit -require="${LIBRARY_MODULE}@${VERSION}")
# The go.work bootstrap replace is not needed once the version is published.
go work edit -dropreplace="${LIBRARY_MODULE}@${VERSION}"

git add CHANGELOG.md go.work "${COMMAND_DIR}/go.mod"
# Skip CI on the release commit: CI would fetch the new version before the module proxy and the
# checksum database have it, fail, and can leave a cached "not found" for that version.
git commit -m "chore: release ${VERSION} [skip ci]"
git tag "${LIBRARY_TAG}"
git tag "${COMMAND_TAG}"

echo "Tagged ${LIBRARY_TAG} and ${COMMAND_TAG}. Push both in one step:"
echo "  git push --atomic origin ${MAIN_BRANCH} ${LIBRARY_TAG} ${COMMAND_TAG}"
