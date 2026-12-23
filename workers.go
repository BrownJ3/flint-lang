package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tetratelabs/wazero"
)

var errRuntimeBusy = errors.New("Flint runtime is busy")

// A waiting call holds little memory, so a server can hold thousands. The memory limit covers what
// larger calls add. Values kept outside WebAssembly aren't counted, so that path stays at five calls per slot.
const maxCalls = 16384

// Each file operation takes a system thread while the disk works, and the process stops if it runs out
// of threads. Calls past this many wait their turn without one. SQLite has its own few connections.
const maxFileOperations = 64

type callRuntime struct {
	wazero.Runtime
	wasm wazero.CompiledModule
}

type requestWorkers struct {
	cpu     chan struct{}
	tickets chan struct{}
	files   chan struct{}
	// long has one place for each execution slot. A call that has used its first turn needs one to go on.
	long chan struct{}
	// waiting counts the calls that want an execution slot and don't have one.
	waiting  atomic.Int64
	visitors visitors
	// admission is held while adding tickets. Finished calls remove theirs without it.
	admission sync.Mutex
	// Starting and ending a call takes a lock on its runtime. With one runtime for all of them, calls
	// spent most of their time in line for it. There is one for each slot, sharing the compiled code.
	runtimes []callRuntime
	code     wazero.CompilationCache
	program  serverImage
	backend  *storage
	services *serviceClient
	// memory reuses cleared buffers when values live in WebAssembly memory.
	memory memoryPool
	// startSize is the memory each call starts with. Literal text can take it past one page.
	startSize uint64
}

func startRequestWorkers(backend *storage, image json.RawMessage, count int) (*requestWorkers, error) {
	pool := &requestWorkers{
		cpu:      make(chan struct{}, count),
		files:    make(chan struct{}, maxFileOperations),
		long:     make(chan struct{}, count),
		backend:  backend,
		services: newServiceClient(os.Getenv("FLINT_HTTP_ALLOW")),
	}
	pool.visitors.header = strings.TrimSpace(os.Getenv("FLINT_VISITOR_HEADER"))
	limit, err := memoryLimit(os.Getenv("FLINT_MEMORY"))
	if err != nil {
		return nil, err
	}
	pool.memory.limit = limit
	if err := json.Unmarshal(image, &pool.program); err != nil {
		return nil, err
	}
	if stackField == nil {
		log.Print("Flint can't read wazero's stack size, so the memory limit won't include nested calls.")
	}
	ctx := context.Background()
	inMemory := pool.program.Layouts != nil
	if inMemory {
		pool.tickets = make(chan struct{}, maxCalls)
	} else {
		pool.tickets = make(chan struct{}, count*5)
	}
	// Code compiled for memory checks the deadline itself, far more cheaply than wazero can.
	pool.code = wazero.NewCompilationCache()
	config := wazero.NewRuntimeConfigCompiler().WithCloseOnContextDone(!inMemory).WithCompilationCache(pool.code)
	for range count {
		runtime := wazero.NewRuntimeWithConfig(ctx, config)
		pool.runtimes = append(pool.runtimes, callRuntime{Runtime: runtime})
		wasm, err := pool.link(ctx, runtime)
		if err != nil {
			pool.close()
			return nil, err
		}
		pool.runtimes[len(pool.runtimes)-1].wasm = wasm
		if memory := wasm.ExportedMemories()["flint:memory"]; memory != nil {
			pool.startSize = uint64(memory.Min()) * wasmPage
		}
	}
	return pool, nil
}

func (pool *requestWorkers) close() {
	for _, runtime := range pool.runtimes {
		_ = runtime.Close(context.Background())
	}
	_ = pool.code.Close(context.Background())
}

func (pool *requestWorkers) call(ctx context.Context, route string, args []json.RawMessage) (rpcReply, error) {
	if !pool.admit(1) {
		return rpcReply{}, errRuntimeBusy
	}
	defer func() { <-pool.tickets }()
	if err := pool.firstSlot(ctx); err != nil {
		return rpcReply{}, err
	}
	defer func() { <-pool.cpu }()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	reply, err := pool.invoke(ctx, route, args)
	if errors.Is(err, errNoStartMemory) {
		err = errRuntimeBusy
	}
	return reply, err
}

// admit takes the given number of queue tickets, or none of them. The lock keeps two batches from
// each holding part of what the other needs.
func (pool *requestWorkers) admit(count int) bool {
	pool.admission.Lock()
	defer pool.admission.Unlock()
	if cap(pool.tickets)-len(pool.tickets) < count || pool.memory.full() {
		return false
	}
	for range count {
		pool.tickets <- struct{}{}
	}
	return true
}

// firstSlot waits a short time for an execution slot, so a request is turned away before any of its code runs.
func (pool *requestWorkers) firstSlot(ctx context.Context) error {
	select {
	case pool.cpu <- struct{}{}:
		return nil
	default:
	}
	pool.waiting.Add(1)
	defer pool.waiting.Add(-1)
	queued, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	select {
	case pool.cpu <- struct{}{}:
		if queued.Err() != nil {
			<-pool.cpu
			return errRuntimeBusy
		}
		return nil
	case <-queued.Done():
		return errRuntimeBusy
	}
}

// A call that computes for longer than this lets others have a turn.
const turnTime = 10 * time.Millisecond

// pause gives up a call's execution slot while something else does the work, and resume takes one again.
func (pool *requestWorkers) pause(ctx context.Context) {
	if call, _ := ctx.Value(callContextKey{}).(*serverCall); call != nil {
		call.endTurns()
	}
	<-pool.cpu
}

func (pool *requestWorkers) resume(ctx context.Context) {
	select {
	case pool.cpu <- struct{}{}:
	default:
		pool.waiting.Add(1)
		pool.cpu <- struct{}{}
		pool.waiting.Add(-1)
	}
	if call, _ := ctx.Value(callContextKey{}).(*serverCall); call != nil {
		call.turn = time.Now()
	}
}

// takeTurns lets other calls run when this one has computed for a while. Calls past their first turn also
// share the places in long, so a new call waits behind at most one turn of each slot, however many long
// calls there are. A call always has its execution slot again when this returns.
func (call *serverCall) takeTurns(ctx context.Context) error {
	pool := call.pool
	// A group of saves holds up every other save, so it isn't made to wait.
	if pool.waiting.Load() == 0 || call.group != nil || time.Since(call.turn) < turnTime {
		return nil
	}
	call.endTurns()
	<-pool.cpu
	pool.waiting.Add(1)
	defer pool.waiting.Add(-1)
	select {
	case pool.long <- struct{}{}:
		call.long = true
	case <-ctx.Done():
	}
	pool.cpu <- struct{}{}
	call.turn = time.Now()
	return ctx.Err()
}

func (call *serverCall) endTurns() {
	if call.long {
		<-call.pool.long
		call.long = false
	}
}

// waitFor frees the call's execution slot until a service answers.
func (pool *requestWorkers) waitFor(ctx context.Context, binding wasmImport, args []json.RawMessage) serviceResult {
	pool.pause(ctx)
	defer pool.resume(ctx)
	return pool.request(ctx, binding, args)
}

// The Wasm stack stays on the request goroutine. Disk I/O frees its execution
// slot and the goroutine reacquires a slot before returning to Wasm.
func (pool *requestWorkers) storageIO(ctx context.Context, table, operation string, args []json.RawMessage) (any, error) {
	pool.pause(ctx)
	defer pool.resume(ctx)
	if strings.HasPrefix(operation, "storage_") {
		select {
		case pool.files <- struct{}{}:
			defer func() { <-pool.files }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return pool.backend.of(table).operate(ctx, operation, args)
}
