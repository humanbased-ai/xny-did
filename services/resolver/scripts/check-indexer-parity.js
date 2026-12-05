'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const readline = require('node:readline');
const { setTimeout: delay } = require('node:timers/promises');
const { IndexerBackend, readIndexedDocument, readStatus } = require('../service/backends/indexer');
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

async function compareSnapshot(status, records, rpcURL, verifyIndexer = async () => true) {
  const concurrency = positiveInteger('DID_INDEXER_PARITY_CONCURRENCY', 4);
  const requestsPerSecond = positiveInteger('DID_INDEXER_PARITY_REQUESTS_PER_SECOND', 8);
  const rpc = new RpcBackend(rpcURL, status.registry, undefined, status.chainId);

  try {
    await verifyRPCSnapshot(rpc.provider, status);
    const result = { ...status, requested: 0, checked: 0, notFound: 0, mismatches: 0, errors: 0 };
    let nextRequestAt = 0;
    async function check({ identifier, fetchIndexed }) {
      result.requested++;
      try {
        const document = await fetchIndexed();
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

    let batch = [];
    for await (const record of records) {
      batch.push(record);
      if (batch.length === concurrency) {
        await Promise.all(batch.map(check));
        batch = [];
      }
    }
    await Promise.all(batch.map(check));
    try {
      assert(await verifyIndexer(), 'Indexer snapshot changed during comparison');
      await verifyRPCSnapshot(rpc.provider, status);
    } catch (err) {
      result.errors++;
      console.error(err.message);
    }
    console.log(JSON.stringify(result, null, 2));
    return result.mismatches === 0 && result.errors === 0;
  } finally {
    rpc.provider.destroy();
  }
}

async function compareExport(file, rpcURL) {
  const input = fs.createReadStream(file);
  const lines = readline.createInterface({ input, crlfDelay: Infinity });
  try {
    const iterator = lines[Symbol.asyncIterator]();
    const header = JSON.parse((await iterator.next()).value);
    const status = readStatus(header);
    assert(Number.isSafeInteger(header.count) && header.count > 0, 'Snapshot must contain at least one DID');
    async function* records() {
      let count = 0;
      let previous = '';
      for (;;) {
        const { value, done } = await iterator.next();
        if (done) {
          break;
        }
        const { id, document } = JSON.parse(value);
        assert(typeof id === 'string' && DID.test(id) && id > previous, 'Invalid or unordered snapshot DID');
        previous = id;
        assert(++count <= header.count, 'Snapshot DID count does not match the header');
        yield {
          identifier: id,
          fetchIndexed() {
            if (document === null) {
              return null;
            }
            const actual = readStatus(document);
            assert(sameSnapshot(actual, status) && actual.chainId === status.chainId &&
              actual.registry === status.registry, 'DID is from a different snapshot');
            return readIndexedDocument(id, document);
          },
        };
      }
      assert.equal(count, header.count, 'Snapshot DID count does not match the header');
    }
    return await compareSnapshot(status, records(), rpcURL);
  } finally {
    lines.close();
    input.destroy();
  }
}

async function main() {
  const [, , file, snapshotFile] = process.argv;
  const indexerURL = process.env.DID_INDEXER_URL;
  const rpcURL = process.env.DID_INDEXER_RPC_URL;
  if (file === '--snapshot' && snapshotFile && process.argv.length === 4 && rpcURL) {
    return compareExport(snapshotFile, rpcURL);
  }
  if (!file || process.argv.length !== 3 || !indexerURL || !rpcURL) {
    throw new Error('Set DID_INDEXER_RPC_URL then pass --snapshot FILE, or set DID_INDEXER_URL and pass a DID list filename or - for stdin');
  }
  const identifiers = [...new Set(fs.readFileSync(file === '-' ? 0 : file, 'utf8')
    .split(/\r?\n/)
    .map((line) => line.trim().toLowerCase())
    .filter(Boolean))];
  if (identifiers.length === 0 || identifiers.some((did) => !DID.test(did))) {
    throw new Error('DID list must contain one or more did:xny identifiers, one per line');
  }

  const indexer = new IndexerBackend(indexerURL);
  const status = await indexer.status();
  const records = identifiers.map((identifier) => ({
    identifier,
    async fetchIndexed() {
      const { document, snapshot } = await indexer.fetchWithSnapshot(identifier);
      assert(sameSnapshot(snapshot, status), 'Indexer snapshot changed');
      return document;
    },
  }));
  return compareSnapshot(status, records, rpcURL, async () => {
    const endStatus = await indexer.status();
    return sameSnapshot(endStatus, status);
  });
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
