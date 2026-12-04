package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

var (
	controllerAdded   = registryEvent("DIDControllerAdded", "uint128", "uint128", "uint128")
	controllerRevoked = registryEvent("DIDControllerRevoked", "uint128", "uint128", "uint128")
	attributeSet      = registryEvent("DIDAttributeSet", "uint128", "uint128", "string", "bytes")
	attributeRevoked  = registryEvent("DIDAttributeRevoked", "uint128", "uint128", "string", "bytes")
	itemAdded         = registryEvent("DIDAttributeItemAdded", "uint128", "uint128", "string", "uint256", "bytes")
	itemRevoked       = registryEvent("DIDAttributeItemRevoked", "uint128", "uint128", "string", "uint256", "bytes")
	projectionEvents  = map[common.Hash]abi.Event{
		controllerAdded.ID:   controllerAdded,
		controllerRevoked.ID: controllerRevoked,
		attributeSet.ID:      attributeSet,
		attributeRevoked.ID:  attributeRevoked,
		itemAdded.ID:         itemAdded,
		itemRevoked.ID:       itemRevoked,
	}
)

func registryEvent(name string, types ...string) abi.Event {
	inputs := make(abi.Arguments, 0, len(types))
	for _, typeName := range types {
		t, err := abi.NewType(typeName, "", nil)
		if err != nil {
			panic(err)
		}
		inputs = append(inputs, abi.Argument{Type: t})
	}
	return abi.NewEvent(name, name, false, inputs)
}

func projectDocument(ctx context.Context, tx *sql.Tx, d deployment, log types.Log) error {
	if len(log.Topics) == 0 {
		return nil
	}
	event, ok := projectionEvents[log.Topics[0]]
	if !ok {
		return nil
	}
	if len(log.Topics) != 1 {
		return fmt.Errorf("%s: expected only the signature topic", event.Name)
	}
	args, err := event.Inputs.Unpack(log.Data)
	if err != nil {
		return fmt.Errorf("%s: %w", event.Name, err)
	}
	identifier := args[0].(*big.Int)
	operator := args[1].(*big.Int)
	if identifier.BitLen() > 128 || operator.BitLen() > 128 {
		return fmt.Errorf("%s: invalid uint128 identifier or operator", event.Name)
	}
	id := identifierUUID(identifier)
	switch event.ID {
	case controllerAdded.ID, controllerRevoked.ID:
		controller := args[2].(*big.Int)
		if controller.BitLen() > 128 || len(log.Data) != 96 {
			return fmt.Errorf("%s: invalid controller event layout", event.Name)
		}
		return projectController(ctx, tx, d, id, identifierUUID(controller), event.ID == controllerAdded.ID)
	case attributeSet.ID, attributeRevoked.ID:
		return projectAttribute(ctx, tx, d, id, []byte(args[2].(string)), args[3].([]byte), "-1", event.ID)
	default:
		return projectAttribute(ctx, tx, d, id, []byte(args[2].(string)), args[4].([]byte), args[3].(*big.Int).String(), event.ID)
	}
}

func identifierUUID(value *big.Int) string {
	var id [16]byte
	value.FillBytes(id[:])
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

func projectController(ctx context.Context, tx *sql.Tx, d deployment, id, controller string, added bool) error {
	registry := d.registry.Bytes()
	if added {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO did_indexer_controller (chain_id, registry, identifier, controller, position)
			SELECT $1, $2, $3, $4, COALESCE(MAX(position) + 1, 0)
			FROM did_indexer_controller WHERE chain_id = $1 AND registry = $2 AND identifier = $3
		`, d.chainID, registry, id, controller)
		return err
	}

	var removed int64
	err := tx.QueryRowContext(ctx, `
		DELETE FROM did_indexer_controller
		WHERE chain_id = $1 AND registry = $2 AND identifier = $3 AND controller = $4
		RETURNING position
	`, d.chainID, registry, id, controller).Scan(&removed)
	if err != nil {
		return fmt.Errorf("remove controller: %w", err)
	}
	// EnumerableSet puts the last controller in the freed slot when removing.
	_, err = tx.ExecContext(ctx, `
		UPDATE did_indexer_controller SET position = $4
		WHERE chain_id = $1 AND registry = $2 AND identifier = $3
		  AND position = (
		    SELECT MAX(position) FROM did_indexer_controller
		    WHERE chain_id = $1 AND registry = $2 AND identifier = $3 AND position > $4
		  )
	`, d.chainID, registry, id, removed)
	return err
}

func projectAttribute(ctx context.Context, tx *sql.Tx, d deployment, id string, name, value []byte, index string, topic common.Hash) error {
	registry := d.registry.Bytes()
	switch topic {
	case attributeSet.ID:
		result, err := tx.ExecContext(ctx, `
			INSERT INTO did_indexer_attribute (chain_id, registry, identifier, name, item_index, value)
			VALUES ($1, $2, $3, $4, -1, $5)
			ON CONFLICT (chain_id, registry, identifier, name_hash, item_index)
			DO UPDATE SET value = EXCLUDED.value WHERE did_indexer_attribute.name = EXCLUDED.name
		`, d.chainID, registry, id, name, value)
		return checkAttributeWrite(result, err)
	case attributeRevoked.ID:
		// Revoking a nonexistent custom attribute is legal on-chain.
		_, err := tx.ExecContext(ctx, `
			DELETE FROM did_indexer_attribute WHERE chain_id = $1 AND registry = $2 AND identifier = $3
			  AND name_hash = sha256($4) AND name = $4 AND item_index = -1
		`, d.chainID, registry, id, name)
		return err
	case itemAdded.ID:
		result, err := tx.ExecContext(ctx, `
			INSERT INTO did_indexer_attribute (chain_id, registry, identifier, name, item_index, value)
			SELECT $1::bigint, $2::bytea, $3::uuid, $4::bytea, $5::numeric, $6::bytea
			WHERE $5::numeric = (
			    SELECT COALESCE(MAX(item_index) + 1, 0) FROM did_indexer_attribute
			    WHERE chain_id = $1 AND registry = $2 AND identifier = $3
			      AND name_hash = sha256($4) AND name = $4 AND item_index >= 0
			)
		`, d.chainID, registry, id, name, index, value)
		return checkAttributeWrite(result, err)
	default:
		result, err := tx.ExecContext(ctx, `
			UPDATE did_indexer_attribute SET revoked = true
			WHERE chain_id = $1 AND registry = $2 AND identifier = $3
			  AND name_hash = sha256($4) AND name = $4 AND item_index = $5 AND value = $6
		`, d.chainID, registry, id, name, index, value)
		return checkAttributeWrite(result, err)
	}
}

func checkAttributeWrite(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("attribute event conflicts with indexed state")
	}
	return nil
}
