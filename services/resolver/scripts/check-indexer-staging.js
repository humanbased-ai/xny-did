'use strict';

const assert = require('node:assert/strict');
const { id } = require('ethers');

const registry = '0x49bc9d93b52367b9fc173c5ba206d0202a89643a';
const startBlock = 34957425;
const did = 'did:xny:95228308-9d75-4dd8-8958-2713b92d3d71';
const didWord = '0x' + did.slice('did:xny:'.length).replaceAll('-', '').padStart(64, '0');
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
  assert(!error && result != null, `Base Sepolia RPC ${method} failed`);
  return result;
}

async function check() {
  const base = process.env.RESOLVER_INDEXER_URL;
  const [, , snapshotBlock, snapshotHash] = process.argv;
  const blockNumber = Number(snapshotBlock);
  assert(Number.isSafeInteger(blockNumber) && blockNumber >= startBlock, 'invalid snapshot block');
  const blockTag = (height) => '0x' + height.toString(16);
  assert.equal(Number(await readRPC('eth_chainId', [])), 84532);
  const header = await readRPC('eth_getBlockByNumber', [blockTag(blockNumber), false]);
  assert.equal(header.hash, snapshotHash);

  const logs = [];
  for (let first = startBlock; first <= blockNumber; first += 5_000_000) {
    const last = Math.min(first + 4_999_999, blockNumber);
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
  const history = [];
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
    } else if (log.data.startsWith(didWord)) {
      history.push({ ...reference, data: log.data });
    }
  }

  async function collect(path, field, expected, event) {
    const records = [];
    const query = new URLSearchParams({ limit: '1' });
    if (event) query.set('event', event);
    for (;;) {
      const page = await json(new URL(`${path}?${query}`, base));
      assert.equal(page.chainId, 84532);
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

  assert(history.some(({ event }) => event === 'DIDRegistered'));
  assert(history.some(({ event }) => event === 'DIDAttributeItemAdded'));
  await collect(`/v1/dids/${did}/history`, 'operations', history);
  console.log(JSON.stringify({ check: 'DID operation history', did, blockNumber, count: history.length }));

  await collect('/v1/registry/audit', 'events', audit);
  for (const event of ['Initialized', 'Upgraded']) {
    const expected = audit.filter((record) => record.event === event);
    assert(expected.length > 0, `missing Base Sepolia ${event} reference`);
    await collect('/v1/registry/audit', 'events', expected, event);
  }
  console.log(JSON.stringify({ check: 'Registry audit', blockNumber, count: audit.length }));
}

check().catch((error) => {
  console.error(error.message);
  process.exitCode = 1;
});
