package main

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/lib/pq"
)

//go:embed schema.sql
var schema string

type postgresStore struct {
	db *sql.DB
}

func (s postgresStore) migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Serialize schema creation when multiple workers start together.
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(73241016)"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO did_indexer_migration (version) VALUES (2) ON CONFLICT DO NOTHING")
	if err != nil {
		return err
	}
	pending, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if pending != 0 {
		// Wait for any in-flight worker commit before reading its saved logs.
		if _, err := tx.ExecContext(ctx, "LOCK TABLE did_indexer_checkpoint IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
		if err := replayDocumentProjection(ctx, tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type projectionLog struct {
	deployment deployment
	log        types.Log
}

func replayDocumentProjection(ctx context.Context, tx *sql.Tx) error {
	topics := make(pq.ByteaArray, 0, len(projectionEvents))
	for topic := range projectionEvents {
		topics = append(topics, topic.Bytes())
	}
	const pageSize = 500
	var after projectionLog
	for {
		rows, err := tx.QueryContext(ctx, `
			SELECT chain_id, registry, block_num, log_index, topics, event_data
			FROM did_indexer_registry_log
			WHERE (chain_id, registry, block_num, log_index) > ($1, $2, $3, $4)
			  AND topics[1] = ANY($5::bytea[])
			ORDER BY chain_id, registry, block_num, log_index LIMIT $6
		`, after.deployment.chainID, after.deployment.registry.Bytes(), after.log.BlockNumber,
			after.log.Index, topics, pageSize)
		if err != nil {
			return err
		}
		page := make([]projectionLog, 0, pageSize)
		for rows.Next() {
			var entry projectionLog
			var registry []byte
			var savedTopics pq.ByteaArray
			err := rows.Scan(&entry.deployment.chainID, &registry, &entry.log.BlockNumber,
				&entry.log.Index, &savedTopics, &entry.log.Data)
			if err != nil {
				rows.Close()
				return err
			}
			entry.deployment.registry = common.BytesToAddress(registry)
			for _, topic := range savedTopics {
				entry.log.Topics = append(entry.log.Topics, common.BytesToHash(topic))
			}
			page = append(page, entry)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, entry := range page {
			if err := projectDocument(ctx, tx, entry.deployment, entry.log); err != nil {
				return fmt.Errorf("replay document projection at block %d index %d: %w", entry.log.BlockNumber, entry.log.Index, err)
			}
		}
		if len(page) < pageSize {
			return nil
		}
		after = page[len(page)-1]
	}
}

func (s postgresStore) checkpoint(ctx context.Context, d deployment) (checkpoint, error) {
	var cp checkpoint
	var hash []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT next_block, block_hash FROM did_indexer_checkpoint
		WHERE chain_id = $1 AND registry = $2
	`, d.chainID, d.registry.Bytes()).Scan(&cp.nextBlock, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return checkpoint{nextBlock: d.startBlock}, nil
	}
	cp.lastHash = common.BytesToHash(hash)
	return cp, err
}

func (s postgresStore) commit(ctx context.Context, d deployment, cp checkpoint, end block, logs []types.Log) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	registry := d.registry.Bytes()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO did_indexer_checkpoint (chain_id, registry, next_block)
		VALUES ($1, $2, $3) ON CONFLICT DO NOTHING
	`, d.chainID, registry, d.startBlock); err != nil {
		return false, err
	}

	// Advance only from the checkpoint read by the scanner. The UPDATE locks
	// the row until COMMIT, so a stale worker cannot apply the same range.
	var previousHash []byte
	if cp.lastHash != (common.Hash{}) {
		previousHash = cp.lastHash.Bytes()
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE did_indexer_checkpoint SET next_block = $4, block_hash = $5
		WHERE chain_id = $1 AND registry = $2 AND next_block = $3
		  AND block_hash IS NOT DISTINCT FROM $6
	`, d.chainID, registry, cp.nextBlock, end.number+1, end.hash.Bytes(), previousHash)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}

	for _, log := range logs {
		data := log.Data
		if data == nil {
			data = []byte{}
		}
		topics := make(pq.ByteaArray, len(log.Topics))
		for i := range log.Topics {
			topics[i] = log.Topics[i].Bytes()
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO did_indexer_registry_log
			    (chain_id, registry, block_num, log_index, block_hash, tx_hash, topics, event_data)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		`, d.chainID, registry, log.BlockNumber, log.Index, log.BlockHash.Bytes(),
			log.TxHash.Bytes(), topics, data); err != nil {
			return false, err
		}
		if err := projectOwner(ctx, tx, d, log); err != nil {
			return false, fmt.Errorf("project registry log at block %d index %d: %w", log.BlockNumber, log.Index, err)
		}
		if err := projectDocument(ctx, tx, d, log); err != nil {
			return false, fmt.Errorf("project document log at block %d index %d: %w", log.BlockNumber, log.Index, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
