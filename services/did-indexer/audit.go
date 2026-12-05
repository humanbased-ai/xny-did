package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"net/http"
	"strconv"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/lib/pq"
)

var (
	initializedTopic = registryEvent("Initialized", "uint64").ID
	upgradedTopic    = registryEvent("Upgraded", "address").ID
	auditTopics      = map[string]pq.ByteaArray{
		"":            {initializedTopic.Bytes(), upgradedTopic.Bytes()},
		"Initialized": {initializedTopic.Bytes()},
		"Upgraded":    {upgradedTopic.Bytes()},
	}
)

type registryAudit struct {
	indexSnapshot
	Events    []registryAuditEvent `json:"events"`
	NextAfter string               `json:"nextAfter,omitempty"`
}

type registryAuditEvent struct {
	Event           string `json:"event"`
	BlockNumber     int64  `json:"blockNumber"`
	LogIndex        int64  `json:"logIndex"`
	BlockHash       string `json:"blockHash"`
	TransactionHash string `json:"transactionHash"`
	Version         string `json:"version,omitempty"`
	Implementation  string `json:"implementation,omitempty"`
}

func (event *registryAuditEvent) decode(topics pq.ByteaArray, data []byte) error {
	if len(topics) == 0 || len(topics[0]) != common.HashLength {
		return errors.New("invalid Registry audit signature")
	}
	var padding [24]byte
	switch common.Hash(topics[0]) {
	case initializedTopic:
		if len(topics) != 1 || len(data) != 32 || !bytes.Equal(data[:24], padding[:]) {
			return errors.New("invalid Initialized event layout")
		}
		event.Event = "Initialized"
		event.Version = strconv.FormatUint(binary.BigEndian.Uint64(data[24:]), 10)
	case upgradedTopic:
		if len(topics) != 2 || len(topics[1]) != 32 || len(data) != 0 ||
			!bytes.Equal(topics[1][:12], padding[:12]) {
			return errors.New("invalid Upgraded event layout")
		}
		event.Event = "Upgraded"
		event.Implementation = hexutil.Encode(topics[1][12:])
	default:
		return errors.New("unknown Registry audit event")
	}
	return nil
}

func (s postgresStore) readRegistryAudit(ctx context.Context, d deployment, page historyPage, topics pq.ByteaArray) (registryAudit, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return registryAudit{}, err
	}
	defer tx.Rollback()
	snapshot, err := readSnapshot(ctx, tx, d)
	if err != nil {
		return registryAudit{}, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT block_num, log_index, block_hash, tx_hash, topics, event_data
		FROM did_indexer_registry_log
		WHERE chain_id = $1 AND registry = $2
		  AND topics[1] = ANY($3::bytea[])
		  AND (block_num, log_index) > ($4, $5) AND block_num <= $6
		ORDER BY block_num, log_index
		LIMIT $7
	`, d.chainID, d.registry.Bytes(), topics, page.afterBlock, page.afterIndex,
		snapshot.BlockNumber, page.limit+1)
	if err != nil {
		return registryAudit{}, err
	}
	defer rows.Close()

	audit := registryAudit{indexSnapshot: snapshot, Events: []registryAuditEvent{}}
	for rows.Next() {
		if len(audit.Events) == page.limit {
			last := audit.Events[page.limit-1]
			audit.NextAfter = historyCursor(last.BlockNumber, last.LogIndex)
			break
		}
		var event registryAuditEvent
		var blockHash, txHash, data []byte
		var topics pq.ByteaArray
		if err := rows.Scan(&event.BlockNumber, &event.LogIndex, &blockHash, &txHash, &topics, &data); err != nil {
			return registryAudit{}, err
		}
		if err := event.decode(topics, data); err != nil {
			return registryAudit{}, err
		}
		event.BlockHash = hexutil.Encode(blockHash)
		event.TransactionHash = hexutil.Encode(txHash)
		audit.Events = append(audit.Events, event)
	}
	if err := rows.Close(); err != nil {
		return registryAudit{}, err
	}
	if err := rows.Err(); err != nil {
		return registryAudit{}, err
	}
	return audit, tx.Commit()
}

func (s postgresStore) registryAuditHandler(d deployment, freshness *indexFreshness) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query, page, err := readHistoryQuery(r)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalidPage"})
			return
		}
		topics := auditTopics[""]
		if values, present := query["event"]; present {
			filter, valid := auditTopics[query.Get("event")]
			if len(values) != 1 || query.Get("event") == "" || !valid {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalidEvent"})
				return
			}
			topics = filter
		}
		audit, err := s.readRegistryAudit(r.Context(), d, page, topics)
		if err != nil {
			writeReadError(w, err)
			return
		}
		audit.Synced = freshness.synced(audit.BlockNumber)
		writeJSON(w, http.StatusOK, audit)
	}
}
