'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const { setTimeout: delay } = require('node:timers/promises');
const { IndexerBackend } = require('../service/backends/indexer');
const { RpcBackend } = require('../service/backends/rpc');
const { Resolver } = require('../service/resolver');

const DID = /^did:xny:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

function positiveInteger(name, fallback) {
  const value = Number(process.env[name] ?? fallback);
  if (!Number.isSafeInteger(value) || value <= 0) {
    throw new Error(`${name} must be a positive integer`);
  }
  return value;
}

function sameSnapshot(left, right) {
  return left.blockNumber === right.blockNumber && left.blockHash === right.blockHash;
}

async function render(identifier, document) {
  // Both Resolver backends use null for notFound. Only render present documents.
  if (document === null) {
    return null;
  }
  return new Resolver({ fetch: () => document }).resolve(identifier);
}

async function compareDocuments(identifier, indexed, rpc) {
  const fields = [];
  if (JSON.stringify(indexed) !== JSON.stringify(rpc)) {
    fields.push('backend');
  }
  const [indexerDocument, rpcDocument] = await Promise.all([
    render(identifier, indexed),
    render(identifier, rpc),
  ]);
  if (JSON.stringify(indexerDocument) !== JSON.stringify(rpcDocument)) {
    fields.push('resolver');
  }
  return fields;
}

async function verifyRPCSnapshot(provider, status) {
  let chainId;
  let block;
  try {
    // The resolver uses a static ethers network. Verify the real chain ID here.
    chainId = await provider.send('eth_chainId', []);
    const blockTag = '0x' + status.blockNumber.toString(16);
    block = await provider.send('eth_getBlockByNumber', [blockTag, false]);
  } catch {
    throw new Error('Unable to verify the RPC snapshot');
  }
  if (Number(chainId) !== status.chainId || block?.hash !== status.blockHash) {
    throw new Error('RPC chain ID or block hash does not match the indexer snapshot');
  }
}

async function main() {
  const file = process.argv[2];
  const indexerURL = process.env.DID_INDEXER_URL;
  const rpcURL = process.env.DID_INDEXER_RPC_URL;
  if (!file || process.argv.length !== 3 || !indexerURL || !rpcURL) {
    throw new Error('Set DID_INDEXER_URL and DID_INDEXER_RPC_URL, then pass a DID list filename or - for stdin');
  }
  const identifiers = [...new Set(fs.readFileSync(file === '-' ? 0 : file, 'utf8')
    .split(/\r?\n/)
    .map((line) => line.trim().toLowerCase())
    .filter(Boolean))];
  if (identifiers.length === 0 || identifiers.some((did) => !DID.test(did))) {
    throw new Error('DID list must contain one or more did:xny identifiers, one per line');
  }

  const concurrency = positiveInteger('DID_INDEXER_PARITY_CONCURRENCY', 4);
  const requestsPerSecond = positiveInteger('DID_INDEXER_PARITY_REQUESTS_PER_SECOND', 8);
  const indexer = new IndexerBackend(indexerURL);
  const status = await indexer.status();
  const rpc = new RpcBackend(rpcURL, status.registry, undefined, status.chainId);

  try {
    await verifyRPCSnapshot(rpc.provider, status);
    const result = { ...status, requested: identifiers.length, checked: 0, notFound: 0, mismatches: 0, errors: 0 };
    let next = 0;
    let nextRequestAt = 0;
    async function worker() {
      while (next < identifiers.length) {
        const identifier = identifiers[next++];
        try {
          const { document, snapshot } = await indexer.fetchWithSnapshot(identifier);
          assert(sameSnapshot(snapshot, status), 'Indexer snapshot changed');
          const now = performance.now();
          const start = Math.max(nextRequestAt, now);
          nextRequestAt = start + 1000 / requestsPerSecond;
          if (start > now) {
            await delay(start - now);
          }
          let viaRPC;
          try {
            viaRPC = await rpc.fetch(identifier, status.blockNumber);
          } catch (err) {
            const code = typeof err?.code === 'string' && /^[A-Z_]+$/.test(err.code)
              ? ` (${err.code})` : '';
            throw new Error(`RPC getDidDocument failed${code}`);
          }
          const differences = await compareDocuments(identifier, document, viaRPC);
          result.checked++;
          if (differences.length) {
            result.mismatches++;
            console.error(`${identifier} differs in ${differences.join(' and ')} output`);
          } else if (document === null) {
            result.notFound++;
          }
        } catch (err) {
          result.errors++;
          console.error(`${identifier}: ${err.message}`);
        }
      }
    }

    await Promise.all(Array.from({ length: Math.min(concurrency, identifiers.length) }, worker));
    const endStatus = await indexer.status();
    if (!sameSnapshot(endStatus, status)) {
      result.errors++;
      console.error('Indexer snapshot changed during comparison');
    }
    await verifyRPCSnapshot(rpc.provider, status);
    console.log(JSON.stringify(result, null, 2));
    return result.mismatches === 0 && result.errors === 0;
  } finally {
    rpc.provider.destroy();
  }
}

if (require.main === module) {
  main().then((matched) => {
    if (!matched) {
      process.exitCode = 1;
    }
  }).catch((err) => {
    console.error(err.message);
    process.exitCode = 1;
  });
}

module.exports = { compareDocuments };
