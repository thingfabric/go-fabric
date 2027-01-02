#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright (C) 2026 The go-fabric Authors.
#
# generate.sh writes the database of one upgrade fixture with the released
# code of a tag: it takes the tag's tree from git, builds the generator on it
# in a module of its own and stores what the generator wrote.
#
#   script/upgradefixtures/generate.sh node v0.23.0 sealed
#   script/upgradefixtures/generate.sh controller v0.36.1
#
# The third argument is the variant, "clear" when it is left out. README.md
# says what each fixture holds. UPGRADE_FIXTURES_WORK names a directory to
# build in and keep; a temporary one is used and removed without it.
set -euo pipefail

kind=${1:?node or controller}
tag=${2:?release tag}
variant=${3:-clear}
here=$(cd "$(dirname "$0")" && pwd)
root=$(git -C "$here" rev-parse --show-toplevel)
if [ -n "${UPGRADE_FIXTURES_WORK:-}" ]; then
	work=$UPGRADE_FIXTURES_WORK
	mkdir -p "$work"
else
	work=$(mktemp -d)
	trap 'chmod -R u+w "$work" && rm -rf "${work:?}"' EXIT
fi

name=$tag-$variant

# run builds one program on a tag's tree, in a module of its own, and runs it:
# program directories, tag, build directory. Its output is in the directory's out.
run() {
	local programs=$1 on=$2 build=$3 src=$work/src/$2 module program f
	if [ ! -d "$src" ]; then
		mkdir -p "$src"
		git -C "$root" archive "$on" | tar -x -C "$src"
	fi
	module=$(sed -n 's/^module //p' "$src/go.mod")
	rm -rf "${build:?}"
	mkdir -p "$build/out"
	cp "$here/testdata/common/"*.go "$build/"
	# A file with a "releases:" line is for the releases it names only.
	for program in $programs; do
		for f in "$here/testdata/$program/"*.go; do
			if ! grep -q '^// releases:' "$f" || grep -qE "^// releases:.* $on( |\$)" "$f"; then
				cp "$f" "$build/"
			fi
		done
	done
	# The sources name the module's path of today; up to v0.24 it was another.
	MODULE=$module perl -pi -e 's#"thingfabric\.dev/go-fabric/#"$ENV{MODULE}/#' "$build"/*.go
	# The tag's own requirements, so the build takes the versions it was
	# released with.
	sed -e 's/^module .*/module fixture/' "$src/go.mod" >"$build/go.mod"
	cp "$src/go.sum" "$build/go.sum"
	(
		cd "$build"
		export GOWORK=off GOFLAGS=-mod=mod
		go mod edit -require "$module@v0.0.0" -replace "$module=$src"
		go build -o generate .
		FIXTURE_OUT=$build/out FIXTURE_TAG=$tag FIXTURE_VARIANT=$variant \
			FIXTURE_COMMIT=$(git -C "$root" rev-list -n 1 "$tag") \
			FIXTURE_COMMAND="script/upgradefixtures/generate.sh $kind $tag $variant" \
			./generate
	)
}

build=$work/$kind-$name
case $kind-$tag in
node-v0.1.0 | node-v0.2.0 | node-v0.3.1)
	# No release before v0.4.0 issues certificates.
	run credentials v0.4.0 "$work/credentials"
	export FIXTURE_CREDENTIALS=$work/credentials/out/credentials.json
	run early "$tag" "$build"
	;;
node-*) run live "$tag" "$build" ;;
controller-v0.4.0) run "stack controlstore" "$tag" "$build" ;;
controller-*)
	# The variant after-<release> starts on that release's fixture: an
	# operator who went back to the older release for a while.
	if [[ $variant == after-* ]]; then
		export FIXTURE_PREVIOUS=$work/previous
		mkdir -p "$FIXTURE_PREVIOUS"
		from=$root/controller/testdata/upgrade/${variant#after-}-clear
		gzip -dc "$from.db.gz" >"$FIXTURE_PREVIOUS/controller.db"
		gzip -dc "$from.keys.json.gz" >"$FIXTURE_PREVIOUS/keys.json"
		cp "$from.json" "$FIXTURE_PREVIOUS/expect.json"
	fi
	run "controller controlstore" "$tag" "$build"
	;;
*)
	echo "generate.sh: no program for $kind $tag" >&2
	exit 1
	;;
esac
case $kind in
node) dest=$root/node/testdata/upgrade ;;
controller) dest=$root/controller/testdata/upgrade ;;
esac
mkdir -p "$dest"
for f in "$build/out/"*-wal "$build/out/"*-shm; do
	[ ! -s "$f" ] || { echo "generate.sh: $f is not empty: the database was not closed" >&2 && exit 1; }
done
gzip -9 -n -c "$build/out/$kind.db" >"$dest/$name.db.gz"
gzip -9 -n -c "$build/out/keys.json" >"$dest/$name.keys.json.gz"
cp "$build/out/expect.json" "$dest/$name.json"
chmod 644 "$dest/$name".*
ls -l "$dest/$name".*
