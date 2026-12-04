'use strict';

const { test } = require('node:test');
const assert = require('node:assert/strict');
const { IndexerBackend } = require('../service/backends/indexer');
const { RpcBackend } = require('../service/backends/rpc');
const { compareDocuments } = require('../scripts/check-indexer-parity');

const DID = 'did:xny:00000000-0000-0000-0000-000000000100';
const OWNER = '0x00000000000000000000000000000000000000ab';
const snapshot = { blockNumber: 42, blockHash: '0x' + 'a'.repeat(64) };

test('the indexer and pinned RPC adapters render the same document', async (t) => {
  const service = '0x' + Buffer.from(JSON.stringify({
    type: 'ExampleService',
    serviceEndpoint: 'https://example.com/identity',
  })).toString('hex');
  const indexer = new IndexerBackend('http://localhost:3000');
  t.mock.method(globalThis, 'fetch', async (url) => {
    assert.equal(url.href, `http://localhost:3000/v1/dids/${encodeURIComponent(DID)}`);
    return Response.json({
      ...snapshot,
      id: DID,
      owner: OWNER,
      controllers: [DID],
      kvAttributes: [],
      arrayAttributes: [{
        name: 'service',
        values: [{ value: service, revoked: true }, { value: service, revoked: false }],
      }],
    });
  });

  const rpc = new RpcBackend();
  t.after(() => rpc.provider.destroy());
  rpc.registry = {
    async getDidDocument(identifier, overrides) {
      assert.equal(identifier, 256n);
      assert.deepEqual(overrides, { blockTag: snapshot.blockNumber });
      return [identifier, OWNER, [], [], [['service', [[service, true], [service, false]]]]];
    },
  };

  const indexed = await indexer.fetchWithSnapshot(DID);
  assert.deepEqual(indexed.snapshot, snapshot);
  const document = await rpc.fetch(DID, snapshot.blockNumber);
  assert.deepEqual(await compareDocuments(DID, indexed.document, document), []);
  assert.equal(document.service[0].id, `${DID}#service_1`);
  const divergent = { ...document, owner: '0x000000000000000000000000000000000000001c' };
  assert.deepEqual(await compareDocuments(DID, indexed.document, divergent), ['backend', 'resolver']);
});

test('an indexer 404 carries a comparison snapshot', async (t) => {
  const indexer = new IndexerBackend('http://localhost:3000');
  t.mock.method(globalThis, 'fetch', () => Response.json(snapshot, { status: 404 }));
  assert.deepEqual(await indexer.fetchWithSnapshot(DID), { snapshot, document: null });
});

test('invalid snapshots are rejected even for unknown DIDs', async (t) => {
  const indexer = new IndexerBackend('http://localhost:3000');
  t.mock.method(globalThis, 'fetch', () => Response.json({}, { status: 404 }));
  await assert.rejects(indexer.fetch(DID), /Invalid indexer response/);
});
