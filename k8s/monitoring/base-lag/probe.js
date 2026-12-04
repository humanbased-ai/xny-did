'use strict';

const http = require('node:http');

const BASE_CHAIN_ID = 8453;
const STATUS_URL = 'http://did-indexer-monitoring:8080/v1/status';
const REFERENCE_URLS = ['https://base.gateway.tenderly.co', 'https://base-rpc.publicnode.com'];

async function readJson(fetcher, url, options = {}) {
  const response = await fetcher(url, {
    ...options,
    redirect: 'error',
    signal: AbortSignal.timeout(8000),
  });
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  return response.json();
}

async function finalized(fetcher, url) {
  const request = async (method, params) => {
    const reply = await readJson(fetcher, url, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({ jsonrpc: '2.0', id: 1, method, params }),
    });
    if (reply.jsonrpc !== '2.0' || reply.id !== 1 || reply.error) {
      throw new Error('invalid Base RPC reply');
    }
    return reply.result;
  };
  const [chain, block] = await Promise.all([
    request('eth_chainId', []),
    request('eth_getBlockByNumber', ['finalized', false]),
  ]);
  if (chain !== '0x2105' || !/^0x[0-9a-f]+$/i.test(block?.number)) {
    throw new Error('invalid Base finalized block');
  }
  const number = Number(block.number);
  if (!Number.isSafeInteger(number) || number <= 0) throw new Error('invalid Base finalized height');
  return number;
}

async function indexHeight(fetcher, url) {
  const status = await readJson(fetcher, url);
  if (status.chainId !== BASE_CHAIN_ID || !Number.isSafeInteger(status.blockNumber) || status.blockNumber <= 0) {
    throw new Error('invalid DID indexer Base height');
  }
  return status.blockNumber;
}

async function probe(fetcher = fetch, statusURL = STATUS_URL, referenceURLs = REFERENCE_URLS) {
  const [indexed, ...references] = await Promise.allSettled([
    indexHeight(fetcher, statusURL),
    ...referenceURLs.map((url) => finalized(fetcher, url)),
  ]);
  const indexerOK = indexed.status === 'fulfilled';
  const referencesOK = references.every((reference) => reference.status === 'fulfilled');
  return {
    indexerOK,
    referencesOK,
    lag: indexerOK && referencesOK
      ? Math.max(0, Math.min(...references.map((reference) => reference.value)) - indexed.value)
      : null,
  };
}

function metrics(sample) {
  const lines = [
    '# TYPE xny_did_indexer_base_probe_success gauge',
    `xny_did_indexer_base_probe_success{source="indexer"} ${Number(sample.indexerOK)}`,
    `xny_did_indexer_base_probe_success{source="base_rpc"} ${Number(sample.referencesOK)}`,
    '# TYPE xny_did_indexer_base_lag_blocks gauge',
  ];
  if (sample.lag !== null) lines.push(`xny_did_indexer_base_lag_blocks ${sample.lag}`);
  return `${lines.join('\n')}\n`;
}

if (require.main === module) {
  http.createServer(async (req, res) => {
    if (req.method !== 'GET' || req.url !== '/metrics') {
      res.writeHead(404).end();
      return;
    }
    res.setHeader('Content-Type', 'text/plain; version=0.0.4; charset=utf-8');
    res.end(metrics(await probe()));
  }).listen(9464, '0.0.0.0');
}

module.exports = { metrics, probe };
