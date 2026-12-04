package main

import (
	"context"
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

type testChain struct {
	head   uint64
	to     uint64
	from   uint64
	events []types.Log
	fork   uint64
}

func (c *testChain) finalized(ctx context.Context) (block, error) {
	return c.block(ctx, c.head)
}

func (c *testChain) block(_ context.Context, number uint64) (block, error) {
	hash := testHash(number)
	if number == c.fork {
		hash[0] = 1
	}
	return block{number: number, hash: hash}, nil
}

func (c *testChain) logs(_ context.Context, _ common.Address, first, last uint64) ([]types.Log, error) {
	c.from, c.to = first, last
	return c.events, nil
}

type testStore struct {
	cursor checkpoint
	logs   []types.Log
	err    error
}

func (s *testStore) checkpoint(_ context.Context, d deployment) (checkpoint, error) {
	if s.cursor.nextBlock == 0 {
		return checkpoint{nextBlock: d.startBlock}, nil
	}
	return s.cursor, nil
}

func (s *testStore) commit(_ context.Context, _ deployment, _ checkpoint, end block, logs []types.Log) (bool, error) {
	if s.err != nil {
		return false, s.err
	}
	s.cursor = checkpoint{nextBlock: end.number + 1, lastHash: end.hash}
	s.logs = logs
	return true, nil
}

func testHash(number uint64) common.Hash {
	return common.Hash{31: byte(number)}
}

func testLog(d deployment, number uint64, index uint) types.Log {
	return types.Log{
		Address: d.registry, BlockNumber: number, Index: index,
		BlockHash: testHash(number), TxHash: testHash(1),
	}
}

func TestScanResumesFromInclusiveDeploymentBlock(t *testing.T) {
	ctx := t.Context()
	d := deployment{registry: common.Address{1}, startBlock: 10}
	chain := &testChain{head: 9}
	store := &testStore{}
	s := scanner{chain: chain, store: store, deployment: d, batchSize: 2}
	if progressed, err := s.step(ctx); err != nil || progressed || chain.from != 0 {
		t.Fatalf("scan before deployment returned (%t, %v), queried from %d", progressed, err, chain.from)
	}
	chain.head = 12
	if progressed, err := s.step(ctx); err != nil || !progressed || chain.from != 10 || chain.to != 11 {
		t.Fatalf("empty scan returned (%t, %v), range [%d,%d]", progressed, err, chain.from, chain.to)
	}
	if progressed, err := s.step(ctx); err != nil || !progressed || chain.from != 12 || chain.to != 12 {
		t.Fatalf("resumed scan returned (%t, %v), range [%d,%d]", progressed, err, chain.from, chain.to)
	}
	if progressed, err := s.step(ctx); err != nil || progressed || store.cursor.nextBlock != 13 {
		t.Fatalf("caught-up scan returned (%t, %v), next block %d", progressed, err, store.cursor.nextBlock)
	}
	chain.fork = 12
	if progressed, err := s.step(ctx); !errors.Is(err, errCheckpointFork) || progressed {
		t.Fatalf("scan of changed checkpoint returned (%t, %v)", progressed, err)
	}
}

func TestScanRejectsInvalidLogBeforeAdvancing(t *testing.T) {
	d := deployment{registry: common.Address{1}, startBlock: 10}
	good := testLog(d, 10, 0)
	for _, tc := range []struct {
		name string
		logs []types.Log
	}{
		{"removed log", []types.Log{{Address: d.registry, Removed: true}}},
		{"outside range", []types.Log{testLog(d, 9, 0)}},
		{"wrong registry", []types.Log{testLog(deployment{}, 10, 0)}},
		{"duplicate log", []types.Log{good, good}},
		{"wrong block hash", []types.Log{{Address: d.registry, BlockNumber: 10, BlockHash: testHash(9), TxHash: testHash(1)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chain := &testChain{head: 11, events: tc.logs}
			store := &testStore{}
			s := scanner{chain: chain, store: store, deployment: d, batchSize: 2}
			if progressed, err := s.step(t.Context()); err == nil || progressed || store.cursor.nextBlock != 0 {
				t.Fatalf("invalid log returned (%t, %v), cursor %+v", progressed, err, store.cursor)
			}
		})
	}
}

func TestScanStopsAtPinnedFinalizedBlock(t *testing.T) {
	d := deployment{registry: common.Address{1}, startBlock: 10}
	chain := &testChain{head: 12}
	store := &testStore{}
	s := scanner{chain: chain, store: store, deployment: d, batchSize: 10, stopBlock: 11}
	if ran, err := s.step(t.Context()); !ran || err != nil || store.cursor.nextBlock != 12 {
		t.Fatalf("pinned scan=(%t, %v), checkpoint=%+v", ran, err, store.cursor)
	}
	if ran, err := s.step(t.Context()); ran || err != nil || chain.to != 11 {
		t.Fatalf("pinned rescan=(%t, %v), scanned through %d", ran, err, chain.to)
	}
}

func TestScanOnlyMarksTheVerifiedTipSynced(t *testing.T) {
	d := deployment{registry: common.Address{1}, startBlock: 10}
	chain := &testChain{head: 12}
	store := &testStore{}
	freshness := &indexFreshness{}
	s := scanner{chain: chain, store: store, deployment: d, batchSize: 2, freshness: freshness}

	if progressed, err := s.step(t.Context()); err != nil || !progressed || freshness.synced(11) {
		t.Fatalf("partial sync marked ready: progressed=%t, err=%v", progressed, err)
	}
	if progressed, err := s.step(t.Context()); err != nil || !progressed || !freshness.synced(12) {
		t.Fatalf("caught up without readiness: progressed=%t, err=%v", progressed, err)
	}
	chain.fork = 12
	if progressed, err := s.step(t.Context()); !errors.Is(err, errCheckpointFork) ||
		progressed || freshness.synced(12) {
		t.Fatalf("stale checkpoint remained ready: progressed=%t, err=%v", progressed, err)
	}
}
