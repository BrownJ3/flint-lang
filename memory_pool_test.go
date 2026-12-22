package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// A reused buffer must be all zeros at every size the next call can reach, including after growth.
func TestPooledMemoryNeverCarriesData(t *testing.T) {
	pool := &memoryPool{}
	for round := range 200 {
		memory, allocator := pool.forCall(nil)
		allocator.Allocate(65536, 1<<26)
		size := uint64(65536 * (1 + round%7))
		buffer := memory.Reallocate(65536)
		for i, value := range buffer {
			if value != 0 {
				t.Fatalf("round %d: byte %d of a fresh buffer is %d", round, i, value)
			}
		}
		buffer = memory.Reallocate(size)
		for i, value := range buffer {
			if value != 0 {
				t.Fatalf("round %d: byte %d after growth is %d", round, i, value)
			}
		}
		// Odd rounds use only part of the memory, so only that part is cleared.
		used := size
		if round%2 == 1 {
			used = size / 3
		}
		for i := range buffer[:used] {
			buffer[i] = 0xff
		}
		memory.release(used)
		memory.Free()
	}
	// Memory freed before its call released it, as when the runtime closes, is never cleared or reused.
	memory, allocator := pool.forCall(nil)
	allocator.Allocate(65536, 1<<26)
	buffer := memory.Reallocate(65536)
	buffer[100] = 42
	memory.Free()
	if buffer[100] != 42 {
		t.Fatal("memory still in use was cleared")
	}
	if next, _ := pool.forCall(nil); next != nil {
		next.take(65536)
		if &next.buffer[:1][0] == &buffer[0] {
			t.Fatal("memory still in use was handed to another call")
		}
	}
}

// Calls that fill memory with their own data, many at once, must only ever see their own.
func TestCallsDoNotSeeEachOthersMemory(t *testing.T) {
	vm := startEngine()
	app, err := prepareSources(vm, appSources{memory: true, browser: "fn mount() -> Bool { true }\n", server: `type Cell {
  owner: Int
  next: Chain
}

choice Chain {
  cell: Cell
  stop: Bool
}

server fn fill(owner: Int, size: Int) -> Int {
  var chain = stop(true)
  var index = 0
  while index < size {
    chain = cell(Cell(owner, chain))
    index = index + 1
  }
  var seen = 0
  var walking = true
  while walking {
    match chain {
      cell(entry) {
        if entry.owner != owner { return -1 }
        seen = seen + 1
        chain = entry.next
      }
      stop(value) { walking = false }
    }
  }
  seen
}

server fn fresh(rows: Int) -> Array[Int] {
  var items: Array[Int] = []
  while array_count(items) < rows { items = array_append(items, 0) }
  items
}
`})
	vm.close()
	if err != nil {
		t.Fatal(err)
	}
	workers, err := startRequestWorkers(&storage{}, app.image, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer workers.close()
	var group sync.WaitGroup
	for owner := 1; owner <= 8; owner++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for round := range 300 {
				size := []string{"10", "5000", "200000"}[round%3]
				reply, err := workers.call(t.Context(), "fill", []json.RawMessage{json.RawMessage(strings.Repeat("7", owner)), json.RawMessage(size)})
				if err == errRuntimeBusy {
					continue
				}
				if err != nil || string(reply.Result) != size {
					t.Errorf("owner %d: %s rows returned %s, %v", owner, size, reply.Result, err)
					return
				}
				reply, err = workers.call(t.Context(), "fresh", []json.RawMessage{json.RawMessage("3")})
				if err == nil && string(reply.Result) != "[0,0,0]" {
					t.Errorf("a fresh list returned %s", reply.Result)
					return
				}
			}
		}()
	}
	group.Wait()
	// A call stopped by its deadline leaves the next call with clean memory.
	for range 20 {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Millisecond)
		_, err := workers.invoke(ctx, "fill", []json.RawMessage{json.RawMessage("5"), json.RawMessage("100000000")})
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a call past its deadline returned %v", err)
		}
		if reply, err := workers.call(t.Context(), "fresh", []json.RawMessage{json.RawMessage("3")}); err != nil || string(reply.Result) != "[0,0,0]" {
			t.Fatalf("the next call returned %s, %v", reply.Result, err)
		}
	}
}
