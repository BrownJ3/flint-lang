package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/tetratelabs/wazero"
)

var errRuntimeBusy = errors.New("Flint runtime is busy")

type requestWorkers struct {
	cpu     chan struct{}
	tickets chan struct{}
	runtime wazero.Runtime
	wasm    wazero.CompiledModule
	program serverImage
	backend *storage
}

func startRequestWorkers(backend *storage, image json.RawMessage, count int) (*requestWorkers, error) {
	pool := &requestWorkers{
		cpu:     make(chan struct{}, count),
		tickets: make(chan struct{}, count*5),
		backend: backend,
	}
	if err := json.Unmarshal(image, &pool.program); err != nil {
		return nil, err
	}
	ctx := context.Background()
	pool.runtime = wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigCompiler().WithCloseOnContextDone(true))
	if err := pool.link(ctx); err != nil {
		pool.close()
		return nil, err
	}
	return pool, nil
}

func (pool *requestWorkers) close() {
	_ = pool.runtime.Close(context.Background())
}

func (pool *requestWorkers) call(ctx context.Context, route string, args []json.RawMessage) (rpcReply, error) {
	select {
	case pool.tickets <- struct{}{}:
		defer func() { <-pool.tickets }()
	default:
		return rpcReply{}, errRuntimeBusy
	}

	queued, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	select {
	case pool.cpu <- struct{}{}:
		defer func() { <-pool.cpu }()
	case <-queued.Done():
		cancel()
		return rpcReply{}, errRuntimeBusy
	}
	ready := queued.Err() == nil
	cancel()
	if !ready {
		return rpcReply{}, errRuntimeBusy
	}
	ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return pool.invoke(ctx, route, args)
}

// The Wasm stack stays on the request goroutine. Disk I/O frees its execution
// slot and the goroutine reacquires a slot before returning to Wasm.
func (pool *requestWorkers) storageIO(ctx context.Context, operation string, args []json.RawMessage) (any, error) {
	<-pool.cpu
	defer func() { pool.cpu <- struct{}{} }()
	return pool.backend.operate(ctx, operation, args)
}
