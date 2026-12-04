package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
)

func TestRegistryConfigurationMatchesSubgraph(t *testing.T) {
	data, err := os.ReadFile("../indexer/networks.json")
	if err != nil {
		t.Fatal(err)
	}
	var networks map[string]map[string]struct {
		Address    common.Address
		StartBlock uint64
	}
	if err := json.Unmarshal(data, &networks); err != nil {
		t.Fatal(err)
	}
	for _, network := range []string{"base", "base-sepolia"} {
		d, err := networkDeployment(network)
		want := networks[network]["DIDRegistry"]
		if err != nil || d.registry != want.Address || d.startBlock != want.StartBlock {
			t.Errorf("%s registry configuration %+v differs from subgraph %+v, err=%v", network, d, want, err)
		}
	}
}

func TestOwnerEventSignaturesMatchRegistryABI(t *testing.T) {
	data, err := os.ReadFile("../indexer/abis/DIDRegistry.json")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := abi.JSON(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	for name, topic := range map[string]common.Hash{
		"DIDRegistered":   registeredTopic,
		"DIDOwnerChanged": ownerChangedTopic,
	} {
		event, ok := registry.Events[name]
		if !ok || event.ID != topic || len(event.Inputs.NonIndexed()) != len(event.Inputs) {
			t.Errorf("%s does not match the unindexed registry event ABI", name)
		}
	}
}
