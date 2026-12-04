'use strict';

const { equal, deepEqual, doesNotMatch, match } = require('node:assert/strict');
const { test } = require('node:test');
const { metrics, probe } = require('./probe');

function mockedProbe({ indexed = 100, references = [210, 201], chains = ['0x2105', '0x2105'] } = {}) {
  const referenceURLs = ['rpc-a', 'rpc-b'];
  return probe(async (url, { body }) => {
    if (url === 'indexer') {
      if (indexed === null) throw new Error('indexer is unreachable');
      return { ok: true, json: async () => ({ chainId: 8453, blockNumber: indexed }) };
    }

    const index = referenceURLs.indexOf(url);
    const message = JSON.parse(body);
    let result;
    if (message.method === 'eth_chainId') {
      result = chains[index];
    } else {
      equal(message.method, 'eth_getBlockByNumber');
      deepEqual(message.params, ['finalized', false]);
      result = { number: '0x' + references[index].toString(16) };
    }
    return { ok: true, json: async () => ({ jsonrpc: '2.0', id: 1, result }) };
  }, 'indexer', referenceURLs);
}

test('reports lag only to the height both finalized references corroborate', async () => {
  const sample = await mockedProbe();
  deepEqual(sample, { indexerOK: true, referencesOK: true, lag: 101 });
  match(metrics(sample), /xny_did_indexer_base_lag_blocks 101\n/);
});

test('clamps lag to zero when the indexer is ahead of the slower reference', async () => {
  const sample = await mockedProbe({ indexed: 202 });
  equal(sample.lag, 0);
  match(metrics(sample), /xny_did_indexer_base_lag_blocks 0\n/);
});

test('rejects a reference serving the wrong chain and omits lag', async () => {
  const sample = await mockedProbe({ chains: ['0x2105', '0x1'] });
  deepEqual(sample, { indexerOK: true, referencesOK: false, lag: null });
  match(metrics(sample), /xny_did_indexer_base_probe_success\{source="base_rpc"\} 0\n/);
  doesNotMatch(metrics(sample), /^xny_did_indexer_base_lag_blocks /m);
});

test('does not report zero lag when the indexer checkpoint is unavailable', async () => {
  const sample = await mockedProbe({ indexed: null });
  deepEqual(sample, { indexerOK: false, referencesOK: true, lag: null });
  match(metrics(sample), /xny_did_indexer_base_probe_success\{source="indexer"\} 0\n/);
  doesNotMatch(metrics(sample), /^xny_did_indexer_base_lag_blocks /m);
});
