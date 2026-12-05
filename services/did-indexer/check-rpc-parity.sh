#!/bin/sh
set -eu

: "${DID_INDEXER_RPC_URL:?set DID_INDEXER_RPC_URL}"
indexer_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
snapshot=$(mktemp)
trap 'rm -f "$snapshot"' EXIT
trap 'exit 1' HUP INT TERM

(cd "$indexer_dir" && go run . parity-snapshot) > "$snapshot"
node "$indexer_dir/../resolver/scripts/check-indexer-parity.js" --snapshot "$snapshot"
