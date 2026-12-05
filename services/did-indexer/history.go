package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/lib/pq"
)

var historyEventNames = map[common.Hash]string{
	registeredTopic:      "DIDRegistered",
	ownerChangedTopic:    "DIDOwnerChanged",
	controllerAdded.ID:   controllerAdded.Name,
	controllerRevoked.ID: controllerRevoked.Name,
	attributeSet.ID:      attributeSet.Name,
	attributeRevoked.ID:  attributeRevoked.Name,
	itemAdded.ID:         itemAdded.Name,
	itemRevoked.ID:       itemRevoked.Name,
}

var historyTopics = func() pq.ByteaArray {
	topics := make(pq.ByteaArray, 0, len(historyEventNames))
	for topic := range historyEventNames {
		topics = append(topics, topic.Bytes())
	}
	return topics
}()

type historyPage struct {
	limit      int
	afterBlock int64
	afterIndex int64
}

type operationHistory struct {
	indexSnapshot
	ID         string         `json:"id"`
	Operations []didOperation `json:"operations"`
	NextAfter  string         `json:"nextAfter,omitempty"`
}

type didOperation struct {
	Event           string `json:"event"`
	BlockNumber     int64  `json:"blockNumber"`
	LogIndex        int64  `json:"logIndex"`
	BlockHash       string `json:"blockHash"`
	TransactionHash string `json:"transactionHash"`
	Data            string `json:"data"`
}

func historyCursor(blockNumber, logIndex int64) string {
	return strconv.FormatInt(blockNumber, 10) + ":" + strconv.FormatInt(logIndex, 10)
}

func readHistoryQuery(r *http.Request) (url.Values, historyPage, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, historyPage{}, err
	}
	page, err := parseHistoryPage(query)
	return query, page, err
}

func parseHistoryPage(query url.Values) (historyPage, error) {
	page := historyPage{limit: 50, afterIndex: -1}
	if values, present := query["limit"]; present {
		limit, err := strconv.Atoi(query.Get("limit"))
		if err != nil || len(values) != 1 || limit < 1 || limit > 100 {
			return historyPage{}, errors.New("invalid history limit")
		}
		page.limit = limit
	}
	if values, present := query["after"]; present {
		block, index, ok := strings.Cut(query.Get("after"), ":")
		blockNumber, blockErr := strconv.ParseInt(block, 10, 64)
		logIndex, indexErr := strconv.ParseInt(index, 10, 64)
		if !ok || len(values) != 1 || blockErr != nil || indexErr != nil || blockNumber < 0 || logIndex < 0 {
			return historyPage{}, errors.New("invalid history cursor")
		}
		page.afterBlock, page.afterIndex = blockNumber, logIndex
	}
	return page, nil
}

func (s postgresStore) readHistory(ctx context.Context, d deployment, did string, page historyPage) (operationHistory, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return operationHistory{}, err
	}
	defer tx.Rollback()
	snapshot, err := readSnapshot(ctx, tx, d)
	if err != nil {
		return operationHistory{}, err
	}

	// Each DID event starts with its unindexed uint128 identifier in a 32-byte ABI word.
	idHex := strings.ReplaceAll(strings.TrimPrefix(did, "did:xny:"), "-", "")
	identifierWord := common.HexToHash(idHex)
	rows, err := tx.QueryContext(ctx, `
		SELECT block_num, log_index, block_hash, tx_hash, topics[1], event_data
		FROM did_indexer_registry_log
		WHERE chain_id = $1 AND registry = $2
		  AND substring(event_data FROM 1 FOR 32) = $3
		  AND (block_num, log_index) > ($4, $5) AND block_num <= $6
		  AND topics[1] = ANY($7::bytea[])
		ORDER BY block_num, log_index
		LIMIT $8
	`, d.chainID, d.registry.Bytes(), identifierWord.Bytes(), page.afterBlock, page.afterIndex,
		snapshot.BlockNumber, historyTopics, page.limit+1)
	if err != nil {
		return operationHistory{}, err
	}
	defer rows.Close()

	history := operationHistory{indexSnapshot: snapshot, ID: did, Operations: []didOperation{}}
	for rows.Next() {
		var op didOperation
		var blockHash, txHash, topic, data []byte
		if err := rows.Scan(&op.BlockNumber, &op.LogIndex, &blockHash, &txHash, &topic, &data); err != nil {
			return operationHistory{}, err
		}
		if len(history.Operations) == page.limit {
			last := history.Operations[page.limit-1]
			history.NextAfter = historyCursor(last.BlockNumber, last.LogIndex)
			break
		}
		op.Event = historyEventNames[common.BytesToHash(topic)]
		op.BlockHash = hexutil.Encode(blockHash)
		op.TransactionHash = hexutil.Encode(txHash)
		op.Data = hexutil.Encode(data)
		history.Operations = append(history.Operations, op)
	}
	if err := rows.Close(); err != nil {
		return operationHistory{}, err
	}
	if err := rows.Err(); err != nil {
		return operationHistory{}, err
	}
	return history, tx.Commit()
}

func (s postgresStore) historyHandler(d deployment, freshness *indexFreshness) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		did := r.PathValue("did")
		if !didPattern.MatchString(did) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalidDid"})
			return
		}
		_, page, err := readHistoryQuery(r)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalidPage"})
			return
		}
		history, err := s.readHistory(r.Context(), d, strings.ToLower(did), page)
		if err != nil {
			writeReadError(w, err)
			return
		}
		history.Synced = freshness.synced(history.BlockNumber)
		writeJSON(w, http.StatusOK, history)
	}
}
