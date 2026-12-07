'use strict';

const { test, before, after, beforeEach } = require('node:test');
const assert = require('node:assert/strict');
const http = require('node:http');
const { Interface, ZeroAddress } = require('ethers');
const { createHttpMetrics, createMetricsHandler } = require('../service/httpMetrics');

const INDEXED_OWNER = '0x000000000000000000000000000000000000001a';
const RPC_OWNER = '0x000000000000000000000000000000000000002b';
const REGISTRY = '0x0000000000000000000000000000000000000049';
const snapshot = {
  chainId: 84532,
  registry: REGISTRY,
  blockNumber: 42,
  blockHash: '0x' + 'a'.repeat(64),
  synced: true,
};
const abi = new Interface([
  'function getDidDocument(uint128 identifier) view returns (uint128 id, address owner, uint128[] controller, tuple(string name, bytes value)[] kvAttributes, tuple(string name, tuple(bytes value, bool revoked)[] values)[] arrayAttributes)',
]);

let indexer;
let rpc;
let metrics;
let resolver;
let indexerCalls;
let rpcCalls;
let indexerReply;
let rpcOwner;
let rpcFails;
let did;
let sequence = 0;

function sendJSON(res, value, status = 200) {
  res.writeHead(status, { 'Content-Type': 'application/json' });
  res.end(JSON.stringify(value));
}

function indexedDocument(id) {
  return { ...snapshot, id, owner: INDEXED_OWNER, controllers: [id], arrayAttributes: [] };
}

before(async () => {
  indexer = http.createServer((req, res) => {
    const id = decodeURIComponent(req.url.split('/').pop());
    indexerCalls.push(id);
    indexerReply(res, id);
  });
  rpc = http.createServer((req, res) => {
    let body = '';
    req.on('data', (chunk) => (body += chunk));
    req.on('end', () => {
      const call = JSON.parse(body);
      rpcCalls.push(call);
      const identifier = abi.decodeFunctionData('getDidDocument', call.params[0].data)[0];
      const payload = rpcFails
        ? { error: { code: -32000, message: 'synthetic RPC failure' } }
        : { result: abi.encodeFunctionResult('getDidDocument', [identifier, rpcOwner, [], [], []]) };
      sendJSON(res, { jsonrpc: '2.0', id: call.id, ...payload });
    });
  });
  metrics = http.createServer(createMetricsHandler(createHttpMetrics()));
  await Promise.all([indexer, rpc, metrics].map((server) => new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))));
  process.env.NODE_CONFIG = JSON.stringify({
    RESOLVER_BACKEND: 'indexer',
    RESOLVER_INDEXER_URL: `http://127.0.0.1:${indexer.address().port}`,
    RESOLVER_INDEXER_TIMEOUT_MS: 250,
    RESOLVER_RPC_URL: `http://127.0.0.1:${rpc.address().port}`,
    RESOLVER_REGISTRY_ADDRESS: REGISTRY,
    RESOLVER_CHAIN_ID: snapshot.chainId,
    RESOLVER_TIMEOUT_MS: 500,
  });
  resolver = require('../service/resolver');
});

beforeEach(() => {
  // Unique DIDs prevent ethers' short request cache from hiding calls.
  did = `did:xny:22222222-2222-2222-2222-${(++sequence).toString(16).padStart(12, '0')}`;
  indexerCalls = [];
  rpcCalls = [];
  indexerReply = (res, id) => sendJSON(res, indexedDocument(id));
  rpcOwner = RPC_OWNER;
  rpcFails = false;
});

after(async () => {
  await Promise.all([indexer, rpc, metrics].map((server) => new Promise((resolve) => {
    server.closeAllConnections();
    server.close(resolve);
  })));
});

async function resolvesThroughRPC() {
  const document = await resolver.resolve(did);
  assert.equal(document.id, did);
  assert.equal(document.owner, RPC_OWNER);
  assert.deepEqual(indexerCalls, [did]);
  assert.equal(rpcCalls.length, 1);
  assert.equal(rpcCalls[0].method, 'eth_call');
  assert.equal(rpcCalls[0].params[0].to, REGISTRY);
}

test('a synced indexer on the expected deployment is preferred to RPC', async () => {
  assert.equal((await resolver.resolve(did)).owner, INDEXED_OWNER);
  assert.deepEqual(indexerCalls, [did]);
  assert.equal(rpcCalls.length, 0);
});

for (const [name, reply] of [
  ['HTTP 503', (res) => sendJSON(res, {}, 503)],
  ['fresh indexer miss', (res) => sendJSON(res, { ...snapshot, error: 'notFound' }, 404)],
  ['unsynced indexer', (res, id) => sendJSON(res, { ...indexedDocument(id), synced: false })],
  ['absent synchronization state', (res, id) => sendJSON(res, { ...indexedDocument(id), synced: undefined })],
  ['wrong chain', (res, id) => sendJSON(res, { ...indexedDocument(id), chainId: 8453 })],
  ['wrong registry', (res, id) => sendJSON(res, { ...indexedDocument(id), registry: ZeroAddress })],
  ['malformed response', (res, id) => sendJSON(res, { ...indexedDocument(id), arrayAttributes: {} })],
  ['timed out indexer', () => {}],
]) {
  test(`${name} falls back to the configured RPC once`, async () => {
    indexerReply = reply;
    await resolvesThroughRPC();
  });
}

test('RPC confirms notFound after an indexer miss', async () => {
  indexerReply = (res) => sendJSON(res, { ...snapshot, error: 'notFound' }, 404);
  rpcOwner = ZeroAddress;
  await assert.rejects(() => resolver.resolve(did), (err) => err.status === 404 && err.code === 'notFound');
  assert.equal(rpcCalls.length, 1);
});

test('RPC failure propagates after an indexer failure', async () => {
  indexerReply = (res) => sendJSON(res, {}, 503);
  rpcFails = true;
  await assert.rejects(() => resolver.resolve(did), (err) => err.status === 500 && err.code === 'internalError');
  assert.equal(rpcCalls.length, 1);
});

test('the next request uses a recovered indexer', async () => {
  indexerReply = (res) => sendJSON(res, {}, 503);
  await resolvesThroughRPC();
  indexerReply = (res, id) => sendJSON(res, indexedDocument(id));
  assert.equal((await resolver.resolve(did)).owner, INDEXED_OWNER);
  assert.deepEqual(indexerCalls, [did, did]);
  assert.equal(rpcCalls.length, 1);
});

test('an invalid DID never calls either upstream', async () => {
  await assert.rejects(() => resolver.resolve('did:xny:invalid'), (err) => err.status === 400 && err.code === 'invalidDid');
  assert.equal(indexerCalls.length, 0);
  assert.equal(rpcCalls.length, 0);
});

async function readFallbackMetrics() {
  const response = await fetch(`http://127.0.0.1:${metrics.address().port}/metrics`);
  assert.equal(response.status, 200);
  assert.match(response.headers.get('content-type'), /^text\/plain; version=0.0.4/);
  const body = await response.text();
  const counts = [...body.matchAll(/^did_resolver_rpc_fallback_total\{reason="([^"]+)"\} (\d+)$/gm)];
  return Object.fromEntries(counts.map(([, reason, count]) => [reason, Number(count)]));
}

test('metrics count fallback attempts separately from normal indexer resolutions', async () => {
  const initial = await readFallbackMetrics();
  await resolver.resolve(did);
  assert.deepEqual(await readFallbackMetrics(), initial);

  const miss = `did:xny:33333333-3333-3333-3333-${sequence.toString(16).padStart(12, '0')}`;
  indexerReply = (res) => sendJSON(res, { ...snapshot, error: 'notFound' }, 404);
  await resolver.resolve(miss);
  assert.deepEqual(await readFallbackMetrics(), { ...initial, did_miss: initial.did_miss + 1 });

  const failure = `did:xny:44444444-4444-4444-4444-${sequence.toString(16).padStart(12, '0')}`;
  indexerReply = (res) => sendJSON(res, {}, 503);
  rpcFails = true;
  await assert.rejects(() => resolver.resolve(failure), (err) => err.status === 500);
  assert.deepEqual(await readFallbackMetrics(), { indexer_error: initial.indexer_error + 1, did_miss: initial.did_miss + 1 });
});
