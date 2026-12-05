package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"os"
)

type parityRecord struct {
	ID       string           `json:"id"`
	Document *indexedDocument `json:"document"`
}

func exportParitySnapshot(ctx context.Context, output io.Writer) error {
	d, err := networkDeployment(os.Getenv("DID_INDEXER_NETWORK"))
	if err != nil {
		return err
	}
	dsn := os.Getenv("DID_INDEXER_DATABASE_URL")
	if dsn == "" {
		return errors.New("DID_INDEXER_DATABASE_URL is required")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return errors.New("could not configure PostgreSQL")
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		return errors.New("could not connect to PostgreSQL")
	}
	return writeParitySnapshot(ctx, db, d, output)
}

func writeParitySnapshot(ctx context.Context, db *sql.DB, d deployment, output io.Writer) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	snapshot, err := readSnapshot(ctx, tx, d)
	if err != nil {
		return err
	}
	// Include registrations even if the corresponding projection row is missing.
	// Collect them before querying documents so the same connection can be reused.
	rows, err := tx.QueryContext(ctx, `
		SELECT identifier FROM did_indexer_identity
		WHERE chain_id = $1 AND registry = $2
		UNION
		SELECT encode(substring(event_data FROM 17 FOR 16), 'hex')::uuid
		FROM did_indexer_registry_log
		WHERE chain_id = $1 AND registry = $2 AND topics[1] = $3 AND block_num <= $4
		ORDER BY identifier
	`, d.chainID, d.registry.Bytes(), registeredTopic.Bytes(), snapshot.BlockNumber)
	if err != nil {
		return err
	}
	identifiers := []string{}
	for rows.Next() {
		var identifier string
		if err := rows.Scan(&identifier); err != nil {
			rows.Close()
			return err
		}
		identifiers = append(identifiers, "did:xny:"+identifier)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	encoder := json.NewEncoder(output)
	if err := encoder.Encode(struct {
		indexSnapshot
		Count int `json:"count"`
	}{snapshot, len(identifiers)}); err != nil {
		return err
	}
	for _, did := range identifiers {
		doc, found, err := readDocumentAt(ctx, tx, d, did, snapshot)
		if err != nil {
			return err
		}
		record := parityRecord{ID: did}
		if found {
			record.Document = &doc
		}
		if err := encoder.Encode(record); err != nil {
			return err
		}
	}
	return tx.Commit()
}
