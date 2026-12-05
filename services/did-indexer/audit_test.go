package main

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/lib/pq"
)

func TestRegistryAuditEventABI(t *testing.T) {
	file, err := os.Open("../indexer/abis/DIDRegistry.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	registry, err := abi.JSON(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		name    string
		topic   common.Hash
		typ     string
		indexed bool
	}{
		{"Initialized", initializedTopic, "uint64", false},
		{"Upgraded", upgradedTopic, "address", true},
	} {
		event := registry.Events[fixture.name]
		if event.ID != fixture.topic || len(event.Inputs) != 1 ||
			event.Inputs[0].Type.String() != fixture.typ || event.Inputs[0].Indexed != fixture.indexed {
			t.Errorf("%s does not match the Registry ABI", fixture.name)
		}
	}

	version := make([]byte, 32)
	binary.BigEndian.PutUint64(version[24:], math.MaxUint64)
	var event registryAuditEvent
	if err := event.decode(pq.ByteaArray{initializedTopic.Bytes()}, version); err != nil || event.Version != "18446744073709551615" {
		t.Fatalf("max uint64 version: %+v, %v", event, err)
	}
	version[23] = 1
	if err := event.decode(pq.ByteaArray{initializedTopic.Bytes()}, version); err == nil {
		t.Fatal("version exceeding uint64 should fail")
	}
	if err := event.decode(pq.ByteaArray{upgradedTopic.Bytes(), version[1:]}, nil); err == nil {
		t.Fatal("short implementation topic should fail")
	}
	version[0] = 1
	if err := event.decode(pq.ByteaArray{upgradedTopic.Bytes(), version}, nil); err == nil {
		t.Fatal("nonzero implementation padding should fail")
	}
}

func TestPostgresRegistryAudit(t *testing.T) {
	store := postgresStore{db: setupTestDatabase(t)}
	ctx := t.Context()
	if err := store.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	d := deployment{chainID: 84532, registry: common.Address{1}, startBlock: 10}
	freshness := &indexFreshness{}
	h := newReadAPI(store, d, freshness)
	read := func(query string, want int) registryAudit {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/registry/audit"+query, nil))
		if rec.Code != want {
			t.Fatalf("query %s returned %d: %s", query, rec.Code, rec.Body)
		}
		var audit registryAudit
		if want == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &audit); err != nil {
				t.Fatal(err)
			}
		}
		return audit
	}
	read("", http.StatusServiceUnavailable)
	for _, query := range []string{"?event=unknown", "?event=", "?event=Upgraded&event=Initialized", "?limit=0", "?after=10:-1"} {
		read(query, http.StatusBadRequest)
	}

	// Exercise existing rows across the schema update.
	if _, err := store.db.ExecContext(ctx, "DROP INDEX did_indexer_registry_log_event"); err != nil {
		t.Fatal(err)
	}
	implementation := common.Address{19: 0x42}
	upgrade := testLog(d, 10, 1)
	upgrade.Topics = []common.Hash{upgradedTopic, common.BytesToHash(implementation.Bytes())}
	init := projectionTestLog(t, d, 10, 3, registryEvent("Initialized", "uint64"), uint64(1))
	appendLogs := func(d deployment, logs ...types.Log) {
		t.Helper()
		chain := &testChain{head: 10, events: logs}
		s := scanner{chain: chain, store: store, deployment: d, batchSize: 1}
		if ok, err := s.step(ctx); err != nil || !ok {
			t.Fatalf("could not commit events: %v, %v", ok, err)
		}
	}
	appendLogs(d, init, testLog(d, 10, 2), upgrade)
	for _, other := range []deployment{
		{chainID: 8453, registry: d.registry, startBlock: 10},
		{chainID: d.chainID, registry: common.Address{2}, startBlock: 10},
	} {
		appendLogs(other, projectionTestLog(t, other, 10, 0, registryEvent("Initialized", "uint64"), uint64(2)))
	}
	if err := store.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	freshness.update(10, true)

	first := read("?limit=1", http.StatusOK)
	if first.BlockNumber != 10 || first.BlockHash != testHash(10).Hex() || !first.Synced ||
		first.ChainID != d.chainID || first.NextAfter != "10:1" || len(first.Events) != 1 ||
		first.Events[0] != (registryAuditEvent{
			Event: "Upgraded", Implementation: implementation.Hex(), BlockNumber: 10, LogIndex: 1,
			BlockHash: upgrade.BlockHash.Hex(), TransactionHash: upgrade.TxHash.Hex(),
		}) {
		t.Fatalf("unexpected first audit page: %+v", first)
	}
	last := read("?limit=1&after="+first.NextAfter, http.StatusOK)
	if last.NextAfter != "" || len(last.Events) != 1 || last.Events[0] != (registryAuditEvent{
		Event: "Initialized", Version: "1", BlockNumber: 10, LogIndex: 3,
		BlockHash: init.BlockHash.Hex(), TransactionHash: init.TxHash.Hex(),
	}) {
		t.Fatalf("unexpected last audit page: %+v", last)
	}
	for _, event := range []registryAuditEvent{first.Events[0], last.Events[0]} {
		if filtered := read("?event="+event.Event, http.StatusOK); len(filtered.Events) != 1 ||
			filtered.Events[0] != event || filtered.NextAfter != "" {
			t.Fatalf("filter for %s returned %+v", event.Event, filtered)
		}
	}
	empty := read("?after=10:3", http.StatusOK)
	if empty.Events == nil || len(empty.Events) != 0 {
		t.Fatalf("unexpected exhausted page: %+v", empty)
	}
}
