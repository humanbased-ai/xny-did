package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

func TestReadAPI(t *testing.T) {
	d := deployment{chainID: 84532, registry: common.Address{19: 1}, startBlock: 10}
	query := func(h http.Handler, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}

	h := newReadAPI(postgresStore{}, d, &indexFreshness{})
	if got := query(h, "/v1/dids/not-a-did"); got.Code != http.StatusBadRequest {
		t.Fatalf("malformed DID response: %d %s", got.Code, got.Body)
	}
}

// checkReadAPI validates the public read path against the fixture loaded by
// TestPostgresAtomicReplay, including normalization and the snapshot on a miss.
func checkReadAPI(t *testing.T, store postgresStore, d deployment) {
	t.Helper()
	freshness := &indexFreshness{}
	h := newReadAPI(store, d, freshness)
	ready := func(status int) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
		if rec.Code != status {
			t.Fatalf("readiness = %d, want %d", rec.Code, status)
		}
	}
	ready(http.StatusServiceUnavailable)
	freshness.update(10, true)
	ready(http.StatusOK)
	request := func(path string, status int, target any) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != status {
			t.Fatalf("%s returned %d: %s", path, rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), target); err != nil {
			t.Fatal(err)
		}
	}

	var snapshot indexSnapshot
	request("/v1/status", http.StatusOK, &snapshot)
	if snapshot.ChainID != d.chainID || snapshot.BlockNumber != 10 || snapshot.BlockHash != testHash(10).Hex() || !snapshot.Synced {
		t.Fatalf("unexpected snapshot: %+v", snapshot)
	}
	var doc indexedDocument
	request("/v1/dids/did:xny:FFFFFFFF-FFFF-FFFF-FFFF-FFFFFFFFFFFF", http.StatusOK, &doc)
	if doc.indexSnapshot != snapshot || doc.ID != "did:xny:ffffffff-ffff-ffff-ffff-ffffffffffff" ||
		doc.Owner != "0x0000000000000000000000000000000000000002" ||
		!reflect.DeepEqual(doc.Controllers, []string{doc.ID}) ||
		doc.KVAttributes == nil || doc.ArrayAttributes == nil {
		t.Fatalf("unexpected document: %+v", doc)
	}
	var missing struct {
		indexSnapshot
		Error string
	}
	request("/v1/dids/did:xny:00000000-0000-0000-0000-000000000000", http.StatusNotFound, &missing)
	if missing.indexSnapshot != snapshot || missing.Error != "notFound" {
		t.Fatalf("unexpected miss: %+v", missing)
	}
}
