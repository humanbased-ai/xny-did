'use strict';

const { equal, deepEqual, doesNotMatch, match } = require('node:assert/strict');
const { test } = require('node:test');
const { metrics, probe } = require('./probe');

function mockedProbe({ indexed = 100, references = [210, 201],
  chains = ['0x2105', '0x2105'], upstream } = {}) {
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
      result = url === 'upstream' ? '0x2105' : chains[index];
    } else {
      equal(message.method, 'eth_getBlockByNumber');
      deepEqual(message.params, ['finalized', false]);
      if (url === 'upstream' && upstream === null) throw new Error('configured RPC unreachable');
      const height = url === 'upstream' ? upstream : references[index];
      result = { number: '0x' + height.toString(16) };
    }
    return { ok: true, json: async () => ({ jsonrpc: '2.0', id: 1, result }) };
  }, 'indexer', referenceURLs, { indexerRPCURL: upstream === undefined ? undefined : 'upstream' });
}

test('reports lag only to the height both finalized references corroborate', async () => {
  const sample = await mockedProbe();
  deepEqual(sample.heights, { checkpoint: 100, reference_1: 210, reference_2: 201, indexer_rpc: null });
  equal(sample.lag, 101);
  match(metrics(sample), /xny_did_indexer_base_lag_blocks 101\n/);
});

test('clamps lag to zero when the indexer is ahead of the slower reference', async () => {
  const sample = await mockedProbe({ indexed: 202 });
  equal(sample.lag, 0);
  match(metrics(sample), /xny_did_indexer_base_lag_blocks 0\n/);
});

test('rejects a reference serving the wrong chain and omits lag', async () => {
  const sample = await mockedProbe({ chains: ['0x2105', '0x1'] });
  equal(sample.indexerOK, true);
  equal(sample.referencesOK, false);
  equal(sample.lag, null);
  match(metrics(sample), /height_blocks\{source="reference_1"\} 210\n/);
  doesNotMatch(metrics(sample), /height_blocks\{source="reference_2"\}/);
  match(metrics(sample), /xny_did_indexer_base_probe_success\{source="base_rpc"\} 0\n/);
  doesNotMatch(metrics(sample), /^xny_did_indexer_base_lag_blocks /m);
});

test('does not report zero lag when the indexer checkpoint is unavailable', async () => {
  const sample = await mockedProbe({ indexed: null });
  equal(sample.indexerOK, false);
  equal(sample.referencesOK, true);
  equal(sample.lag, null);
  doesNotMatch(metrics(sample), /height_blocks\{source="checkpoint"\}/);
  match(metrics(sample), /xny_did_indexer_base_probe_success\{source="indexer"\} 0\n/);
  doesNotMatch(metrics(sample), /^xny_did_indexer_base_lag_blocks /m);
});

test('exposes a stale upstream separately from the checkpoint and the two references', async () => {
  const sample = await mockedProbe({ indexed: 66728687, references: [66730595, 66730602], upstream: 66728687 });
  equal(sample.lag, 1908);
  const text = metrics(sample);
  match(text, /height_blocks\{source="checkpoint"\} 66728687\n/);
  match(text, /height_blocks\{source="reference_1"\} 66730595\n/);
  match(text, /height_blocks\{source="reference_2"\} 66730602\n/);
  match(text, /height_blocks\{source="indexer_rpc"\} 66728687\n/);
});

test('keeps the lag signal when the optional upstream check fails', async () => {
  const sample = await mockedProbe({ upstream: null });
  equal(sample.lag, 101);
  equal(sample.referencesOK, true);
  doesNotMatch(metrics(sample), /height_blocks\{source="indexer_rpc"\}/);
});
