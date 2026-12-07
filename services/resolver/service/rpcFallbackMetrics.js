'use strict';

const counts = { indexer_error: 0, did_miss: 0 };

function recordRpcFallback(reason) {
  counts[reason] += 1;
}

function formatRpcFallbackMetrics() {
  return [
    '# HELP did_resolver_rpc_fallback_total RPC fallback attempts from the DID indexer backend.',
    '# TYPE did_resolver_rpc_fallback_total counter',
    ...Object.entries(counts).map(([reason, count]) =>
      `did_resolver_rpc_fallback_total{reason="${reason}"} ${count}`
    ),
  ];
}

module.exports = { recordRpcFallback, formatRpcFallbackMetrics };
