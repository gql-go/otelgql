#!/usr/bin/env bash
# Checks the version of a release against the branch it is cut from and the
# tags of the repository. Prints the latest tag the release follows, or
# nothing for the first release.
#
# Usage: .github/scripts/release-version.sh <version> <git-ref>
set -euo pipefail

version=${1:?usage: release-version.sh <version> <git-ref>}
ref=${2:?usage: release-version.sh <version> <git-ref>}

fail() {
	echo "::error::$1" >&2
	exit 1
}

[[ "$version" =~ ^v0\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || fail "Version must look like v0.MINOR.PATCH."

# Releases come from master; release-X.Y branches ship patches of an older
# line, compared with the latest tag of that line.
line="${version%.*}"
case "$ref" in
refs/heads/master) pattern='v*' ;;
"refs/heads/release-${line#v}")
	[ "${version##*.}" != 0 ] || fail "A release branch only ships patch releases."
	pattern="$line.*"
	;;
*) fail "Run the release from master, or from release-X.Y for a patch of version X.Y." ;;
esac

if git rev-parse -q --verify "refs/tags/$version" >/dev/null; then
	fail "Tag $version already exists."
fi

# Only the first release, from master, has no tag to compare with.
tags=$(git tag -l "$pattern" --sort=-v:refname) || fail "Could not list the tags."
latest=$(awk '/^v[0-9]+\.[0-9]+\.[0-9]+$/ { print; exit }' <<<"$tags")
if [ -z "$latest" ] && [ "$ref" != refs/heads/master ]; then
	fail "No release of this line to patch: no tag matches $pattern."
fi
if [ -n "$latest" ] && [ "$(printf '%s\n%s\n' "$latest" "$version" | sort -V | tail -1)" != "$version" ]; then
	fail "$version is not greater than the latest tag $latest."
fi
# The announcement and the API check tell a minor release by its patch number.
if [ "$line" != "${latest%.*}" ] && [ "${version##*.}" != 0 ]; then
	fail "The first release of a minor line ends in .0."
fi

echo "$latest"
