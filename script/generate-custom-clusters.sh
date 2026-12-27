#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright (C) 2026 The go-fabric Authors.
#
# Extracts the clusters and cluster extensions of matterjs-server's
# packages/custom-clusters as JSON to the standard output, the input of
# script/customsnapshot. Nothing is printed when a step fails.
#
#   script/generate-custom-clusters.sh <matterjs-clone> <matterjs-server-clone>
#
# The matter.js clone stands at the pin of parity/schema.json, clean and with
# its dependencies installed (npm ci --ignore-scripts); of it only the model,
# general and types packages are built. The package is read from the
# matterjs-server clone at the commit of script/testparity/
# matterjsserver_tests.json with git archive, never from its work tree, into a
# temporary directory. It is bundled into one module whose imports of
# @matter/main go to the clone's packages, because the clusters use nothing of
# the rest, and the extractor loads that. The two files this puts into the
# matter.js clone are removed on every exit path.
set -euo pipefail

matterjs=$(cd "${1:?usage: generate-custom-clusters.sh <matterjs-clone> <matterjs-server-clone>}" && pwd)
server=$(cd "${2:?matterjs-server clone}" && pwd)
here=$(cd "$(dirname "$0")" && pwd)
commit=$(node -p 'JSON.parse(require("fs").readFileSync(process.argv[1], "utf8")).commit' "$here/testparity/matterjsserver_tests.json")
esbuild="$matterjs/node_modules/.bin/esbuild"
[ -x "$esbuild" ] || { echo "generate-custom-clusters: no esbuild in $matterjs; run npm ci --ignore-scripts there" >&2; exit 2; }

tmp=$(mktemp -d)
cleanup() {
	rm -rf "$tmp"
	rm -f "$matterjs/.gofabric-extract.mts" "$matterjs/.gofabric-extract.mjs" "$matterjs/.gofabric-custom.mjs"
}
trap cleanup EXIT

git -C "$server" archive "$commit" packages/custom-clusters | tar -x -C "$tmp"
package="$tmp/packages/custom-clusters"

# The definitions are written against one matter.js release. A clone that does
# not contain it may lack what they use, or mean something else by it.
version=$(node -p 'JSON.parse(require("fs").readFileSync(process.argv[1], "utf8")).dependencies["@matter/main"]' "$package/package.json")
git -C "$matterjs" merge-base --is-ancestor "refs/tags/v$version" HEAD ||
	{ echo "generate-custom-clusters: the package needs @matter/main $version, and v$version is no ancestor of the matter.js clone's HEAD" >&2; exit 1; }

(cd "$matterjs" && node_modules/.bin/nacho-build -p packages/types -d) >&2
(
	cd "$matterjs"
	# The tsconfig of the package extends one that is not in the archive.
	"$esbuild" "$package/src/register.ts" --log-level=error --bundle --format=esm --platform=node --target=es2022 --keep-names \
		--tsconfig-raw='{}' \
		--external:@matter/general --external:@matter/model --external:@matter/types '--external:@matter/types/*' \
		--alias:@matter/main/model=@matter/model --alias:@matter/main/types=@matter/types \
		--alias:@matter/main/clusters=@matter/types/clusters --alias:@matter/main=@matter/general \
		--outfile=.gofabric-custom.mjs
	cp "$here/extract-from-matter-js.ts" .gofabric-extract.mts
	"$esbuild" --log-level=warning --format=esm --platform=node .gofabric-extract.mts --outfile=.gofabric-extract.mjs
	node .gofabric-extract.mjs --custom .gofabric-custom.mjs "$package/src"
) >"$tmp/out.json"
cat "$tmp/out.json"
