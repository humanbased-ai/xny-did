'use strict';

const { formatRpcFallbackMetrics } = require('./rpcFallbackMetrics');

const metric = 'did_resolver_http_requests_total';
const statusClasses = ['1xx', '2xx', '3xx', '4xx', '5xx', 'other'];

function createHttpMetrics() {
  // Export zero for each class from startup so that the first response can be
  // measured against a baseline by Prometheus.
  const counts = Object.fromEntries(['resolve', 'other'].map((route) => [
    route,
    Object.fromEntries(statusClasses.map((statusClass) => [statusClass, 0])),
  ]));

  return {
    record(route, statusCode) {
      const statusClass = statusClasses[Math.floor(statusCode / 100) - 1] ?? 'other';
      counts[route][statusClass] += 1;
    },
    format() {
      return [
        `# HELP ${metric} Completed resolver HTTP responses by route and status class.`,
        `# TYPE ${metric} counter`,
        ...Object.entries(counts).flatMap(([route, statuses]) =>
          Object.entries(statuses).map(([statusClass, count]) =>
            `${metric}{route="${route}",status_class="${statusClass}"} ${count}`
          )
        ),
      ];
    },
  };
}

function createMetricsHandler(httpMetrics) {
  return (req, res) => {
    if (req.method !== 'GET' || req.url !== '/metrics') {
      res.writeHead(404).end();
      return;
    }

    res.writeHead(200, { 'Content-Type': 'text/plain; version=0.0.4; charset=utf-8' });
    res.end([...formatRpcFallbackMetrics(), ...httpMetrics.format(), ''].join('\n'));
  };
}

module.exports = { createHttpMetrics, createMetricsHandler };
