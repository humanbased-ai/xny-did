package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
)

type testEthRPC struct{}

func (testEthRPC) GetBlockByNumber(_ context.Context, tag string, full bool) (map[string]any, error) {
	if tag != "finalized" && tag != "0xa" || full {
		return nil, fmt.Errorf("unexpected block request")
	}
	return map[string]any{"number": "0xa", "hash": testHash(10)}, nil
}

func (testEthRPC) GetLogs(_ context.Context, filter struct {
	FromBlock string
	ToBlock   string
	Address   []common.Address
}) ([]types.Log, error) {
	if filter.FromBlock != "0x9" || filter.ToBlock != "0xa" ||
		len(filter.Address) != 1 || filter.Address[0] != (common.Address{19: 1}) {
		return nil, fmt.Errorf("unexpected log filter")
	}
	return []types.Log{}, nil
}

func TestRPCChain(t *testing.T) {
	ctx := t.Context()
	server := rpc.NewServer()
	defer server.Stop()
	if err := server.RegisterName("eth", testEthRPC{}); err != nil {
		t.Fatal(err)
	}
	client := ethclient.NewClient(rpc.DialInProc(server))
	defer client.Close()
	chain := rpcChain{client}
	want := block{number: 10, hash: testHash(10)}
	if got, err := chain.finalized(ctx); err != nil || got != want {
		t.Fatalf("finalized block=(%+v, %v), want %+v", got, err, want)
	}
	if got, err := chain.block(ctx, 10); err != nil || got != want {
		t.Fatalf("block 10=(%+v, %v), want %+v", got, err, want)
	}
	if logs, err := chain.logs(ctx, common.Address{19: 1}, 9, 10); err != nil || len(logs) != 0 {
		t.Fatalf("empty log query=(%v, %v)", logs, err)
	}
}
