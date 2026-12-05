'use strict';

const assert = require('node:assert/strict');
const { id } = require('ethers');

const deployments = {
  'base-sepolia': {
    chainId: 84532,
    registry: '0x49bc9d93b52367b9fc173c5ba206d0202a89643a',
    startBlock: 34957425,
    range: 5_000_000,
    did: 'did:xny:95228308-9d75-4dd8-8958-2713b92d3d71',
  },
  base: {
    chainId: 8453,
    registry: '0xf73ed23b998b3987503f4f4ba4eab85386ebfcc4',
    startBlock: 49520325,
    range: 2_000_000,
  },
};
const eventNames = new Map([
  'DIDRegistered(uint128,address)',
  'DIDOwnerChanged(uint128,address,address)',
  'DIDControllerAdded(uint128,uint128,uint128)',
  'DIDControllerRevoked(uint128,uint128,uint128)',
  'DIDAttributeSet(uint128,uint128,string,bytes)',
  'DIDAttributeRevoked(uint128,uint128,string,bytes)',
  'DIDAttributeItemAdded(uint128,uint128,string,uint256,bytes)',
  'DIDAttributeItemRevoked(uint128,uint128,string,uint256,bytes)',
  'Initialized(uint64)',
  'Upgraded(address)',
].map((signature) => [id(signature), signature.split('(')[0]]));

async function json(url, options) {
  const response = await fetch(url, { ...options, signal: AbortSignal.timeout(30000) });
  assert(response.ok, `HTTP ${response.status}`);
  return response.json();
}

async function readRPC(method, params) {
  const { result, error } = await json(process.env.DID_INDEXER_RPC_URL, {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ jsonrpc: '2.0', id: 1, method, params }),
  });
  assert(!error && result != null, `RPC ${method} failed`);
  return result;
}

async function check() {
  const base = process.env.RESOLVER_INDEXER_URL;
  const [, , network, snapshotBlock, snapshotHash] = process.argv;
  assert(Object.hasOwn(deployments, network), 'unknown Registry network');
  const { chainId, registry, startBlock, range, did } = deployments[network];
  const blockNumber = Number(snapshotBlock);
  assert(Number.isSafeInteger(blockNumber) && blockNumber >= startBlock, 'invalid snapshot block');
  const blockTag = (height) => '0x' + height.toString(16);
  assert.equal(Number(await readRPC('eth_chainId', [])), chainId);
  const header = await readRPC('eth_getBlockByNumber', [blockTag(blockNumber), false]);
  assert.equal(header.hash, snapshotHash);

  const logs = [];
  for (let first = startBlock; first <= blockNumber; first += range) {
    const last = Math.min(first + range - 1, blockNumber);
    const page = await readRPC('eth_getLogs', [{
      address: registry,
      fromBlock: blockTag(first),
      toBlock: blockTag(last),
      topics: [[...eventNames.keys()]],
    }]);
    logs.push(...page);
  }
  logs.sort((left, right) => Number(left.blockNumber) - Number(right.blockNumber) ||
    Number(left.logIndex) - Number(right.logIndex));
  const histories = new Map();
  const audit = [];
  for (const log of logs) {
    assert.equal(log.address.toLowerCase(), registry);
    assert.equal(log.removed, false);
    const event = eventNames.get(log.topics[0]);
    assert(event, 'unexpected Registry event signature');
    const reference = {
      event,
      blockNumber: Number(log.blockNumber),
      logIndex: Number(log.logIndex),
      blockHash: log.blockHash,
      transactionHash: log.transactionHash,
    };
    if (event === 'Initialized') {
      audit.push({ ...reference, version: BigInt(log.data).toString() });
    } else if (event === 'Upgraded') {
      audit.push({ ...reference, implementation: '0x' + log.topics[1].slice(-40) });
    } else {
      assert.match(log.data, /^0x0{32}[0-9a-f]{32}/, 'invalid DID identifier word');
      const word = log.data.slice(34, 66);
      const identifier = 'did:xny:' + word.replace(/^(.{8})(.{4})(.{4})(.{4})(.{12})$/, '$1-$2-$3-$4-$5');
      if (!did || did === identifier) {
        if (!histories.has(identifier)) histories.set(identifier, []);
        histories.get(identifier).push({ ...reference, data: log.data });
      }
    }
  }

  async function collect(path, field, expected, event) {
    const records = [];
    const query = new URLSearchParams({ limit: '1' });
    if (event) query.set('event', event);
    for (;;) {
      const page = await json(new URL(`${path}?${query}`, base));
      assert.equal(page.chainId, chainId);
      assert.equal(page.registry, registry);
      assert(page.blockNumber >= blockNumber, 'indexer is behind the parity snapshot');
      const record = page[field][0];
      if (record?.blockNumber > blockNumber) break;
      if (record) records.push(record);
      if (!page.nextAfter) break;
      assert(record && page.nextAfter !== query.get('after') && records.length <= expected.length,
        'pagination exceeded the reference or stalled');
      query.set('after', page.nextAfter);
    }
    assert.deepEqual(records, expected);
  }

  const operations = [...histories.values()].flat();
  assert(operations.some(({ event }) => event === 'DIDRegistered'));
  assert(operations.some(({ event }) => event === 'DIDAttributeItemAdded'));
  for (const [identifier, history] of histories) {
    await collect(`/v1/dids/${identifier}/history`, 'operations', history);
  }
  console.log(JSON.stringify({ check: 'DID operation history', blockNumber, didCount: histories.size, count: operations.length }));

  await collect('/v1/registry/audit', 'events', audit);
  for (const event of ['Initialized', 'Upgraded']) {
    const expected = audit.filter((record) => record.event === event);
    assert(expected.length > 0, `missing ${event} reference`);
    await collect('/v1/registry/audit', 'events', expected, event);
  }
  console.log(JSON.stringify({ check: 'Registry audit', blockNumber, count: audit.length }));
}

check().catch((error) => {
  console.error(error.message);
  process.exitCode = 1;
});
