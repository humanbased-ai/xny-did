'use strict';

const assert = require('node:assert/strict');
const http = require('node:http');
const { test } = require('node:test');
const { createApp } = require('../app');
const { createMetricsHandler } = require('../service/httpMetrics');

test('counts each completed HTTP response by route and status class', async (t) => {
  const { app, httpMetrics } = createApp();
  global.Resolver = {
    async resolve(id) {
      if (id === 'missing') {
        throw Object.assign(new Error('unknown DID'), { status: 404 });
      }
      if (id === 'unavailable') {
        throw Object.assign(new Error('upstream unavailable'), { status: 503 });
      }
      return { id };
    },
  };
  t.after(() => { delete global.Resolver; });

  async function listen(handler) {
    const server = http.createServer(handler);
    t.after(() => new Promise((resolve) => server.close(resolve)));
    await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
    return `http://127.0.0.1:${server.address().port}`;
  }

  const resolver = await listen(app);
  const metrics = await listen(createMetricsHandler(httpMetrics));
  const readMetrics = async () => {
    const response = await fetch(`${metrics}/metrics`);
    assert.equal(response.status, 200);
    return response.text();
  };

  assert.match(await readMetrics(), /route="resolve",status_class="5xx"} 0\n/);
  const requests = [
    ['/1.0/identifiers/did:xny:known', 200],
    ['/1.0/identifiers/did:xny:known?probe=1', 200],
    ['/1.0/identifiers/missing', 404],
    ['/1.0/identifiers/unavailable', 503],
    ['/health', 200],
    ['/missing-route', 404],
  ];
  for (const [path, status] of requests) {
    const response = await fetch(resolver + path);
    assert.equal(response.status, status);
    await response.arrayBuffer();
  }

  const body = await readMetrics();
  assert.match(body, /did_resolver_rpc_fallback_total\{reason="indexer_error"} 0\n/);
  const counts = [...body.matchAll(/^did_resolver_http_requests_total\{route="([^"]+)",status_class="([^"]+)"} (\d+)$/gm)];
  assert.equal(counts.reduce((sum, [, , , count]) => sum + Number(count), 0), requests.length);
  assert.deepEqual(Object.fromEntries(counts.filter(([, , , count]) => count !== '0')
    .map(([, route, status, count]) => [`${route}/${status}`, Number(count)])), {
    'resolve/2xx': 2,
    'resolve/4xx': 1,
    'resolve/5xx': 1,
    'other/2xx': 1,
    'other/4xx': 1,
  });
});
