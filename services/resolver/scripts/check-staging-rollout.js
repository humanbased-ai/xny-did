'use strict';

const assert = require('node:assert/strict');
const { execFile } = require('node:child_process');
const { promisify } = require('node:util');

const runChild = promisify(execFile);
const knownDID = 'did:xny:00de05e5-3be2-48c3-9753-2b62d4c3c998';
const unknownDID = 'did:xny:ffffffff-ffff-ffff-ffff-ffffffffffff';
const unreachable = 'http://127.0.0.1:1';

const isolatedResolver = `
  const { once } = require('node:events');
  const { createApp } = require('./app');
  global.Resolver = require('./service/resolver');

  async function check() {
    const server = createApp().app.listen(0, '127.0.0.1');
    await once(server, 'listening');
    try {
      const url = 'http://127.0.0.1:' + server.address().port;
      const response = await fetch(url + '/1.0/identifiers/' + process.argv[1], {
        signal: AbortSignal.timeout(25000),
      });
      if (response.status !== 200) {
        throw new Error('HTTP ' + response.status);
      }
      process.stdout.write(JSON.stringify(await response.json()));
    } finally {
      server.close();
    }
  }

  check().catch(() => { process.exitCode = 1; });
`;

async function resolveWithUnavailableBackend(env, label) {
  try {
    const { stdout } = await runChild(process.execPath, ['-e', isolatedResolver, knownDID], {
      env: { ...process.env, ...env },
      timeout: 35000,
    });
    return JSON.parse(stdout);
  } catch {
    throw new Error(label + ' isolated resolver HTTP check failed');
  }
}

async function main() {
  assert.equal(process.env.RESOLVER_BACKEND, 'indexer', 'deployed resolver backend');
  assert.equal(process.env.RESOLVER_CHAIN_ID, '84532', 'deployed resolver chain');
  const indexer = new URL(process.env.RESOLVER_INDEXER_URL);
  const status = await fetch(new URL('/v1/status', indexer), {
    signal: AbortSignal.timeout(5000),
  });
  assert.equal(status.status, 200, 'indexer snapshot HTTP status');
  const snapshot = await status.json();
  assert.equal(snapshot.chainId, 84532);
  assert.equal(snapshot.synced, true, 'indexer must be caught up');
  assert.equal(snapshot.registry.toLowerCase(), process.env.RESOLVER_REGISTRY_ADDRESS.toLowerCase());

  // The isolated HTTP servers use the deployed image and environment. Override only
  // one upstream at a time to prove which path worked without changing the serving pod.
  const [primary, fallback] = await Promise.all([
    resolveWithUnavailableBackend({ RESOLVER_RPC_URL: unreachable }, 'indexer primary'),
    resolveWithUnavailableBackend({ RESOLVER_INDEXER_URL: unreachable }, 'RPC fallback'),
  ]);
  assert.equal(primary.id, knownDID);
  assert.deepEqual(primary, fallback, 'indexer and RPC documents differ');

  const url = 'http://127.0.0.1:8080/1.0/identifiers/';
  const resolved = await fetch(url + knownDID, { signal: AbortSignal.timeout(25000) });
  assert.equal(resolved.status, 200, 'deployed resolver known DID');
  assert.deepEqual(await resolved.json(), primary);
  const missing = await fetch(url + unknownDID, { signal: AbortSignal.timeout(25000) });
  assert.equal(missing.status, 404, 'deployed resolver unknown DID');
  assert.equal((await missing.json()).didResolutionMetadata.error, 'notFound');

  console.log(JSON.stringify({
    chainId: snapshot.chainId,
    indexedBlock: snapshot.blockNumber,
    primary: '200 with RPC unavailable',
    fallback: '200 with indexer unavailable',
    deployedKnownDID: 200,
    deployedUnknownDID: 404,
  }));
}

main().catch((err) => {
  console.error('Staging smoke failed:', err.message);
  process.exitCode = 1;
});
