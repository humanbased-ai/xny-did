package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
)

var (
	didPattern      = regexp.MustCompile(`^did:xny:[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)
	errNoCheckpoint = errors.New("indexer has no committed block")
)

type indexSnapshot struct {
	ChainID     int64  `json:"chainId"`
	Registry    string `json:"registry"`
	BlockNumber uint64 `json:"blockNumber"`
	BlockHash   string `json:"blockHash"`
	Synced      bool   `json:"synced"`
}

type kvAttribute struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type attributeItem struct {
	Value   string `json:"value"`
	Revoked bool   `json:"revoked"`
}

type arrayAttribute struct {
	Name   string          `json:"name"`
	Values []attributeItem `json:"values"`
}

type indexedDocument struct {
	indexSnapshot
	ID              string           `json:"id"`
	Owner           string           `json:"owner"`
	Controllers     []string         `json:"controllers"`
	KVAttributes    []kvAttribute    `json:"kvAttributes"`
	ArrayAttributes []arrayAttribute `json:"arrayAttributes"`
}

func readSnapshot(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, d deployment) (indexSnapshot, error) {
	var next uint64
	var hash []byte
	err := q.QueryRowContext(ctx, `
		SELECT next_block, block_hash FROM did_indexer_checkpoint
		WHERE chain_id = $1 AND registry = $2
	`, d.chainID, d.registry.Bytes()).Scan(&next, &hash)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && len(hash) == 0) {
		return indexSnapshot{}, errNoCheckpoint
	}
	if err != nil {
		return indexSnapshot{}, err
	}
	return indexSnapshot{
		ChainID: d.chainID, Registry: hexutil.Encode(d.registry.Bytes()),
		BlockNumber: next - 1, BlockHash: hexutil.Encode(hash),
	}, nil
}

func (s postgresStore) readDocument(ctx context.Context, d deployment, did string) (indexedDocument, bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return indexedDocument{}, false, err
	}
	defer tx.Rollback()
	snapshot, err := readSnapshot(ctx, tx, d)
	if err != nil {
		return indexedDocument{}, false, err
	}
	doc, found, err := readDocumentAt(ctx, tx, d, did, snapshot)
	if err != nil || !found {
		return doc, found, err
	}
	return doc, true, tx.Commit()
}

func readDocumentAt(ctx context.Context, tx *sql.Tx, d deployment, did string, snapshot indexSnapshot) (indexedDocument, bool, error) {
	doc := indexedDocument{indexSnapshot: snapshot}
	id := strings.TrimPrefix(did, "did:xny:")
	var owner []byte
	err := tx.QueryRowContext(ctx, `
		SELECT owner FROM did_indexer_identity
		WHERE chain_id = $1 AND registry = $2 AND identifier = $3
	`, d.chainID, d.registry.Bytes(), id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && common.BytesToAddress(owner) == (common.Address{})) {
		return doc, false, nil
	}
	if err != nil {
		return doc, false, err
	}
	doc.ID = did
	doc.Owner = hexutil.Encode(owner)
	doc.Controllers = []string{did}
	doc.KVAttributes = []kvAttribute{}
	doc.ArrayAttributes = []arrayAttribute{}

	rows, err := tx.QueryContext(ctx, `
		SELECT controller FROM did_indexer_controller
		WHERE chain_id = $1 AND registry = $2 AND identifier = $3 ORDER BY position
	`, d.chainID, d.registry.Bytes(), id)
	if err != nil {
		return doc, false, err
	}
	for rows.Next() {
		var controller string
		if err := rows.Scan(&controller); err != nil {
			rows.Close()
			return doc, false, err
		}
		doc.Controllers = append(doc.Controllers, "did:xny:"+controller)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return doc, false, err
	}

	attrs, err := tx.QueryContext(ctx, `
		SELECT name, item_index::text, value, revoked FROM did_indexer_attribute
		WHERE chain_id = $1 AND registry = $2 AND identifier = $3 ORDER BY name, item_index
	`, d.chainID, d.registry.Bytes(), id)
	if err != nil {
		return doc, false, err
	}
	defer attrs.Close()
	for attrs.Next() {
		var name, index string
		var value []byte
		var revoked bool
		if err := attrs.Scan(&name, &index, &value, &revoked); err != nil {
			return doc, false, err
		}
		if index == "-1" {
			doc.KVAttributes = append(doc.KVAttributes, kvAttribute{name, hexutil.Encode(value)})
			continue
		}
		if len(doc.ArrayAttributes) == 0 || doc.ArrayAttributes[len(doc.ArrayAttributes)-1].Name != name {
			doc.ArrayAttributes = append(doc.ArrayAttributes, arrayAttribute{Name: name})
		}
		items := &doc.ArrayAttributes[len(doc.ArrayAttributes)-1].Values
		if index != strconv.Itoa(len(*items)) {
			return doc, false, errors.New("indexed DID attribute is missing an earlier array slot")
		}
		*items = append(*items, attributeItem{hexutil.Encode(value), revoked})
	}
	if err := attrs.Err(); err != nil {
		return doc, false, err
	}
	return doc, true, nil
}

func newReadAPI(store postgresStore, d deployment, freshness *indexFreshness) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		snapshot, err := readSnapshot(r.Context(), store.db, d)
		if err != nil || !freshness.synced(snapshot.BlockNumber) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		snapshot, err := readSnapshot(r.Context(), store.db, d)
		if err != nil {
			writeReadError(w, err)
			return
		}
		snapshot.Synced = freshness.synced(snapshot.BlockNumber)
		writeJSON(w, http.StatusOK, snapshot)
	})
	mux.HandleFunc("GET /v1/dids/{did}", func(w http.ResponseWriter, r *http.Request) {
		did := r.PathValue("did")
		if !didPattern.MatchString(did) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalidDid"})
			return
		}
		doc, found, err := store.readDocument(r.Context(), d, strings.ToLower(did))
		if err != nil {
			writeReadError(w, err)
			return
		}
		doc.Synced = freshness.synced(doc.BlockNumber)
		if !found {
			writeJSON(w, http.StatusNotFound, struct {
				indexSnapshot
				Error string `json:"error"`
			}{doc.indexSnapshot, "notFound"})
			return
		}
		writeJSON(w, http.StatusOK, doc)
	})
	mux.HandleFunc("GET /v1/dids/{did}/history", store.historyHandler(d, freshness))
	mux.HandleFunc("GET /v1/registry/audit", store.registryAuditHandler(d, freshness))
	return mux
}

func writeReadError(w http.ResponseWriter, err error) {
	if errors.Is(err, errNoCheckpoint) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "indexNotReady"})
		return
	}
	slog.Error("read DID index", "error", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internalError"})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
