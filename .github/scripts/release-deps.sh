#!/usr/bin/env bash
# Fails unless the go.mod in the current directory can be released: no replace
# directive, and a released version of every module it requires directly
# (AGENTS.md, rule 6).
#
# Usage: .github/scripts/release-deps.sh
set -euo pipefail

fail() {
	# One line: an annotation ends at the first line break.
	echo "::error::${1//$'\n'/, }" >&2
	exit 1
}

mod=$(GOWORK=off go mod edit -json)

# Any replace directive, also of a module that is required indirectly.
replaced=$(jq -r '.Replace[]? | .Old.Path' <<<"$mod")
[ -z "$replaced" ] || fail "go.mod has a replace directive: $replaced"

# What go.mod declares, not what the build selects: a module required further
# down may select a released version over the commit written here.
direct=$(jq -r '.Require[]? | select(.Indirect != true) | "\(.Path)@\(.Version)"' <<<"$mod")
# The three forms of a pseudo-version: vX.0.0-, vX.Y.Z-0. and vX.Y.Z-pre.0.,
# then a timestamp and a commit.
unreleased=$(grep -E -- '@v[0-9]+\.(0\.0-|[0-9]+\.[0-9]+-([^+]*\.)?0\.)[0-9]{14}-[0-9a-f]{12}(\+incompatible)?$' <<<"$direct" || true)
[ -z "$unreleased" ] || fail "go.mod requires versions that are not released: $unreleased"
