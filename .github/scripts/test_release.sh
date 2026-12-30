#!/usr/bin/env bash
# Tests release-version.sh and release-deps.sh against repositories and go.mod
# files made for each case. Nothing is tagged or pushed outside a temporary
# directory.
#
# Usage: .github/scripts/test_release.sh
set -euo pipefail

scripts=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "${work:?}"' EXIT
failures=0

# check <name> <expected> <command...>: <expected> is "ok:<stdout>" or
# "fail:<text in the error>".
check() {
	local name=$1 expected=$2 out status=0
	shift 2
	out=$("$@" 2>&1) || status=$?
	case "$expected" in
	ok:*)
		if [ "$status" -ne 0 ] || [ "$out" != "${expected#ok:}" ]; then
			echo "FAIL $name: status $status, output: $out"
			failures=$((failures + 1))
			return
		fi
		;;
	fail:*)
		if [ "$status" -eq 0 ] || [[ "$out" != *"${expected#fail:}"* ]]; then
			echo "FAIL $name: status $status, output: $out"
			failures=$((failures + 1))
			return
		fi
		;;
	esac
	echo "ok   $name"
}

# repo <name> <tag...>: a repository with one commit and the given tags.
repo() {
	local dir="$work/$1"
	shift
	git init -q "$dir"
	git -C "$dir" -c user.name=test -c user.email=test@example.com commit -q --allow-empty -m initial
	for tag in "$@"; do git -C "$dir" tag "$tag"; done
	echo "$dir"
}

version() {
	local dir=$1
	shift
	(cd "$dir" && "$scripts/release-version.sh" "$@")
}

empty=$(repo empty)
check "first release from master" "ok:" version "$empty" v0.1.0 refs/heads/master
check "version without v" "fail:must look like" version "$empty" 0.1.0 refs/heads/master
check "version with a suffix" "fail:must look like" version "$empty" v0.1.0-rc.1 refs/heads/master
check "another branch" "fail:Run the release from master" version "$empty" v0.1.0 refs/heads/feature
check "first release that is a patch" "fail:ends in .0" version "$empty" v0.1.1 refs/heads/master
check "patch of a line with no release" "fail:No release of this line" version "$empty" v0.1.1 refs/heads/release-0.1
mkdir "$work/plain"
check "outside a repository" "fail:Could not list the tags" env GIT_CEILING_DIRECTORIES="$work" \
	bash -c 'cd "$1" && "$2" v0.1.0 refs/heads/master' _ "$work/plain" "$scripts/release-version.sh"

tagged=$(repo tagged v0.1.0 v0.1.1 v0.2.0 v0.2.1-rc.1 other)
check "patch from master" "ok:v0.2.0" version "$tagged" v0.2.1 refs/heads/master
check "minor from master" "ok:v0.2.0" version "$tagged" v0.3.0 refs/heads/master
check "existing tag" "fail:already exists" version "$tagged" v0.2.0 refs/heads/master
check "older than the latest tag" "fail:not greater than the latest tag v0.2.0" version "$tagged" v0.1.2 refs/heads/master
check "new minor line that is a patch" "fail:ends in .0" version "$tagged" v0.3.1 refs/heads/master
check "patch from a release branch" "ok:v0.1.1" version "$tagged" v0.1.2 refs/heads/release-0.1
check "minor from a release branch" "fail:only ships patch releases" version "$tagged" v0.3.0 refs/heads/release-0.3
check "release branch of another line" "fail:Run the release from master" version "$tagged" v0.2.1 refs/heads/release-0.1

# deps <name> <go.mod lines...>: runs release-deps.sh on a go.mod with them.
deps() {
	local dir="$work/mod-$1"
	shift
	mkdir -p "$dir"
	{
		echo "module example.com/m"
		echo
		echo "go 1.27"
		echo
		printf '%s\n' "$@"
	} >"$dir/go.mod"
	(cd "$dir" && "$scripts/release-deps.sh")
}

check "released requirements" "ok:" deps released \
	"require example.com/a v1.2.3" \
	"require example.com/b v2.0.0+incompatible" \
	"require example.com/c v1.0.0-rc.1" \
	"require example.com/d v1.2.3-preview.20261230145625-b893137f356c"
check "no requirements" "ok:" deps none
check "commit after a release" "fail:example.com/a@v0.20.1-0.20261230145625-b893137f356c" deps after \
	"require example.com/a v0.20.1-0.20261230145625-b893137f356c"
check "commit with no release" "fail:example.com/a@v0.0.0-20261230145625-b893137f356c" deps untagged \
	"require example.com/a v0.0.0-20261230145625-b893137f356c"
check "commit after a pre-release" "fail:not released" deps pre \
	"require example.com/a v1.0.0-rc.1.0.20261230145625-b893137f356c"
check "commit of an incompatible module" "fail:not released" deps incompatible \
	"require example.com/a v2.0.1-0.20261230145625-b893137f356c+incompatible"
check "commit required indirectly" "ok:" deps indirect \
	"require example.com/a v0.0.0-20261230145625-b893137f356c // indirect"
check "replace of a direct requirement" "fail:replace directive: example.com/a" deps replace \
	"require example.com/a v1.2.3" \
	"replace example.com/a => ../a"
check "replace of another module" "fail:replace directive: example.com/z" deps replace-other \
	"require example.com/a v1.2.3" \
	"replace example.com/z => example.com/y v1.0.0"
check "two commits" "fail:example.com/a@v0.0.0-20261230145625-b893137f356c, example.com/b@v0.0.0-2026" deps two \
	"require example.com/a v0.0.0-20261230145625-b893137f356c" \
	"require example.com/b v0.0.0-20261230145625-b893137f356c"
check "two replace directives" "fail:replace directive: example.com/a, example.com/z" deps two-replaces \
	"require example.com/a v1.2.3" \
	"replace example.com/a => ../a" \
	"replace example.com/z => ../z"

if [ "$failures" -ne 0 ]; then
	echo "$failures failed"
	exit 1
fi
