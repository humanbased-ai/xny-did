# Production DID alerts

These resources use GKE Managed Service for Prometheus and the existing XnY
production ops bridge. The bridge watches firing alerts labeled
`namespace="xny-production"`.

| Alert | Signal |
| --- | --- |
| `DIDResolverHTTP5xxRateHigh` | The dedicated production resolver ingress has more than 5% HTTP 5xx and at least 3 errors in a 5-minute window for 3 minutes. The rule evaluates LB metrics with a 4-minute ingestion offset. |
| `DIDIndexerBaseFinalizedLag` | The indexed checkpoint is more than 90 blocks behind both independent Base finalized RPC references for 3 minutes. |
| `DIDIndexerBaseLagProbeUnavailable` | The collector, indexer checkpoint, or one of the RPC references has failed to provide a valid reading for 5 minutes. |
| `DidResolverRpcFallbackHigh` | Resolver pods make at least 5 RPC fallback attempts after an indexer error in 5 minutes. The separate `did_miss` counter tracks normal RPC confirmations. |

Verify the production ingress URL-map annotation matches `resolver-5xx.yaml`
after recreating the ingress. The Base probe uses a private headless Service to
read the indexer's checkpoint even if the indexer fails readiness. The
resolver metrics listener is private to the cluster and enabled by its
production Deployment manifest.

Apply these resources in the production GKE context. The resolver needs a
release with the metrics listener before enabling its scrape.

```sh
kubectl --context gke_humanbased-ai_asia-southeast1_humanbased-cluster apply -f k8s/monitoring/resolver-5xx.yaml
kubectl --context gke_humanbased-ai_asia-southeast1_humanbased-cluster apply -k k8s/monitoring/base-lag
kubectl --context gke_humanbased-ai_asia-southeast1_humanbased-cluster apply -f k8s/monitoring/rpc-fallback.yaml
node --test k8s/monitoring/base-lag/probe.test.js
```

Check that the LB recording rules, Base lag gauge, and both fallback counter
series have data. When testing a live alert, use a temporary, uniquely named
synthetic rule with the production metric plus an offset. Check the
`ALERTS{alertstate="firing",namespace="xny-production"}` series, then delete
the temporary rule and check it was removed.

## DID indexer finalized heights

The collector scrapes every 30 seconds and exports
`xny_did_indexer_base_height_blocks` for the checkpoint, the indexer's configured
RPC, and two Base finalized references. The source labels are `checkpoint`,
`indexer_rpc`, `reference_1`, and `reference_2`. In production, the collector
uses the same RPC secret as the indexer and uses Tenderly and PublicNode as the
references. A failed source has no height sample for that scrape.

For staging, the overlay selects Base Sepolia. The configured RPC is Tenderly,
and the references are Base and PublicNode. Update the staging collector's RPC
configuration when changing the staging indexer's endpoint.

```sh
kubectl --context gke_humanbased-ai_asia-southeast1_humanbased-cluster apply -k k8s/monitoring/base-lag-staging
```

The following queries require every input height. For staging, replace
`xny-production` with `xny-staging`. The first measures how far the configured
RPC trails both references.

```promql
clamp_min(
  (
    min without (source) (xny_did_indexer_base_height_blocks{namespace="xny-production",job="did-indexer-base-lag",source=~"reference_1|reference_2"})
    and
    (count without (source) (xny_did_indexer_base_height_blocks{namespace="xny-production",job="did-indexer-base-lag",source=~"reference_1|reference_2"}) == 2)
  )
  - ignoring (source)
  xny_did_indexer_base_height_blocks{namespace="xny-production",job="did-indexer-base-lag",source="indexer_rpc"},
  0
)
```

The second measures how far the checkpoint trails the height all three RPCs
can corroborate.

```promql
clamp_min(
  (
    min without (source) (xny_did_indexer_base_height_blocks{namespace="xny-production",job="did-indexer-base-lag",source=~"indexer_rpc|reference_1|reference_2"})
    and
    (count without (source) (xny_did_indexer_base_height_blocks{namespace="xny-production",job="did-indexer-base-lag",source=~"indexer_rpc|reference_1|reference_2"}) == 3)
  )
  - ignoring (source)
  xny_did_indexer_base_height_blocks{namespace="xny-production",job="did-indexer-base-lag",source="checkpoint"},
  0
)
```
