# Xny DID Resolver

This is Xny DID resolver, which compatible with [Universal Resolver](https://github.com/decentralized-identity/universal-resolver/) driver.

## Specifications

*   [Decentralized Identifiers](https://w3c.github.io/did-core/)
*   [Decentralized Identifiers (DIDs) v1.0](https://w3c.github.io/did-core/)

## Example DIDs

The identifier for a `did:xny` DID is a 128-bit unsigned integer (`uint128`) rendered as `8-4-4-4-12` hex (a display convention, not an RFC 4122 UUID); the `did:xny:` prefix is case-sensitive.

```
did:xny:95228308-9d75-4dd8-8958-2713b92d3d71
```

## Backends

Resolution uses the `rpc`, `indexer`, or `subgraph` mode selected by `RESOLVER_BACKEND`.
All sources use the same document shape, but must target the same registry contract
on the same chain — the checked-in
`services/indexer/subgraph.yaml` targets Base Sepolia, so a local subgraph built from it
and the Base mainnet rpc defaults would disagree simply by reading two different chains.

| `RESOLVER_BACKEND` | Reads | Needs a secret |
| ------------------ | ----- | -------------- |
| `rpc` (default)    | `DIDRegistry.getDidDocument` over a public Base mainnet RPC endpoint | no |
| `indexer`          | Self-hosted indexer first, with one RPC attempt on a miss, error, or unsynchronized read | no |
| `subgraph`         | Graph first, then one RPC attempt on upstream failure or a missing DID | yes, `RESOLVER_GRAPH_ACCESS_TOKEN` |

The image defaults to `rpc` and starts with no environment variables set, which is what
running as a Universal Resolver driver requires: DIF builds and runs the container on
their own infrastructure from a public `.env`. The self-hosted manifests select their
backend explicitly. Staging selects `indexer` on Base Sepolia with matching RPC settings.

In `indexer` mode, the resolver accepts data when the indexer has recently reached
the finalized head and reports the configured chain and registry. RPC handles misses,
errors, and out-of-sync reads. The indexer attempt has a separate 2-second default
timeout. The next request tries the indexer again. Set `NODE_DEBUG=did-indexer` to
trace successful indexer reads. Indexer results reflect finalized chain state.

Every valid request in `subgraph` mode tries Graph first. A timeout, transport failure,
non-success HTTP status, GraphQL error, invalid JSON, missing expected GraphQL data
or a missing/mismatched document identifier falls back to RPC once. An empty GraphQL `errors` array is not a failure. A valid
`data.diddocument: null` also goes to RPC, so index lag cannot alone produce a false 404.
Only a missing DID on RPC returns 404; an RPC failure remains an error. Invalid DIDs are
rejected before either source is queried. Each next request tries Graph again, with no
sticky state or merged documents. Static warnings identify fallback without logging
upstream URLs, credentials or response bodies.

Each attempt uses `RESOLVER_TIMEOUT_MS` (10 seconds by default), so a request falling back
can take up to twice that budget. There is no Graph retry loop. Failed document assembly
after a successful fetch is an error, not a reason to try another source.

This improves availability, not freshness. A successful Graph response may lag current
chain state, including key revocations, and will be returned without RPC confirmation.
Applications needing current authorization state must not treat error fallback as a
freshness guarantee. The existing finalized payment/anchor delivery checks are unchanged.

| Variable | Backend | Default |
| -------- | ------- | ------- |
| `RESOLVER_BACKEND` | all | `rpc` |
| `RESOLVER_RPC_URL` | all | `https://mainnet.base.org` |
| `RESOLVER_REGISTRY_ADDRESS` | all | `0xf73eD23b998b3987503F4F4Ba4eAb85386ebfCC4` (Base mainnet registry proxy) |
| `RESOLVER_CHAIN_ID` | all | `8453` |
| `RESOLVER_INDEXER_URL` | indexer | none, required |
| `RESOLVER_INDEXER_TIMEOUT_MS` | indexer | `2000` |
| `RESOLVER_GRAPH_URL` | subgraph | none, required |
| `RESOLVER_GRAPH_ACCESS_TOKEN` | subgraph | none, required |
| `RESOLVER_TIMEOUT_MS` | RPC and subgraph attempts | `10000` |

The subgraph can differ from both RPC and the self-hosted indexer: after a controller has been
revoked, the entries of `controller` past the first may come back in a different order.
The registry stores controllers in an `EnumerableSet`, whose removal swaps the last
element into the freed slot, while the subgraph preserves insertion order. The set is the
same either way, and DID Core treats `controller` as a set, but a consumer that hashes or
diffs the serialized document should not assume a stable order.

Base mainnet is the authoritative deployment for `did:xny` resolution
(`docs/xny-did-method.md`), so the rpc defaults point at it. Pointing the resolver at a
testnet deployment means overriding `RESOLVER_RPC_URL`, `RESOLVER_REGISTRY_ADDRESS` and
`RESOLVER_CHAIN_ID` together. Staging sets chain `84532` and registry
`0x49bc9d93B52367b9Fc173C5bA206d0202A89643a`; its RPC endpoint comes from the existing
`xny-secrets/XNY_RPC_URL` reference. The production manifest declares a Base mainnet subgraph,
matching the RPC defaults. Local subgraph configurations must supply matching RPC
settings when their indexed deployment differs from those defaults.

`RESOLVER_CHAIN_ID` configures ethers' static network; it does not independently verify
the actual endpoint's chain. After an operator-approved cutover, explicitly request
`eth_chainId` through the resolver's configured source, require the intended chain, and
check the registry and a known DID before accepting resolution. Do not switch to another
endpoint automatically if these checks fail.

A DID's owner address alone does not supply a VC verification key. An ES256K issuer needs
an active `EcdsaSecp256k1VerificationKey2019` verification method carrying its signing
public key, referenced by `assertionMethod`. Switching backends does not create it.

## Content Negotiation

The resolver honors the `Accept` request header per the
[W3C DID Resolution](https://w3c.github.io/did-resolution/) HTTPS binding:

| `Accept`                                                          | Response                                  | `Content-Type`                                                  |
| ----------------------------------------------------------------- | ----------------------------------------- | --------------------------------------------------------------- |
| `application/did+ld+json` (default / absent / `*/*` / unrecognized) | bare DID Document (JSON-LD)               | `application/did+ld+json`                                       |
| `application/did+json`                                            | bare DID Document                         | `application/did+json`                                          |
| `application/ld+json;profile="https://w3id.org/did-resolution"`   | full DID Resolution Result envelope       | `application/ld+json;profile="https://w3id.org/did-resolution"` |

An `Accept` value that matches none of the above falls back to the default
representation (`application/did+ld+json`) rather than returning `406`, for
Universal Resolver driver robustness.

```
curl -H 'Accept: application/ld+json;profile="https://w3id.org/did-resolution"' \
  http://localhost:8080/1.0/identifiers/did:xny:95228308-9d75-4dd8-8958-2713b92d3d71
```

## Build and Run (Docker)

```
docker build -f ./docker/Dockerfile . -t xny/did-resolver
docker run -p 8080:8080 xny/did-resolver
curl -X GET http://localhost:8080/1.0/identifiers/did:xny:95228308-9d75-4dd8-8958-2713b92d3d71
```

## Build and Run (NodeJS)

```
npm start
```

## Public image

Released images are published to `ghcr.io/humanbased-ai/xny-did-resolver`, tagged with
the version and never with `latest` — the DIF driver docs require a Universal Resolver
entry to pin a version. Both `linux/amd64` and `linux/arm64` are built.

```
docker run -p 8080:8080 ghcr.io/humanbased-ai/xny-did-resolver:1.0.0
curl http://localhost:8080/1.0/identifiers/did:xny:e44c542d-ae34-ff1a-ccad-6202fa680ebd
```

No environment is needed: the image defaults to the rpc backend, which reads Base
mainnet over a public endpoint.

This is a different image from the one the cluster runs. `deploy-resolver.yml` pushes
to a private Artifact Registry on every merge to roll staging; the public image is cut
per release.

### Cutting a release

1. Bump `version` in `services/resolver/package.json` to an `x.y.z` version and merge it
2. Tag the resulting commit **on `main`** as `resolver-v<version>`, and push the tag

`publish-resolver-image.yml` runs the test suite, then builds and publishes. It refuses a
tag whose commit was never `main`'s own tip, one whose version is not `x.y.z`, one whose
version disagrees with `package.json`, and one whose version has already been published —
git tags are mutable, published images should not be.

Tag `main` itself, not the branch commit the bump was authored on. Those are different
commits, and only the first is what CI ran against.

The `resolver-v` prefix is load-bearing: the repo's plain `v1.0.0` / `v1.0.1` / `v1.0.2`
tags version the method specification in `docs/xny-did-method.md`, and the W3C DID method
registry links into one of them.

> **First release only.** A GHCR package is private by default even under a public
> repository. After the first publish, set the package to public in its settings —
> until then an anonymous `docker pull` fails with a 404, which reads like a missing
> image rather than a permissions problem.
