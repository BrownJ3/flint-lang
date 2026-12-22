package main

import (
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/tetratelabs/wazero/experimental"
)

// Each call gets fresh memory, and making and zeroing a new buffer every time kept the garbage
// collector busy. This pool reuses memory instead. What a call used is cleared when it ends, so no
// call can see another call's data.
//
// Most calls fit in one WebAssembly page. Those pages come from slabs outside the Go heap, and the
// system gives a slab real memory only where it is touched. A waiting call that used 2 KB costs 16 KB,
// not 64 KB. Calls that need more move to ordinary Go buffers.
const (
	wasmPage          = 64 << 10
	slabPages         = 64
	systemPage        = 16 << 10
	pooledMemoryLimit = 4 << 20
	// What all calls together may use beyond their first page and first 32 KB of text.
	serverMemoryLimit = 2 << 30
)

type memoryPool struct {
	buffers sync.Pool
	lock    sync.Mutex
	pages   []memoryPage
	held    atomic.Int64
}

// memoryPage keeps its slab in use. The pool keeps every page it has made, so a burst of calls leaves up
// to 16 KB for each one in reserve. Slabs return to the system when the whole pool is dropped.
type memoryPage struct {
	bytes []byte
	slab  *memorySlab
}

type memorySlab struct{ bytes []byte }

// page returns the page freed most recently, because that one already has real memory.
func (pool *memoryPool) page() memoryPage {
	pool.lock.Lock()
	defer pool.lock.Unlock()
	if len(pool.pages) == 0 {
		bytes, err := systemPages(slabPages * wasmPage)
		if err != nil {
			return memoryPage{bytes: make([]byte, wasmPage)}
		}
		slab := &memorySlab{bytes}
		runtime.AddCleanup(slab, freeSystemPages, bytes)
		for start := (slabPages - 1) * wasmPage; start >= 0; start -= wasmPage {
			pool.pages = append(pool.pages, memoryPage{bytes[start : start+wasmPage : start+wasmPage], slab})
		}
	}
	last := len(pool.pages) - 1
	page := pool.pages[last]
	pool.pages[last] = memoryPage{}
	pool.pages = pool.pages[:last]
	return page
}

// charge counts memory against the server's limit, or returns false when that would pass it.
func (pool *memoryPool) charge(size int64) bool {
	if pool.held.Add(size) > serverMemoryLimit {
		pool.held.Add(-size)
		return false
	}
	return true
}

func (pool *memoryPool) full() bool { return pool.held.Load() >= serverMemoryLimit/8*7 }

// forCall makes the memory for one call. Only the call itself may give it back, with release.
func (pool *memoryPool) forCall() (*pooledMemory, experimental.MemoryAllocator) {
	memory := &pooledMemory{pool: pool}
	return memory, experimental.MemoryAllocatorFunc(func(capacity, _ uint64) experimental.LinearMemory {
		if memory.buffer == nil && !memory.take(capacity) {
			panic("the memory for a Flint call was not taken before it started")
		}
		return memory
	})
}

// take gets the memory a call starts with, or returns false when the server has no more to give. An app
// with a lot of literal text starts with more than one page. wazero can't handle a refusal while it
// starts a module, so take the memory before that.
func (memory *pooledMemory) take(capacity uint64) bool {
	if capacity <= wasmPage {
		memory.first = memory.pool.page()
		memory.buffer = memory.first.bytes[:0]
		return true
	}
	return memory.Reallocate(capacity) != nil
}

type pooledMemory struct {
	pool *memoryPool
	// first is the page the call started in. It stays here after the call outgrows it.
	first    memoryPage
	buffer   []byte
	charged  int64
	refused  bool
	used     uint64
	released atomic.Bool
}

// release says the call is done with its memory, just before it closes its module. Nothing past used
// was written: the module only writes below the end of its heap.
func (memory *pooledMemory) release(used uint64) {
	memory.used = used
	memory.released.Store(true)
}

// Reallocate returns the memory at its new size, or nil when the server has no more to give. Bytes past
// the old length are always zero: reused memory was cleared, and new bytes from make are zero.
func (memory *pooledMemory) Reallocate(size uint64) []byte {
	if size <= uint64(cap(memory.buffer)) {
		memory.buffer = memory.buffer[:size]
		return memory.buffer
	}
	var larger []byte
	held, _ := memory.pool.buffers.Get().(*[]byte)
	reused := held != nil && uint64(cap(*held)) >= size
	// A reused buffer can be larger than this call asked for, and all of it is taken.
	taken := int64(size)
	if reused {
		taken = int64(cap(*held))
	}
	if !memory.pool.charge(taken - memory.charged) {
		if held != nil {
			memory.pool.buffers.Put(held)
		}
		memory.refused = true
		return nil
	}
	memory.charged = taken
	if reused {
		larger = (*held)[:size]
	} else {
		larger = make([]byte, size)
	}
	copy(larger, memory.buffer)
	memory.buffer = larger
	return larger
}

// Free runs once. Closing the whole runtime doesn't wait for running calls, so memory freed before its
// call released it is left untouched instead of being cleared under the running call.
func (memory *pooledMemory) Free() {
	buffer := memory.buffer
	memory.buffer = nil
	if buffer == nil {
		return
	}
	memory.pool.held.Add(-memory.charged)
	if !memory.released.Load() {
		return
	}
	used := memory.used
	if cap(buffer) > wasmPage {
		if cap(buffer) <= pooledMemoryLimit {
			clear(buffer[:min(used, uint64(len(buffer)))])
			memory.pool.buffers.Put(&buffer)
		}
		used = wasmPage
	}
	if page := memory.first; page.bytes != nil {
		clear(page.bytes[:min((used+systemPage-1)&^(systemPage-1), wasmPage)])
		memory.first = memoryPage{}
		memory.pool.lock.Lock()
		memory.pool.pages = append(memory.pool.pages, page)
		memory.pool.lock.Unlock()
	}
}
