package main

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
)

type rpcChain struct {
	client *ethclient.Client
}

func (c rpcChain) finalized(ctx context.Context) (block, error) {
	return c.blockByTag(ctx, "finalized")
}

func (c rpcChain) block(ctx context.Context, number uint64) (block, error) {
	b, err := c.blockByTag(ctx, hexutil.EncodeUint64(number))
	if err == nil && b.number != number {
		return block{}, fmt.Errorf("RPC returned block %d for requested block %d", b.number, number)
	}
	return b, err
}

func (c rpcChain) blockByTag(ctx context.Context, tag string) (block, error) {
	var result *struct {
		Number *hexutil.Uint64
		Hash   common.Hash
	}
	if err := c.client.Client().CallContext(ctx, &result, "eth_getBlockByNumber", tag, false); err != nil {
		// Network errors can contain the provider URL and its API key.
		return block{}, rpcError(ctx, "read block")
	}
	if result == nil || result.Number == nil || result.Hash == (common.Hash{}) {
		return block{}, errors.New("RPC returned a missing or invalid block")
	}
	return block{number: uint64(*result.Number), hash: result.Hash}, nil
}

func (c rpcChain) logs(ctx context.Context, registry common.Address, first, last uint64) ([]types.Log, error) {
	logs, err := c.client.FilterLogs(ctx, ethereum.FilterQuery{
		FromBlock: new(big.Int).SetUint64(first),
		ToBlock:   new(big.Int).SetUint64(last),
		Addresses: []common.Address{registry},
	})
	if err != nil {
		return nil, rpcError(ctx, "read registry logs")
	}
	if logs == nil {
		return nil, errors.New("RPC returned null instead of a registry log array")
	}
	return logs, nil
}

func rpcError(ctx context.Context, operation string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("RPC %s: %w", operation, err)
	}
	return fmt.Errorf("RPC failed to %s", operation)
}
