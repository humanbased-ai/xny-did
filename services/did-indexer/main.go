package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
)

const pollInterval = 5 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) > 1 {
		if len(os.Args) != 2 || os.Args[1] != "parity-snapshot" {
			slog.Error("usage: did-indexer [parity-snapshot]")
			os.Exit(1)
		}
		if err := exportParitySnapshot(ctx, os.Stdout); err != nil {
			slog.Error("DID parity snapshot failed", "error", err)
			os.Exit(1)
		}
		return
	}
	if err := run(ctx); err != nil && ctx.Err() == nil {
		slog.Error("DID indexer stopped", "error", err)
		os.Exit(1)
	}
}

func networkDeployment(network string) (deployment, error) {
	switch network {
	case "base":
		return deployment{8453, common.HexToAddress("0xf73eD23b998b3987503F4F4Ba4eAb85386ebfCC4"), 49520325}, nil
	case "base-sepolia":
		return deployment{84532, common.HexToAddress("0x49bc9d93B52367b9Fc173C5bA206d0202A89643a"), 34957425}, nil
	default:
		return deployment{}, errors.New("DID_INDEXER_NETWORK must be base or base-sepolia")
	}
}

func run(ctx context.Context) error {
	d, err := networkDeployment(os.Getenv("DID_INDEXER_NETWORK"))
	if err != nil {
		return err
	}
	rpcURL := os.Getenv("DID_INDEXER_RPC_URL")
	endpoint, err := url.Parse(rpcURL)
	if err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "https" && endpoint.Scheme != "http") {
		return errors.New("DID_INDEXER_RPC_URL must be an HTTP(S) URL")
	}
	dsn := os.Getenv("DID_INDEXER_DATABASE_URL")
	if dsn == "" {
		return errors.New("DID_INDEXER_DATABASE_URL is required")
	}
	batchSize := uint64(500)
	if value := os.Getenv("DID_INDEXER_BATCH_SIZE"); value != "" {
		batchSize, err = strconv.ParseUint(value, 10, 64)
		if err != nil || batchSize == 0 {
			return errors.New("DID_INDEXER_BATCH_SIZE must be a positive integer")
		}
	}

	var stopBlock uint64
	if value := os.Getenv("DID_INDEXER_STOP_BLOCK"); value != "" {
		stopBlock, err = strconv.ParseUint(value, 10, 63)
		if err != nil || stopBlock < d.startBlock {
			return fmt.Errorf("DID_INDEXER_STOP_BLOCK must be at least %d", d.startBlock)
		}
	}
	listenAddr := os.Getenv("DID_INDEXER_LISTEN_ADDR")
	if listenAddr == "" {
		listenAddr = "127.0.0.1:8080"
	}

	setup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client, err := ethclient.DialContext(setup, rpcURL)
	if err != nil {
		return rpcError(setup, "connect")
	}
	defer client.Close()
	chainID, err := client.ChainID(setup)
	if err != nil {
		return rpcError(setup, "read chain ID")
	}
	if !chainID.IsInt64() || chainID.Int64() != d.chainID {
		return fmt.Errorf("RPC chain ID %s does not match configured chain %d", chainID, d.chainID)
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return errors.New("could not configure PostgreSQL")
	}
	defer db.Close()
	if err := db.PingContext(setup); err != nil {
		return errors.New("could not connect to PostgreSQL")
	}
	store := postgresStore{db: db}
	if err := store.migrate(setup); err != nil {
		return fmt.Errorf("prepare DID indexer schema: %w", err)
	}
	if stopBlock != 0 {
		cp, err := store.checkpoint(setup, d)
		if err != nil {
			return err
		}
		if cp.nextBlock-1 > stopBlock {
			return fmt.Errorf("database already indexed past DID_INDEXER_STOP_BLOCK (%d)", stopBlock)
		}
	}
	cancel()

	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return err
	}
	freshness := &indexFreshness{}
	metrics := &scanMetrics{}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", metrics)
	mux.Handle("/", newReadAPI(store, d, freshness))
	server := &http.Server{
		Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second,
	}
	defer server.Close()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	serveError := make(chan error, 1)
	go func() {
		serveError <- server.Serve(listener)
		stop()
	}()

	s := scanner{chain: rpcChain{client}, store: store, deployment: d, batchSize: batchSize, stopBlock: stopBlock, freshness: freshness}
	slog.Info("DID indexer started", "chain_id", d.chainID, "registry", d.registry.Hex(), "listen", listener.Addr())
	err = s.poll(ctx, metrics)
	select {
	case serverErr := <-serveError:
		return serverErr
	default:
		return err
	}
}

func (s scanner) poll(ctx context.Context, metrics *scanMetrics) error {
	for ctx.Err() == nil {
		batch, cancel := context.WithTimeout(ctx, 2*time.Minute)
		started := time.Now()
		metrics.start(started)
		progressed, err := s.step(batch)
		metrics.finish(time.Now(), progressed, err)
		cancel()
		if errors.Is(err, errCheckpointFork) {
			return err
		}
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			slog.Warn("DID indexer batch failed", "error", err)
		}
		if !progressed {
			select {
			case <-ctx.Done():
			case <-time.After(pollInterval):
			}
		}
	}
	return ctx.Err()
}
