package main

import (
	"bytes"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
)

func TestHistoryEventsMatchRegistryABI(t *testing.T) {
	data, err := os.ReadFile("../indexer/abis/DIDRegistry.json")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := abi.JSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for name, event := range registry.Events {
		if !strings.HasPrefix(name, "DID") {
			continue
		}
		count++
		if historyEventNames[event.ID] != name || len(event.Inputs) == 0 ||
			event.Inputs[0].Name != "identifier" || event.Inputs[0].Type.String() != "uint128" ||
			len(event.Inputs.NonIndexed()) != len(event.Inputs) {
			t.Errorf("history does not support registry event %+v", event)
		}
	}
	if count != len(historyEventNames) {
		t.Fatalf("registry has %d DID events, history supports %d", count, len(historyEventNames))
	}
}

func TestHistoryRejectsInvalidRequests(t *testing.T) {
	h := newReadAPI(postgresStore{}, deployment{}, &indexFreshness{})
	for _, path := range []string{
		"/v1/dids/not-a-did/history",
		"/v1/dids/did:xny:00000000-0000-0000-0000-000000000001/history?limit=0",
		"/v1/dids/did:xny:00000000-0000-0000-0000-000000000001/history?limit=101",
		"/v1/dids/did:xny:00000000-0000-0000-0000-000000000001/history?limit=",
		"/v1/dids/did:xny:00000000-0000-0000-0000-000000000001/history?limit=2&limit=3",
		"/v1/dids/did:xny:00000000-0000-0000-0000-000000000001/history?after=1",
		"/v1/dids/did:xny:00000000-0000-0000-0000-000000000001/history?after=1:-1",
		"/v1/dids/did:xny:00000000-0000-0000-0000-000000000001/history?after=%FF:2",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s returned %d: %s", path, rec.Code, rec.Body)
		}
	}
}

func TestPostgresOperationHistory(t *testing.T) {
	db := setupTestDatabase(t)
	ctx := t.Context()
	store := postgresStore{db: db}
	if err := store.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	d := deployment{chainID: 84532, registry: common.Address{1}, startBlock: 10}
	freshness := &indexFreshness{}
	h := newReadAPI(store, d, freshness)
	id := big.NewInt(0xabc)
	did := "did:xny:" + identifierUUID(id)
	path := "/v1/dids/" + did + "/history"
	read := func(path string, status int) operationHistory {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != status {
			t.Fatalf("%s returned %d: %s", path, rec.Code, rec.Body)
		}
		var history operationHistory
		if status == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &history); err != nil {
				t.Fatal(err)
			}
		}
		return history
	}
	read(path, http.StatusServiceUnavailable)

	// Load saved logs before the history index exists, as during an upgrade.
	if _, err := db.ExecContext(ctx, "DROP INDEX did_indexer_registry_log_did_history"); err != nil {
		t.Fatal(err)
	}
	appendLogs := func(d deployment, next uint64, logs ...types.Log) {
		t.Helper()
		chain := &testChain{head: next, events: logs}
		scan := scanner{chain: chain, store: store, deployment: d, batchSize: 1}
		if progressed, err := scan.step(ctx); err != nil || !progressed {
			t.Fatalf("commit block %d: progressed=%t err=%v", next, progressed, err)
		}
	}

	registered := registryEvent("DIDRegistered", "uint128", "address")
	ownerChanged := registryEvent("DIDOwnerChanged", "uint128", "address", "address")
	owner := common.Address{2}
	otherID := big.NewInt(1)
	first := projectionTestLog(t, d, 10, 0, registered, id, owner)
	other := projectionTestLog(t, d, 10, 1, registered, otherID, owner)
	lifecycle := testLog(d, 10, 2)
	lifecycle.Data = first.Data[:32] // No DID signature, even though the first word matches.
	changed := projectionTestLog(t, d, 10, 3, attributeSet, id, id, "custom", []byte{0, 0xff})
	operator := projectionTestLog(t, d, 10, 4, attributeSet, otherID, id, "custom", []byte("other"))
	appendLogs(d, 10, first, other, lifecycle, changed, operator)
	for _, scope := range []deployment{
		{chainID: 8453, registry: d.registry, startBlock: 10},
		{chainID: d.chainID, registry: common.Address{2}, startBlock: 10},
	} {
		appendLogs(scope, 10, projectionTestLog(t, scope, 10, 5, registered, id, owner))
	}
	if err := store.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	freshness.update(10, true)
	page := read("/v1/dids/did:xny:"+strings.ToUpper(identifierUUID(id))+"/history?limit=1", http.StatusOK)
	if page.ID != did || page.ChainID != d.chainID || page.Registry != hexutil.Encode(d.registry.Bytes()) ||
		page.BlockNumber != 10 || page.BlockHash != testHash(10).Hex() || !page.Synced ||
		len(page.Operations) != 1 || page.NextAfter != "10:0" {
		t.Fatalf("unexpected first page: %+v", page)
	}
	if got := page.Operations[0]; got != (didOperation{
		Event: registered.Name, BlockNumber: 10, LogIndex: 0,
		BlockHash: first.BlockHash.Hex(), TransactionHash: first.TxHash.Hex(), Data: hexutil.Encode(first.Data),
	}) {
		t.Fatalf("unexpected first operation: %+v", got)
	}

	deactivation := projectionTestLog(t, d, 11, 0, ownerChanged, id, owner, common.Address{})
	appendLogs(d, 11, deactivation)
	read("/v1/dids/"+did, http.StatusNotFound)
	last := read(path+"?limit=2&after="+page.NextAfter, http.StatusOK)
	if last.BlockNumber != 11 || last.Synced || last.NextAfter != "" || len(last.Operations) != 2 ||
		last.Operations[0].Event != attributeSet.Name || last.Operations[0].LogIndex != 3 ||
		last.Operations[0].Data != hexutil.Encode(changed.Data) ||
		last.Operations[1].Event != ownerChanged.Name || last.Operations[1].BlockNumber != 11 {
		t.Fatalf("unexpected last page: %+v", last)
	}
	for _, emptyPath := range []string{
		path + "?after=11:0",
		"/v1/dids/did:xny:00000000-0000-0000-0000-000000000003/history",
	} {
		empty := read(emptyPath, http.StatusOK)
		if empty.Operations == nil || len(empty.Operations) != 0 || empty.NextAfter != "" {
			t.Fatalf("expected an empty history array: %+v", empty)
		}
	}
}
