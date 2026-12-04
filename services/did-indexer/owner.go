package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
)

var (
	registeredTopic   = crypto.Keccak256Hash([]byte("DIDRegistered(uint128,address)"))
	ownerChangedTopic = crypto.Keccak256Hash([]byte("DIDOwnerChanged(uint128,address,address)"))
)

type ownerEvent struct {
	identifier string
	previous   common.Address
	owner      common.Address
}

func decodeOwnerEvent(log types.Log) (ownerEvent, bool, error) {
	if len(log.Topics) == 0 {
		return ownerEvent{}, false, nil
	}
	var size int
	switch log.Topics[0] {
	case registeredTopic:
		size = 64
	case ownerChangedTopic:
		size = 96
	default:
		return ownerEvent{}, false, nil
	}

	// The registry stores all arguments in unsigned, left-padded ABI words.
	var zero [16]byte
	if len(log.Topics) != 1 || len(log.Data) != size || !bytes.Equal(log.Data[:16], zero[:]) {
		return ownerEvent{}, false, errors.New("invalid owner event layout")
	}
	for start := 32; start < size; start += 32 {
		if !bytes.Equal(log.Data[start:start+12], zero[:12]) {
			return ownerEvent{}, false, errors.New("invalid owner address padding")
		}
	}
	id := log.Data[16:32]
	event := ownerEvent{
		identifier: fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:]),
		owner:      common.BytesToAddress(log.Data[size-20:]),
	}
	if size == 96 {
		event.previous = common.BytesToAddress(log.Data[44:64])
	}
	return event, true, nil
}

func projectOwner(ctx context.Context, tx *sql.Tx, d deployment, log types.Log) error {
	event, matched, err := decodeOwnerEvent(log)
	if err != nil || !matched {
		return err
	}
	registry := d.registry.Bytes()
	if log.Topics[0] == registeredTopic {
		// The contract allows registration again after the owner is set to zero.
		result, err := tx.ExecContext(ctx, `
			INSERT INTO did_indexer_identity (chain_id, registry, identifier, owner)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (chain_id, registry, identifier) DO UPDATE SET owner = EXCLUDED.owner
			WHERE did_indexer_identity.owner = $5
		`, d.chainID, registry, event.identifier, event.owner.Bytes(), (common.Address{}).Bytes())
		return checkOwnerWrite(result, err)
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE did_indexer_identity SET owner = $4
		WHERE chain_id = $1 AND registry = $2 AND identifier = $3 AND owner = $5
	`, d.chainID, registry, event.identifier, event.owner.Bytes(), event.previous.Bytes())
	return checkOwnerWrite(result, err)
}

func checkOwnerWrite(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("owner event conflicts with indexed state")
	}
	return nil
}
