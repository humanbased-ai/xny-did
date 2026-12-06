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

async function finalized(fetcher, url, chainID) {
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
  if (chain !== '0x' + chainID.toString(16) || !/^0x[0-9a-f]+$/i.test(block?.number)) {
    throw new Error('invalid Base finalized block');
  }
  const number = Number(block.number);
  if (!Number.isSafeInteger(number) || number <= 0) throw new Error('invalid Base finalized height');
  return number;
}

async function indexHeight(fetcher, url, chainID) {
  const status = await readJson(fetcher, url);
  if (status.chainId !== chainID || !Number.isSafeInteger(status.blockNumber) || status.blockNumber <= 0) {
    throw new Error('invalid DID indexer Base height');
  }
  return status.blockNumber;
}

async function probe(fetcher = fetch, statusURL = STATUS_URL, referenceURLs = REFERENCE_URLS,
  { chainID = BASE_CHAIN_ID, indexerRPCURL } = {}) {
  const [firstURL, secondURL] = referenceURLs;
  const [indexed, firstReference, secondReference, indexerRPC] = await Promise.allSettled([
    indexHeight(fetcher, statusURL, chainID),
    finalized(fetcher, firstURL, chainID),
    finalized(fetcher, secondURL, chainID),
    indexerRPCURL ? finalized(fetcher, indexerRPCURL, chainID) : null,
  ]);
  const heights = {
    checkpoint: indexed.value,
    reference_1: firstReference.value,
    reference_2: secondReference.value,
    indexer_rpc: indexerRPC.value,
  };
  const indexerOK = indexed.status === 'fulfilled';
  const referencesOK = firstReference.status === 'fulfilled' && secondReference.status === 'fulfilled';
  return {
    indexerOK,
    referencesOK,
    lag: indexerOK && referencesOK
      ? Math.max(0, Math.min(heights.reference_1, heights.reference_2) - heights.checkpoint)
      : null,
    heights,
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
  lines.push('# TYPE xny_did_indexer_base_height_blocks gauge');
  for (const [source, height] of Object.entries(sample.heights)) {
    if (height != null) lines.push(`xny_did_indexer_base_height_blocks{source="${source}"} ${height}`);
  }
  return `${lines.join('\n')}\n`;
}

if (require.main === module) {
  const chainID = Number(process.env.BASE_LAG_CHAIN_ID ?? BASE_CHAIN_ID);
  if (!Number.isSafeInteger(chainID) || chainID <= 0) throw new Error('invalid BASE_LAG_CHAIN_ID');
  const referenceURLs = [
    process.env.BASE_LAG_REFERENCE_1_URL ?? REFERENCE_URLS[0],
    process.env.BASE_LAG_REFERENCE_2_URL ?? REFERENCE_URLS[1],
  ];
  http.createServer(async (req, res) => {
    if (req.method !== 'GET' || req.url !== '/metrics') {
      res.writeHead(404).end();
      return;
    }
    res.setHeader('Content-Type', 'text/plain; version=0.0.4; charset=utf-8');
    res.end(metrics(await probe(fetch, STATUS_URL, referenceURLs, {
      chainID,
      indexerRPCURL: process.env.DID_INDEXER_RPC_URL,
    })));
  }).listen(9464, '0.0.0.0');
}

module.exports = { metrics, probe };
