package main

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

type deployment struct {
	chainID    int64
	registry   common.Address
	startBlock uint64
}

type checkpoint struct {
	nextBlock uint64
	lastHash  common.Hash
}

type block struct {
	number uint64
	hash   common.Hash
}

type chainSource interface {
	finalized(ctx context.Context) (block, error)
	block(ctx context.Context, number uint64) (block, error)
	logs(ctx context.Context, registry common.Address, first, last uint64) ([]types.Log, error)
}

type scanStore interface {
	checkpoint(context.Context, deployment) (checkpoint, error)
	commit(context.Context, deployment, checkpoint, block, []types.Log) (bool, error)
}

var errCheckpointFork = errors.New("stored checkpoint no longer matches the chain")

type scanner struct {
	chain      chainSource
	store      scanStore
	deployment deployment
	batchSize  uint64
	stopBlock  uint64
	freshness  *indexFreshness
}

// step commits one inclusive range. A false result lets the caller wait before polling again.
func (s scanner) step(ctx context.Context) (bool, error) {
	var tip uint64
	var caughtUp bool
	if s.freshness != nil {
		defer func() { s.freshness.update(tip, caughtUp) }()
	}
	checkpoint, err := s.store.checkpoint(ctx, s.deployment)
	if err != nil {
		return false, err
	}
	head, err := s.chain.finalized(ctx)
	if err != nil {
		return false, err
	}

	tip = head.number
	if s.stopBlock != 0 && head.number > s.stopBlock {
		head, err = s.chain.block(ctx, s.stopBlock)
		if err != nil {
			return false, err
		}
	}

	first := checkpoint.nextBlock
	if checkpoint.lastHash != (common.Hash{}) && first-1 <= head.number {
		previous, err := s.chain.block(ctx, first-1)
		if err != nil {
			return false, err
		}
		if previous.hash != checkpoint.lastHash {
			return false, fmt.Errorf("%w at block %d", errCheckpointFork, first-1)
		}
	}
	if first > head.number {
		caughtUp = checkpoint.lastHash != (common.Hash{}) && first-1 == tip
		return false, nil
	}

	last := first + min(s.batchSize-1, head.number-first)
	end := head
	if last != head.number {
		end, err = s.chain.block(ctx, last)
		if err != nil {
			return false, err
		}
	}
	logs, err := s.chain.logs(ctx, s.deployment.registry, first, last)
	if err != nil {
		return false, err
	}
	slices.SortFunc(logs, func(a, b types.Log) int {
		if a.BlockNumber < b.BlockNumber || (a.BlockNumber == b.BlockNumber && a.Index < b.Index) {
			return -1
		}
		if a.BlockNumber == b.BlockNumber && a.Index == b.Index {
			return 0
		}
		return 1
	})
	logBlocks := make(map[uint64]common.Hash)
	for i, log := range logs {
		if log.Removed || log.Address != s.deployment.registry || log.BlockNumber < first ||
			log.BlockNumber > last || log.BlockHash == (common.Hash{}) || log.TxHash == (common.Hash{}) {
			return false, fmt.Errorf("invalid registry log at block %d index %d", log.BlockNumber, log.Index)
		}
		if i > 0 && logs[i-1].BlockNumber == log.BlockNumber && logs[i-1].Index == log.Index {
			return false, fmt.Errorf("duplicate registry log at block %d index %d", log.BlockNumber, log.Index)
		}
		if hash, ok := logBlocks[log.BlockNumber]; ok && hash != log.BlockHash {
			return false, fmt.Errorf("conflicting registry logs at block %d", log.BlockNumber)
		}
		logBlocks[log.BlockNumber] = log.BlockHash
	}
	for number, hash := range logBlocks {
		canonical := end
		if number != end.number {
			canonical, err = s.chain.block(ctx, number)
			if err != nil {
				return false, err
			}
		}
		if canonical.hash != hash {
			return false, fmt.Errorf("registry log block %d does not match the chain", number)
		}
	}
	// Recheck the range endpoint after reading logs, including an empty response.
	confirmed, err := s.chain.block(ctx, last)
	if err != nil {
		return false, err
	}
	if confirmed.hash != end.hash {
		return false, fmt.Errorf("registry log range changed at block %d", last)
	}
	committed, err := s.store.commit(ctx, s.deployment, checkpoint, end, logs)
	caughtUp = err == nil && committed && last == tip
	return committed, err
}
