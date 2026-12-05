CREATE TABLE IF NOT EXISTS did_indexer_checkpoint (
    chain_id   bigint NOT NULL,
    registry   bytea NOT NULL CHECK (octet_length(registry) = 20),
    next_block bigint NOT NULL CHECK (next_block > 0),
    block_hash bytea CHECK (octet_length(block_hash) = 32),
    PRIMARY KEY (chain_id, registry)
);

CREATE TABLE IF NOT EXISTS did_indexer_registry_log (
    chain_id    bigint NOT NULL,
    registry    bytea NOT NULL,
    block_num   bigint NOT NULL,
    log_index   bigint NOT NULL,
    block_hash  bytea NOT NULL CHECK (octet_length(block_hash) = 32),
    tx_hash     bytea NOT NULL CHECK (octet_length(tx_hash) = 32),
    topics      bytea[] NOT NULL,
    event_data  bytea NOT NULL,
    PRIMARY KEY (chain_id, registry, block_num, log_index),
    FOREIGN KEY (chain_id, registry) REFERENCES did_indexer_checkpoint
);

CREATE INDEX IF NOT EXISTS did_indexer_registry_log_did_history
    ON did_indexer_registry_log (chain_id, registry, substring(event_data FROM 1 FOR 32), block_num, log_index);

CREATE INDEX IF NOT EXISTS did_indexer_registry_log_event
    ON did_indexer_registry_log (chain_id, registry, (topics[1]), block_num, log_index);

CREATE TABLE IF NOT EXISTS did_indexer_identity (
    chain_id   bigint NOT NULL,
    registry   bytea NOT NULL,
    identifier uuid NOT NULL,
    owner      bytea NOT NULL CHECK (octet_length(owner) = 20),
    PRIMARY KEY (chain_id, registry, identifier),
    FOREIGN KEY (chain_id, registry) REFERENCES did_indexer_checkpoint
);

CREATE TABLE IF NOT EXISTS did_indexer_controller (
    chain_id   bigint NOT NULL,
    registry   bytea NOT NULL,
    identifier uuid NOT NULL,
    controller uuid NOT NULL CHECK (controller <> identifier),
    position   bigint NOT NULL CHECK (position >= 0),
    PRIMARY KEY (chain_id, registry, identifier, controller),
    UNIQUE (chain_id, registry, identifier, position),
    FOREIGN KEY (chain_id, registry, identifier) REFERENCES did_indexer_identity
);

CREATE TABLE IF NOT EXISTS did_indexer_attribute (
    chain_id   bigint NOT NULL,
    registry   bytea NOT NULL,
    identifier uuid NOT NULL,
    name       bytea NOT NULL,
    name_hash  bytea GENERATED ALWAYS AS (sha256(name)) STORED,
    item_index numeric(78,0) NOT NULL CHECK (item_index >= -1),
    value      bytea NOT NULL,
    revoked    boolean NOT NULL DEFAULT false CHECK (item_index >= 0 OR NOT revoked),
    PRIMARY KEY (chain_id, registry, identifier, name_hash, item_index),
    FOREIGN KEY (chain_id, registry, identifier) REFERENCES did_indexer_identity
);

CREATE TABLE IF NOT EXISTS did_indexer_migration (
    version integer PRIMARY KEY
);
