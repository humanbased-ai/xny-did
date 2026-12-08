# DID Registry indexer

The worker replays DID Registry logs from the deployment block and polls the RPC
provider for finalized blocks. It checks the chain ID before writing to
PostgreSQL. Registry logs, owner, controller and attribute projections, and the
next-block checkpoint commit together. Chain ID and registry address scope the data.

Controller order follows the registry's set, including moving the last
controller into a freed slot. Array attributes retain their original slot and
bytes after revocation. Custom key-value attributes retain their latest value
until revoked. The first startup against an owner-only database replays its
saved logs to build the new projections. Stop the owner-only writer before
starting the new version.

## Run locally

Use Go 1.24 or later, a dedicated PostgreSQL database, and a Base RPC endpoint
that serves historical logs from the deployment block and supports the
`finalized` block tag. The worker prepares its tables at startup.

| Environment variable | Value |
| --- | --- |
| `DID_INDEXER_NETWORK` | `base` or `base-sepolia` |
| `DID_INDEXER_RPC_URL` | HTTP or HTTPS JSON-RPC URL for the selected network |
| `DID_INDEXER_DATABASE_URL` | PostgreSQL connection string |
| `DID_INDEXER_BATCH_SIZE` | Max blocks per log query, default 500. Set it within the RPC provider's supported range. |
| `DID_INDEXER_LISTEN_ADDR` | Read API listen address, default `127.0.0.1:8080` |
| `DID_INDEXER_STOP_BLOCK` | Optional inclusive finalized block ceiling. The read API continues to serve after the worker reaches it. |

From this directory, run `go run .` with the environment variables set.

## Read API

- `GET /v1/status` returns `chainId`, `registry`, `blockNumber`, and `blockHash`
  for the most recently committed block, plus `synced` to indicate that the
  worker recently verified it had reached the finalized tip.
- `GET /v1/dids/{did}` returns that snapshot alongside `id`, `owner`,
  `controllers`, `kvAttributes`, and `arrayAttributes`. Controllers start with
  the DID itself. Values are hex-encoded bytes. Each array item carries its
  original value and `revoked` flag, with its list position matching the
  registry slot. Arrays without any slots are omitted from `arrayAttributes`.
  An unknown DID or zero owner returns `404` with the same snapshot fields.
- `GET /v1/dids/{did}/history?limit=50` returns the current snapshot, the DID's
  normalized `id`, and `operations` ordered by block number and log index.
  Each entry includes the Registry event name (`event`), `blockNumber`,
  `logIndex`, `blockHash`, `transactionHash`, and hex-encoded ABI `data`.
  This includes registration, ownership changes, controller changes, and both
  kinds of attribute changes. Revoked DIDs retain their history. A DID with no
  indexed operations returns an empty array.
  The limit is 1 to 100 (default 50). Pass `nextAfter` back as `after` until it
  is omitted. Each page reads up to its own committed snapshot, so pages may
  include newly indexed operations. Malformed pagination parameters return `400`.
- `GET /v1/registry/audit` returns the current snapshot and the Registry proxy's
  `Initialized` and `Upgraded` events in block and log order. Each event carries
  `blockNumber`, `blockHash`, `logIndex`, and `transactionHash`, plus a decimal
  string `version` for `Initialized` or a hex `implementation` for `Upgraded`.
  Use `event=Initialized` or `event=Upgraded` to filter. Use `limit` (1–100,
  default 50) and pass `nextAfter` back as `after` with the same filter. Each
  page is bounded by its own committed snapshot. The query uses stored logs
  and works for events indexed before this endpoint was added.
- `GET /health` reports process health. `GET /ready` returns `200` while
  the current checkpoint has recently been verified at the finalized tip.
- Data routes return `503` until the first commit. A malformed DID returns `400`.

`did_indexer_checkpoint.next_block` is the first block the worker still needs
to scan. Compare `next_block - 1` with the RPC provider's finalized block to
measure lag. When the hash of the last committed block changes, the worker
stops. Verify that the RPC provider serves the intended chain before restarting.
If the stored hash belongs to a discarded chain, rebuild into a fresh database
from the deployment block.

## Deploy the production indexer

The [production manifest](../../k8s/xny-production/did-indexer.yaml) deploys the
Base indexer and its dedicated PostgreSQL StatefulSet. Its RPC URL comes from
`xny-secrets` key `INDEXER_RPC_URL`. Before the first apply, create the
`did-indexer-postgres` Secret in `xny-production` with a generated hex password
under the `password` key. Preserve that Secret and the database PVC on redeploy.

On the first backfill, add `DID_INDEXER_STOP_BLOCK` to a temporary copy of the
manifest before applying it. While the indexer is pinned, port-forward the
deployment directly to reach the read API. After comparing the pinned snapshot
with RPC, apply the checked-in manifest to resume tailing finalized blocks. Wait
for the deployment to become ready and verify `synced: true` in `/v1/status`.

## Verify parity with the RPC resolver

Install the resolver's Node dependencies with `npm ci --prefix services/resolver`,
then run from the repository root:

```sh
DID_INDEXER_NETWORK=base-sepolia services/did-indexer/check-rpc-parity.sh
```

Set `DID_INDEXER_DATABASE_URL` to the indexer's PostgreSQL database and
`DID_INDEXER_RPC_URL` to a provider that supports historical `eth_call`.
The check needs read access to the checkpoint, logs, and projection tables.
It automatically exports the latest committed checkpoint and all DIDs from
one read-only transaction, including zero-owner DIDs and registrations whose
projection is missing. The indexer can keep syncing while the check runs.

The checker verifies the RPC chain ID and block hash before and after the run.
It uses that block for every RPC call and compares the resolver backend output
and rendered DID Document. JSON on stdout summarizes the results. Mismatches
identify the affected DID on stderr. An empty snapshot, mismatch, or read
failure exits nonzero. The temporary snapshot is removed after the run.

Coverage comes from the indexer's saved registrations and projections. To
check specific DIDs against an indexer API pinned with `DID_INDEXER_STOP_BLOCK`,
set `DID_INDEXER_URL` and run
`node services/resolver/scripts/check-indexer-parity.js /path/to/dids.txt`.
The file takes one DID per line, including DIDs expected to be absent.

Run `go test ./...` for scanner and ABI checks. Set
`DID_INDEXER_TEST_DATABASE_URL` to a PostgreSQL URL for a disposable test
database to also exercise the read API, projection replay, transactions, and
concurrent writers. The integration tests use isolated schemas.

## Scan metrics

Managed Prometheus scrapes the staging and production indexers at `/metrics`
every 15 seconds. The production PodMonitoring is checked in separately from
the indexer workload manifest.

- `did_indexer_scan_batch_duration_seconds` covers an entire scan attempt,
  including RPC calls and the database transaction. Its outcomes are
  `committed`, `idle` (no checkpoint advance), and `error`.
- `did_indexer_checkpoint_last_commit_timestamp_seconds` advances after a
  successful checkpoint transaction. It starts at zero after a restart until
  the process makes its first commit.
- `did_indexer_scan_in_flight_since_timestamp_seconds` is the Unix start time of
  an active attempt and is zero between attempts. With the staging
  `namespace` and `job` selectors, use
  `time() - (did_indexer_scan_in_flight_since_timestamp_seconds > 0)`
  to see elapsed time even while a batch is blocked.

Compare the checkpoint and indexer's finalized RPC height from
`xny_did_indexer_base_height_blocks`. When the RPC height jumps and the
checkpoint catches up, the commit timestamp advances and the committed
histogram records the batch duration. When the checkpoint stays behind the
indexer's RPC, a growing in-flight age with an unchanged commit timestamp
shows an active attempt taking longer. Use the two reference RPC heights to
identify a lagging upstream and the error histogram to spot failed attempts.
