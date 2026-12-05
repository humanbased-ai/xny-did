'use strict';

const { debuglog } = require('node:util');
const { toDidDocumentShape } = require('./rpc');
const { DEFAULT_TIMEOUT_MS } = require('./subgraph');
const { ResolveError } = require('../resolveError');

const BLOCK_HASH = /^0x[0-9a-f]{64}$/;
const ADDRESS = /^0x[0-9a-f]{40}$/;
const HEX_BYTES = /^0x(?:[0-9a-f]{2})*$/;
const DID = /^did:xny:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const debug = debuglog('did-indexer');

function invalidResponse() {
  return new ResolveError('Invalid indexer response', 500, 'internalError');
}

function readSnapshot(body) {
  if (
    !Number.isSafeInteger(body?.blockNumber) ||
    body.blockNumber <= 0 ||
    typeof body.blockHash !== 'string' ||
    !BLOCK_HASH.test(body.blockHash)
  ) {
    throw invalidResponse();
  }
  return { blockNumber: body.blockNumber, blockHash: body.blockHash };
}

function validArrayAttribute(attribute) {
  return (
    typeof attribute?.name === 'string' &&
    Array.isArray(attribute.values) &&
    attribute.values.every((item) =>
      typeof item?.value === 'string' && HEX_BYTES.test(item.value) &&
      typeof item.revoked === 'boolean'
    )
  );
}

function readStatus(body) {
  const snapshot = readSnapshot(body);
  if (
    !Number.isSafeInteger(body.chainId) ||
    body.chainId <= 0 ||
    typeof body.registry !== 'string' ||
    !ADDRESS.test(body.registry.toLowerCase())
  ) {
    throw invalidResponse();
  }
  return { chainId: body.chainId, registry: body.registry, ...snapshot };
}

function readIndexedDocument(identifier, body) {
  if (
    body?.id !== identifier ||
    typeof body.owner !== 'string' ||
    !ADDRESS.test(body.owner) ||
    body.owner === '0x0000000000000000000000000000000000000000' ||
    !Array.isArray(body.controllers) ||
    body.controllers[0] !== identifier ||
    !body.controllers.every((controller) => typeof controller === 'string' && DID.test(controller)) ||
    !Array.isArray(body.arrayAttributes) ||
    !body.arrayAttributes.every(validArrayAttribute)
  ) {
    throw invalidResponse();
  }
  return toDidDocumentShape(
    body.id, body.owner, body.controllers, body.arrayAttributes
  );
}

class IndexerBackend {
  constructor(url, timeoutMs = DEFAULT_TIMEOUT_MS, deployment) {
    const baseURL = typeof url === 'string' && URL.canParse(url) ? new URL(url) : null;
    if (
      !baseURL || !['http:', 'https:'].includes(baseURL.protocol) ||
      baseURL.search || baseURL.hash || baseURL.username || baseURL.password
    ) {
      throw new Error('Indexer URL must be an HTTP(S) base URL');
    }
    if (!baseURL.pathname.endsWith('/')) {
      baseURL.pathname += '/';
    }
    this.url = baseURL;
    this.timeoutMs = timeoutMs;
    this.deployment = deployment;
  }

  async request(path, allowNotFound = false) {
    let response;
    try {
      response = await fetch(new URL(path, this.url), {
        signal: AbortSignal.timeout(this.timeoutMs),
        redirect: 'error',
        headers: { Accept: 'application/json' },
      });
    } catch {
      throw new ResolveError('Indexer upstream request failed', 500, 'internalError');
    }
    if (!response.ok && !(allowNotFound && response.status === 404)) {
      throw new ResolveError(
        `Indexer upstream returned HTTP ${response.status}`, 500, 'internalError'
      );
    }
    let body;
    try {
      body = await response.json();
    } catch {
      throw invalidResponse();
    }
    return { body, found: response.ok };
  }

  async status() {
    const { body } = await this.request('v1/status');
    return readStatus(body);
  }

  async fetchWithSnapshot(identifier) {
    const { body, found } = await this.request(
      `v1/dids/${encodeURIComponent(identifier)}`, true
    );
    const snapshot = readSnapshot(body);
    // Historical parity reads can pin a snapshot below the current head.
    // Live resolution only trusts an indexer that is caught up on this deployment.
    if (this.deployment) {
      if (
        body.chainId !== this.deployment.chainId ||
        typeof body.registry !== 'string' ||
        body.registry.toLowerCase() !== this.deployment.registryAddress.toLowerCase()
      ) {
        throw new ResolveError('Indexer deployment does not match RPC', 500, 'internalError');
      }
      if (body.synced !== true) {
        throw new ResolveError('Indexer has not caught up to the finalized head', 500, 'internalError');
      }
    }
    if (!found) {
      return { snapshot, document: null };
    }
    return { snapshot, document: readIndexedDocument(identifier, body) };
  }

  async fetch(identifier) {
    const { document } = await this.fetchWithSnapshot(identifier);
    if (document && this.deployment) {
      debug('DID resolved via indexer');
    }
    return document;
  }
}

module.exports = { IndexerBackend, readIndexedDocument, readStatus };
