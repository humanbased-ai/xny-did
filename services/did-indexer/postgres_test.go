package main

import (
	"database/sql"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

func TestPostgresAtomicReplay(t *testing.T) {
	db := setupTestDatabase(t)
	ctx := t.Context()
	store := postgresStore{db: db}
	for i := 0; i < 2; i++ {
		if err := store.migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}

	d := deployment{chainID: 84532, registry: common.Address{1}, startBlock: 10}
	first := testLog(d, 10, 0)
	first.Topics = []common.Hash{registeredTopic}
	first.Data = make([]byte, 64)
	for i := 16; i < 32; i++ {
		first.Data[i] = 0xff
	}
	first.Data[63] = 1
	second := testLog(d, 10, 1)
	second.Topics = []common.Hash{ownerChangedTopic}
	second.Data = make([]byte, 96)
	copy(second.Data, first.Data)
	second.Data[95] = 2
	other := testLog(d, 10, 2)

	// Submit reversed logs to exercise ordering within the same block.
	chain := &testChain{head: 10, events: []types.Log{other, second, first}}
	s := scanner{chain: chain, store: store, deployment: d, batchSize: 1}
	second.Data[63] = 9
	if progressed, err := s.step(ctx); err == nil || progressed {
		t.Fatalf("invalid owner transition returned (%t, %v)", progressed, err)
	}
	for _, table := range []string{"did_indexer_checkpoint", "did_indexer_registry_log", "did_indexer_identity"} {
		var count int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s after rollback: count=%d, err=%v", table, count, err)
		}
	}

	second.Data[63] = 1
	if progressed, err := s.step(ctx); err != nil || !progressed {
		t.Fatalf("valid batch returned (%t, %v)", progressed, err)
	}
	var identifier string
	var owner []byte
	if err := db.QueryRowContext(ctx, "SELECT identifier, owner FROM did_indexer_identity").Scan(&identifier, &owner); err != nil {
		t.Fatal(err)
	}
	if identifier != "ffffffff-ffff-ffff-ffff-ffffffffffff" || common.BytesToAddress(owner) != (common.Address{19: 2}) {
		t.Fatalf("wrong identity projection: %s, %x", identifier, owner)
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM did_indexer_registry_log").Scan(&count); err != nil || count != 3 {
		t.Fatalf("registry log count=%d, err=%v", count, err)
	}
	cp, err := store.checkpoint(ctx, d)
	if err != nil || cp != (checkpoint{nextBlock: 11, lastHash: testHash(10)}) {
		t.Fatalf("checkpoint after commit: %+v, %v", cp, err)
	}
	checkReadAPI(t, store, d)
	stale := checkpoint{nextBlock: 10}
	if progressed, err := store.commit(ctx, d, stale, block{number: 10, hash: testHash(10)}, []types.Log{first}); err != nil || progressed {
		t.Fatalf("stale commit returned (%t, %v)", progressed, err)
	}

	end := block{number: 11, hash: testHash(11)}
	type outcome struct {
		committed bool
		err       error
	}
	results := make(chan outcome, 2)
	for i := 0; i < 2; i++ {
		go func() {
			committed, err := store.commit(ctx, d, cp, end, nil)
			results <- outcome{committed, err}
		}()
	}
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.committed == b.committed {
		t.Fatalf("concurrent commit outcomes: %+v, %+v", a, b)
	}
}

func setupTestDatabase(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("DID_INDEXER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("DID_INDEXER_TEST_DATABASE_URL is unset")
	}
	base, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { base.Close() })
	namespace := "did_indexer_projection_test_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err := base.ExecContext(t.Context(), "CREATE SCHEMA "+namespace); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := base.Exec("DROP SCHEMA " + namespace + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", namespace)
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
