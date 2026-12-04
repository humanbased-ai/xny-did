'use strict';

const counts = { indexer_error: 0, did_miss: 0 };

function recordRpcFallback(reason) {
  counts[reason] += 1;
}

function serveRpcFallbackMetrics(req, res) {
  if (req.method !== 'GET' || req.url !== '/metrics') {
    res.writeHead(404).end();
    return;
  }

  res.writeHead(200, { 'Content-Type': 'text/plain; version=0.0.4; charset=utf-8' });
  res.end([
    '# HELP did_resolver_rpc_fallback_total RPC fallback attempts from the DID indexer backend.',
    '# TYPE did_resolver_rpc_fallback_total counter',
    ...Object.entries(counts).map(([reason, count]) =>
      `did_resolver_rpc_fallback_total{reason="${reason}"} ${count}`
    ),
    '',
  ].join('\n'));
}

module.exports = { recordRpcFallback, serveRpcFallbackMetrics };
