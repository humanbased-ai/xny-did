package main

import (
	"bytes"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/lib/pq"
)

func TestProjectionEventSignaturesMatchRegistryABI(t *testing.T) {
	data, err := os.ReadFile("../indexer/abis/DIDRegistry.json")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := abi.JSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	for topic, event := range projectionEvents {
		source, ok := registry.Events[event.Name]
		if !ok || source.ID != topic || len(source.Inputs.NonIndexed()) != len(source.Inputs) {
			t.Errorf("%s does not match the unindexed registry event ABI", event.Name)
		}
	}
}

func TestPostgresDocumentProjection(t *testing.T) {
	db := setupTestDatabase(t)
	ctx := t.Context()
	phaseOne, _, _ := strings.Cut(schema, "\nCREATE TABLE IF NOT EXISTS did_indexer_controller")
	if _, err := db.ExecContext(ctx, phaseOne); err != nil {
		t.Fatal(err)
	}

	d := deployment{chainID: 84532, registry: common.Address{1}, startBlock: 10}
	registry := d.registry.Bytes()
	id := big.NewInt(42)
	idString := identifierUUID(id)
	if _, err := db.ExecContext(ctx, `
		INSERT INTO did_indexer_checkpoint (chain_id, registry, next_block, block_hash)
		VALUES ($1, $2, 11, $3)
	`, d.chainID, registry, testHash(10).Bytes()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO did_indexer_identity (chain_id, registry, identifier, owner)
		VALUES ($1, $2, $3, $4)
	`, d.chainID, registry, idString, (common.Address{1}).Bytes()); err != nil {
		t.Fatal(err)
	}

	historyIndex := uint(0)
	save := func(event abi.Event, payload ...any) {
		log := projectionTestLog(t, d, 10, historyIndex, event, append([]any{id, id}, payload...)...)
		_, err := db.ExecContext(ctx, `
			INSERT INTO did_indexer_registry_log
			    (chain_id, registry, block_num, log_index, block_hash, tx_hash, topics, event_data)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		`, d.chainID, registry, log.BlockNumber, log.Index, log.BlockHash.Bytes(),
			log.TxHash.Bytes(), pq.ByteaArray{log.Topics[0].Bytes()}, log.Data)
		if err != nil {
			t.Fatal(err)
		}
		historyIndex++
	}

	firstController, secondController, thirdController, lastController := big.NewInt(1), big.NewInt(2), big.NewInt(3), big.NewInt(4)
	for _, controller := range []*big.Int{firstController, secondController, thirdController, lastController} {
		save(controllerAdded, controller)
	}
	save(controllerRevoked, secondController)

	longName := strings.Repeat("x", 3000) + "\x00\xff"
	save(attributeSet, longName, []byte("before"))
	save(attributeSet, longName, []byte{0, 0xff})
	save(attributeRevoked, "unknown", []byte{})
	save(attributeSet, "removed", []byte("old"))
	save(attributeRevoked, "removed", []byte("old"))
	save(itemAdded, "authentication", big.NewInt(0), []byte("0"))
	save(itemRevoked, "authentication", big.NewInt(0), []byte("0"))
	save(itemRevoked, "authentication", big.NewInt(0), []byte("0"))
	save(itemAdded, "authentication", big.NewInt(1), []byte("0"))

	store := postgresStore{db: db}
	for i := 0; i < 2; i++ {
		if err := store.migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}

	assertControllers := func(want []string) {
		t.Helper()
		rows, err := db.QueryContext(ctx, "SELECT controller FROM did_indexer_controller ORDER BY position")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var value string
			if err := rows.Scan(&value); err != nil {
				t.Fatal(err)
			}
			got = append(got, value)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("controller order = %v, want %v", got, want)
		}
	}
	assertControllers([]string{identifierUUID(firstController), identifierUUID(lastController), identifierUUID(thirdController)})

	did := "did:xny:" + idString
	request := httptest.NewRequest(http.MethodGet, "/v1/dids/"+did, nil)
	response := httptest.NewRecorder()
	newReadAPI(store, d, &indexFreshness{}).ServeHTTP(response, request)
	var doc indexedDocument
	if err := json.Unmarshal(response.Body.Bytes(), &doc); err != nil || response.Code != http.StatusOK {
		t.Fatalf("read projected DID returned %d, err=%v", response.Code, err)
	}
	wantControllers := []string{did, "did:xny:" + identifierUUID(firstController),
		"did:xny:" + identifierUUID(lastController), "did:xny:" + identifierUUID(thirdController)}
	if !slices.Equal(doc.Controllers, wantControllers) {
		t.Fatalf("API controller order = %v, want %v", doc.Controllers, wantControllers)
	}
	if len(doc.KVAttributes) != 1 || doc.KVAttributes[0].Value != "0x00ff" {
		t.Fatalf("unexpected API key-value attributes: %+v", doc.KVAttributes)
	}
	if len(doc.ArrayAttributes) != 1 || doc.ArrayAttributes[0].Name != "authentication" ||
		!slices.Equal(doc.ArrayAttributes[0].Values, []attributeItem{{"0x30", true}, {"0x30", false}}) {
		t.Fatalf("unexpected API array attributes: %+v", doc.ArrayAttributes)
	}

	var storedName, value []byte
	if err := db.QueryRowContext(ctx, "SELECT name, value FROM did_indexer_attribute WHERE item_index = -1").Scan(&storedName, &value); err != nil {
		t.Fatal(err)
	}
	if string(storedName) != longName || !bytes.Equal(value, []byte{0, 0xff}) {
		t.Fatal("raw custom attribute name or value changed")
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM did_indexer_attribute WHERE item_index >= 0 AND value = $1 AND revoked = (item_index = 0)", []byte("0")).Scan(&count); err != nil || count != 2 {
		t.Fatalf("indexed / revoked array slots = %d, err=%v", count, err)
	}

	cp, err := store.checkpoint(ctx, d)
	if err != nil || cp.nextBlock != 11 {
		t.Fatalf("checkpoint after replay = %+v, err=%v", cp, err)
	}
	next := block{number: 11, hash: testHash(11)}
	freshController := projectionTestLog(t, d, 11, 0, controllerRevoked, id, id, firstController)
	missingItem := projectionTestLog(t, d, 11, 1, itemAdded, id, id, "authentication", big.NewInt(3), []byte("missing slot 2"))
	if committed, err := store.commit(ctx, d, cp, next, []types.Log{freshController, missingItem}); err == nil || committed {
		t.Fatalf("batch with missing slot returned (%t, %v)", committed, err)
	}
	assertControllers([]string{identifierUUID(firstController), identifierUUID(lastController), identifierUUID(thirdController)})
	if committed, err := store.commit(ctx, d, cp, next, []types.Log{freshController}); err != nil || !committed {
		t.Fatalf("valid post-migration batch returned (%t, %v)", committed, err)
	}
	assertControllers([]string{identifierUUID(thirdController), identifierUUID(lastController)})
}

func projectionTestLog(t *testing.T, d deployment, block uint64, index uint, event abi.Event, args ...any) types.Log {
	t.Helper()
	log := testLog(d, block, index)
	log.Topics = []common.Hash{event.ID}
	var err error
	log.Data, err = event.Inputs.Pack(args...)
	if err != nil {
		t.Fatal(err)
	}
	return log
}
