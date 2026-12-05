package main

import (
	"bytes"
	"encoding/json"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

type parityTestOutput struct {
	bytes.Buffer
	afterHeader func()
}

func (o *parityTestOutput) Write(data []byte) (int, error) {
	n, err := o.Buffer.Write(data)
	if o.afterHeader != nil {
		fn := o.afterHeader
		o.afterHeader = nil
		fn()
	}
	return n, err
}

func TestPostgresParitySnapshot(t *testing.T) {
	store := postgresStore{db: setupTestDatabase(t)}
	ctx := t.Context()
	if err := store.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	d := deployment{chainID: 84532, registry: common.Address{1}, startBlock: 10}
	registered := registryEvent("DIDRegistered", "uint128", "address")
	ownerChanged := registryEvent("DIDOwnerChanged", "uint128", "address", "address")
	active, revoked, missing := big.NewInt(1), big.NewInt(2), big.NewInt(3)
	owner := common.Address{2}
	chain := &testChain{head: 10, events: []types.Log{
		projectionTestLog(t, d, 10, 0, registered, active, owner),
		projectionTestLog(t, d, 10, 1, registered, revoked, owner),
		projectionTestLog(t, d, 10, 2, ownerChanged, revoked, owner, common.Address{}),
		projectionTestLog(t, d, 10, 3, registered, missing, owner),
	}}
	scan := scanner{chain: chain, store: store, deployment: d, batchSize: 1}
	if ok, err := scan.step(ctx); err != nil || !ok {
		t.Fatalf("save block 10: %v, %v", ok, err)
	}
	if _, err := store.db.ExecContext(ctx, "DELETE FROM did_indexer_identity WHERE identifier = $1", identifierUUID(missing)); err != nil {
		t.Fatal(err)
	}
	output := &parityTestOutput{afterHeader: func() {
		chain.head = 11
		chain.events = []types.Log{projectionTestLog(t, d, 11, 0, ownerChanged, active, owner, common.Address{3})}
		if ok, err := scan.step(ctx); err != nil || !ok {
			t.Fatalf("advance checkpoint during export: %v, %v", ok, err)
		}
	}}
	if err := writeParitySnapshot(ctx, store.db, d, output); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(output)
	var header struct {
		indexSnapshot
		Count int
	}
	if err := decoder.Decode(&header); err != nil || header.Count != 3 ||
		header.BlockNumber != 10 || header.BlockHash != testHash(10).Hex() {
		t.Fatalf("wrong snapshot header: %+v, %v", header, err)
	}
	for _, id := range []*big.Int{active, revoked, missing} {
		var record parityRecord
		if err := decoder.Decode(&record); err != nil || record.ID != "did:xny:"+identifierUUID(id) {
			t.Fatalf("wrong snapshot record: %+v, %v", record, err)
		}
		if id == active {
			if record.Document == nil || record.Document.Owner != owner.Hex() ||
				record.Document.indexSnapshot != header.indexSnapshot {
				t.Fatalf("active DID was not read from block 10: %+v", record.Document)
			}
		} else if record.Document != nil {
			t.Fatalf("expected null document for %s", record.ID)
		}
	}
	if decoder.More() {
		t.Fatal("unexpected extra snapshot records")
	}
}
