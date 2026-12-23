package main

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func startMemoryWorkers(t *testing.T, server string, backend *storage, slots int) *requestWorkers {
	t.Helper()
	vm := startEngine()
	defer vm.close()
	app, err := prepareSources(vm, appSources{serverMemory: true, browser: "fn mount() -> Bool { true }\n", server: server})
	if err != nil {
		t.Fatal(err)
	}
	workers, err := startRequestWorkers(backend, app.image, slots)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(workers.close)
	return workers
}

// checkClean fails if a finished call left anything in a page the next call will get.
func checkClean(t *testing.T, workers *requestWorkers) {
	t.Helper()
	if held := workers.memory.held.Load(); held != 0 {
		t.Errorf("finished calls still count %d bytes", held)
	}
	for _, page := range workers.memory.pages {
		for i, value := range page.bytes {
			if value != 0 {
				t.Fatalf("byte %d of a free page is %d", i, value)
			}
		}
	}
}

func raw(values ...string) []json.RawMessage {
	args := make([]json.RawMessage, len(values))
	for i, value := range values {
		args[i] = json.RawMessage(value)
	}
	return args
}

// Compiled code can't be interrupted, so each way to run forever must reach a check.
func TestEndlessCallsStopAtTheirDeadline(t *testing.T) {
	workers := startMemoryWorkers(t, `server fn loop(x: Int) -> Int {
  var n = x
  while true { n = n + 1 }
  n
}
server fn visit(x: Int) -> Int {
  var items = [1, 2, 3]
  var n = x
  while array_count(items) < 1000 { items = array_append(items, n) }
  for a in items { for b in items { for c in items { for d in items { n = n + a * d } } } }
  n
}
fn fib(n: Int) -> Int { if n < 2 { n } else { fib(n - 1) + fib(n - 2) } }
server fn branch(x: Int) -> Int { fib(x) }
server fn quick(x: Int) -> Int { fib(x) }
fn long(rounds: Int) -> String {
  var value = "0123456789abcdef"
  var i = 0
  while i < rounds {
    value = value + value
    i = i + 1
  }
  value
}
server fn measure(x: Int) -> Int {
  let value = long(x)
  var n = 0
  while true { n = n + length(value) }
  n
}
server fn tidy(x: Int) -> Int {
  let value = long(x)
  var n = 0
  while true { n = n + length(trim(value)) }
  n
}
server fn extend(x: Int) -> Int {
  let value = long(x)
  var n = 0
  while true { n = n + length(value + "a") }
  n
}
server fn compare(x: Int) -> Int {
  let left = long(x)
  let right = long(x)
  var n = 0
  while true { if left == right { n = n + 1 } }
  n
}
server fn join(x: Int) -> Int {
  let value = long(x)
  var n = 0
  while true { if "a" + value == "b" { n = n + 1 } }
  n
}
server fn short(x: Int) -> Int {
  let items = [x, 2, 3, 4, 5, 6, 7, 8, 9, 10]
  var n = 0
  for a0 in items { for a1 in items { for a2 in items { for a3 in items { for a4 in items { for a5 in items { for a6 in items { for a7 in items { for a8 in items { for a9 in items { for a10 in items { for a11 in items { n = n + a0 }}}}}}}}}}}}
  n
}
fn few(x: Int) -> Int {
  var n = x
  while n < x + 3 { n = n + 1 }
  n
}
server fn often(x: Int) -> Int {
  var n = x
  while true { n = few(n) - 3 }
  n
}
server fn copy(x: Int) -> Int {
  var items = [1]
  while array_count(items) < x { items = array_append(items, 1) }
  let other = array_append(items, 2)
  var n = 0
  while true { n = n + array_count(array_append(items, 3)) }
  n
}
`, &storage{}, 2)
	for _, call := range [][2]string{{"loop", "1"}, {"visit", "1"}, {"short", "1"}, {"often", "1"}, {"branch", "60"}, {"measure", "20"}, {"tidy", "20"}, {"extend", "20"}, {"compare", "18"}, {"join", "20"}, {"copy", "3000000"}} {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		start := time.Now()
		_, err := workers.call(ctx, call[0], raw(call[1]))
		cancel()
		if took := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || took > 2*time.Second {
			t.Errorf("%s returned %v after %v", call[0], err, took)
		}
	}
	// Several checks in, a call that is allowed to finish still gives the right answer.
	if reply, err := workers.call(t.Context(), "quick", raw("25")); err != nil || string(reply.Result) != "75025" {
		t.Errorf("fib(25) returned %s, %v", reply.Result, err)
	}
	checkClean(t, workers)
}

// Thousands of calls wait on a held SQLite write at once, then every one finishes with its own answer.
func TestThousandsOfCallsCanWait(t *testing.T) {
	directory := t.TempDir()
	db, err := openSQLiteRuntime(directory, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	workers := startMemoryWorkers(t, `import std.sqlite[Note]

type Note { owner: Int }

server fn keep(owner: Int) -> Int {
  let note = Note(owner)
  let kept = sqlite_exists(int_text(owner))
  if kept { 0 - 1 } else { note.owner }
}
`, &storage{directory: directory, db: db}, 2)
	const calls = 3000
	// Every reader is taken, so each call waits inside its first storage call.
	readers := cap(db.readers)
	held := make([]*sqliteDB, readers)
	for i := range held {
		held[i] = <-db.readers
	}
	var group sync.WaitGroup
	for owner := range calls {
		group.Go(func() {
			want := strings.TrimSpace(string(mustJSON(owner)))
			for {
				reply, err := workers.call(t.Context(), "keep", raw(want))
				if errors.Is(err, errRuntimeBusy) {
					continue
				}
				if err != nil || string(reply.Result) != want {
					t.Errorf("call %d returned %s, %v", owner, reply.Result, err)
				}
				return
			}
		})
	}
	until := time.Now().Add(4 * time.Second)
	for len(workers.tickets) < calls && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if waiting := len(workers.tickets); waiting != calls {
		t.Errorf("%d calls were waiting, want %d", waiting, calls)
	}
	for _, reader := range held {
		db.readers <- reader
	}
	group.Wait()
	checkClean(t, workers)
}

// Thousands of calls can wait to use files, but only a few use them at once.
func TestFileOperationsAreLimited(t *testing.T) {
	workers := startMemoryWorkers(t, `import std.storage[Note]

type Note { owner: Int }

server fn keep(owner: Int) -> Bool { storage_write(int_text(owner), Note(owner)) }
`, &storage{directory: t.TempDir()}, 2)
	for range cap(workers.files) {
		workers.files <- struct{}{}
	}
	const calls = 1000
	// Windows can save a few dozen files a second here, so some calls reach their deadline first.
	slow := runtime.GOOS == "windows"
	var kept atomic.Int32
	var group sync.WaitGroup
	for owner := range calls {
		group.Go(func() {
			for {
				reply, err := workers.call(t.Context(), "keep", raw(string(mustJSON(owner))))
				if errors.Is(err, errRuntimeBusy) {
					continue
				}
				if err == nil && string(reply.Result) == "true" {
					kept.Add(1)
				} else if !slow || !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("call %d returned %s, %v", owner, reply.Result, err)
				}
				return
			}
		})
	}
	until := time.Now().Add(3 * time.Second)
	for len(workers.tickets) < calls && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if saved, err := os.ReadDir(workers.backend.directory); err != nil || len(saved) != 0 || len(workers.tickets) != calls {
		t.Errorf("%d calls were waiting and %d files were written, %v", len(workers.tickets), len(saved), err)
	}
	// A call that never gets a turn stops at its deadline.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	workers.cpu <- struct{}{}
	_, err := workers.storageIO(ctx, "", "storage_exists", raw(`"5000"`))
	<-workers.cpu
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("waiting too long returned %v", err)
	}
	for range cap(workers.files) {
		<-workers.files
	}
	group.Wait()
	if held := len(workers.files); held != 0 {
		t.Errorf("%d file operations kept their place", held)
	}
	if saved, err := os.ReadDir(workers.backend.directory); err != nil || kept.Load() == 0 || len(saved) < int(kept.Load()) || !slow && len(saved) != calls {
		t.Errorf("%d files were written and %d calls succeeded out of %d, %v", len(saved), kept.Load(), calls, err)
	}
	checkClean(t, workers)
}

func mustJSON(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

func TestServerMemoryLimit(t *testing.T) {
	workers := startMemoryWorkers(t, `server fn numbers(size: Int) -> Int {
  var items: Array[Int] = []
  while array_count(items) < size { items = array_append(items, 7) }
  array_count(items)
}
server fn text(rounds: Int) -> Int {
  var value = "0123456789abcdef"
  var i = 0
  while i < rounds {
    value = value + value
    i = i + 1
  }
  length(value)
}
`, &storage{}, 2)
	call := func(route, arg string) error {
		_, err := workers.call(t.Context(), route, raw(arg))
		return err
	}
	// Leave room for 1 MB.
	const taken = serverMemoryLimit/8*7 - 1<<20
	workers.memory.held.Store(taken)
	for _, route := range []string{"numbers", "text"} {
		if err := call(route, "10"); err != nil {
			t.Errorf("a small %s call returned %v", route, err)
		}
	}
	workers.memory.held.Store(serverMemoryLimit - 1<<20)
	if !workers.memory.full() {
		t.Error("the server takes new calls with its memory nearly gone")
	}
	if err := call("numbers", "10"); !errors.Is(err, errRuntimeBusy) {
		t.Errorf("a call to a full server returned %v", err)
	}
	// Calls that already run past the limit fail, and give back what they took.
	for route, arg := range map[string]string{"numbers": "1000000", "text": "20"} {
		if _, err := workers.invoke(t.Context(), route, raw(arg)); !errors.Is(err, errServerMemory) {
			t.Errorf("%s past the server's limit returned %v", route, err)
		}
	}
	if held := workers.memory.held.Load(); held != serverMemoryLimit-1<<20 {
		t.Errorf("failed calls changed the count to %d", held)
	}
	workers.memory.held.Store(0)
	// The limit for one call still applies, with its own message.
	if err := call("numbers", "100000000"); !errors.Is(err, errCallMemory) {
		t.Errorf("a call past its own limit returned %v", err)
	}
	checkClean(t, workers)
}

// What a call holds outside its WebAssembly memory counts too: its call stack, and what each string costs.
func TestStacksAndStringsAreCounted(t *testing.T) {
	directory := t.TempDir()
	db, err := openSQLiteRuntime(directory, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	workers := startMemoryWorkers(t, `import std.sqlite[Note]

type Note { owner: Int }

fn dive(depth: Int) -> Int {
  if depth == 0 {
    if sqlite_exists("a") { 1 } else { 0 }
  } else { dive(depth - 1) + 1 }
}
server fn deep(depth: Int) -> Int { dive(depth) }
fn sink(depth: Int) -> Int {
  if depth == 0 {
    var n = 0
    while n < 2000000000 { n = n + 1 }
    n
  } else { sink(depth - 1) + 1 }
}
server fn busy(depth: Int) -> Int { sink(depth) }
fn endless(x: Int) -> Int { endless(x + 1) + 1 }
server fn forever(x: Int) -> Int { endless(x) }
server fn wide(rounds: Int) -> Int {
  var i = 0
  var n = 0
  while i < rounds {
    n = dive(2)
    i = i + 1
  }
  n
}
server fn many(rounds: Int) -> Int {
  var i = 0
  while i < rounds {
    let text = int_text(i)
    i = i + 1
  }
  i
}
`, &storage{directory: directory, db: db}, 2)
	// Hold every reader, so each deep call waits with its whole stack.
	held := make([]*sqliteDB, cap(db.readers))
	for i := range held {
		held[i] = <-db.readers
	}
	const calls, depth = 8, 200000
	replies := make(chan error, calls)
	for range calls {
		go func() {
			reply, err := workers.call(t.Context(), "deep", raw("200000"))
			if err == nil && string(reply.Result) != "200000" {
				err = errors.New(string(reply.Result))
			}
			replies <- err
		}()
	}
	reach(t, workers, calls*depth*80, "eight waiting calls 200,000 deep")
	for _, reader := range held {
		db.readers <- reader
	}
	for range calls {
		if err := <-replies; err != nil {
			t.Errorf("a deep call returned %v", err)
		}
	}
	// A few thousand calls deep is too shallow to reach a check, so waiting itself must count the stack.
	for i := range held {
		held[i] = <-db.readers
	}
	go func() {
		_, err := workers.call(t.Context(), "deep", raw("3000"))
		replies <- err
	}()
	reach(t, workers, 3000*80, "a waiting call 3,000 deep")
	for _, reader := range held {
		db.readers <- reader
	}
	if err := <-replies; err != nil {
		t.Errorf("a call 3,000 deep returned %v", err)
	}
	// A call that computes and never waits is counted at its checks.
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	go func() {
		_, err := workers.call(ctx, "busy", raw("100000"))
		replies <- err
	}()
	reach(t, workers, 100000*80, "a computing call 100,000 deep")
	cancel()
	if err := <-replies; !errors.Is(err, context.Canceled) {
		t.Errorf("a stopped call returned %v", err)
	}
	// Shallow calls in a loop stay cheap.
	if reply, err := workers.call(t.Context(), "wide", raw("20000")); err != nil || string(reply.Result) != "2" {
		t.Errorf("shallow calls returned %s, %v", reply.Result, err)
	}
	// Each turn of a loop reuses the space of the last one, so endless new strings fit.
	if reply, err := workers.call(t.Context(), "many", raw("20000000")); err != nil || string(reply.Result) != "20000000" {
		t.Errorf("many new strings returned %s, %v", reply.Result, err)
	}
	// Endless recursion fills the engine's own stack limit first.
	if _, err := workers.call(t.Context(), "forever", raw("1")); err == nil || !strings.Contains(err.Error(), "stack overflow") {
		t.Errorf("endless recursion returned %v, want a stack overflow", err)
	}
	checkClean(t, workers)
}

// A reused buffer counts in full, even when the call asked for less.
func TestReusedBuffersAreCounted(t *testing.T) {
	pool := &memoryPool{}
	for round := range 50 {
		memory, allocator := pool.forCall(nil)
		allocator.Allocate(wasmPage, 1<<26)
		memory.Reallocate(wasmPage)
		memory.Reallocate(2 * wasmPage)
		memory.Reallocate(pooledMemoryLimit)
		if counted := pool.held.Load(); counted != int64(cap(memory.buffer)) || counted < pooledMemoryLimit {
			t.Fatalf("round %d: a %d byte buffer counts %d", round, cap(memory.buffer), counted)
		}
		memory.release(pooledMemoryLimit)
		memory.Free()
		if counted := pool.held.Load(); counted != 0 {
			t.Fatalf("round %d: %d bytes still count", round, counted)
		}
	}
}

// reach waits for the shared count to include at least this much.
func reach(t *testing.T, workers *requestWorkers, least int64, what string) {
	t.Helper()
	until := time.Now().Add(3 * time.Second)
	for workers.memory.held.Load() < least-freeText && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if counted := workers.memory.held.Load(); counted < least-freeText {
		t.Errorf("%s counts %d bytes, want about %d", what, counted, least)
	}
}

// Building a long text by adding to its end must not keep a copy of every step.
func TestLongTextIsBuiltInPlace(t *testing.T) {
	workers := startMemoryWorkers(t, `server fn report(rows: Int) -> String {
  var out = ""
  var i = 0
  while i < rows {
    out = out + "row,2026-12-21,Some Person Name,12.50," + int_text(i) + ";"
    i = i + 1
  }
  out
}
server fn branches(rounds: Int) -> Array[String] {
  var base = "0123456789"
  var i = 0
  while i < rounds {
    base = base + base
    i = i + 1
  }
  let first = base + "one"
  let second = base + "two"
  let longer = first + "more"
  let again = base + "one"
  let same = if again == first { "same" } else { "different" }
  let other = first + "less"
  [base, first, second, longer, other, same, base + "", "" + first, trim(longer + "  ") + "end"]
}
`, &storage{}, 2)
	reply, err := workers.call(t.Context(), "report", raw("20000"))
	var want strings.Builder
	want.WriteByte('"')
	for i := range 20000 {
		want.WriteString("row,2026-12-21,Some Person Name,12.50," + string(mustJSON(i)) + ";")
	}
	want.WriteByte('"')
	if err != nil || string(reply.Result) != want.String() {
		t.Errorf("a long report returned %d bytes, %v, want %d bytes", len(reply.Result), err, want.Len())
	}
	for _, rounds := range []int{0, 4, 5, 6, 10} {
		base := strings.Repeat("0123456789", 1<<rounds)
		want := string(mustJSON([]string{base, base + "one", base + "two", base + "onemore", base + "oneless", "same", base, base + "one", base + "onemoreend"}))
		reply, err := workers.call(t.Context(), "branches", raw(string(mustJSON(rounds))))
		if err != nil || string(reply.Result) != want {
			t.Errorf("%d rounds returned %.200s, %v", rounds, reply.Result, err)
		}
	}
	checkClean(t, workers)
}

// Random joins, with many strings sharing each start, must match ordinary strings.
func TestJoinedTextNeverChanges(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 200 {
		call := &serverCall{pool: &requestWorkers{}, strings: make(map[string]uint64)}
		plain := []string{strings.Repeat("a", 250), "b", ""}
		handles := make([]uint64, len(plain))
		for i, text := range plain {
			handles[i] = call.encode("String", text)
		}
		for range 100 {
			// Favor the newest string, as a loop does.
			i, j := len(plain)-1, random.IntN(len(plain))
			if random.IntN(3) == 0 {
				i = random.IntN(len(plain))
			}
			if len(plain[i])+len(plain[j]) > 20000 {
				j = 1
			}
			handles = append(handles, call.join(call.decode("String", handles[i]).(string), call.decode("String", handles[j]).(string)))
			plain = append(plain, strings.Clone(plain[i]+plain[j]))
		}
		// Every buffer counts in full, with the room it keeps for later.
		var room int64
		for _, buffer := range call.tails {
			room += int64(cap(buffer))
		}
		if call.text < room {
			t.Fatalf("buffers of %d bytes count as %d", room, call.text)
		}
		for i, text := range plain {
			if call.decode("String", handles[i]).(string) != text {
				t.Fatalf("string %d changed", i)
			}
			for j := range i {
				if (handles[i] == handles[j]) != (text == plain[j]) {
					t.Fatalf("strings %d and %d compare wrongly", i, j)
				}
			}
		}
	}
}

// A loop can finish with the end of the heap far below the furthest place it wrote. All of it must be
// cleared before another call gets the memory.
func TestMemoryALoopReusedIsCleared(t *testing.T) {
	workers := startMemoryWorkers(t, `type Row {
  a: Int
  b: Int
}
server fn low(size: Int) -> Int {
  var turns = 0
  while turns < 3 {
    var rows: Array[Row] = []
    while array_count(rows) < size { rows = array_append(rows, Row(-1, -1)) }
    turns = turns + 1
  }
  turns
}
server fn words(size: Int) -> Int {
  var n = 0
  for turn in [1, 2, 3] {
    var text = "secret"
    while length(text) < size { text = text + text }
    n = n + 1
  }
  n
}
server fn stopped(size: Int) -> Int {
  var turns = 0
  while turns < 3 {
    var rows: Array[Row] = []
    while array_count(rows) < size { rows = array_append(rows, Row(-1, -1)) }
    if turns == 1 { return array_at([1], size) }
    turns = turns + 1
  }
  turns
}
`, &storage{}, 1)
	for _, size := range []string{"5", "500", "2000", "20000", "100000"} {
		for _, name := range []string{"low", "words", "stopped"} {
			reply, err := workers.call(t.Context(), name, raw(size))
			if name == "stopped" {
				if !errors.Is(err, errArrayIndex) {
					t.Errorf("%s(%s) returned %s, %v", name, size, reply.Result, err)
				}
			} else if err != nil || string(reply.Result) != "3" {
				t.Errorf("%s(%s) returned %s, %v", name, size, reply.Result, err)
			}
			checkClean(t, workers)
			// Larger buffers are kept too, so look inside the one the next call would get.
			if held, _ := workers.memory.buffers.Get().(*[]byte); held != nil {
				for i, value := range (*held)[:cap(*held)] {
					if value != 0 {
						t.Fatalf("after %s(%s), byte %d of a kept buffer is %d", name, size, i, value)
					}
				}
				workers.memory.buffers.Put(held)
			}
		}
	}
}

// The older path holds every string until the call ends, so there endless new strings reach a limit.
func TestTextOutsideMemoryIsLimited(t *testing.T) {
	vm := startEngine()
	defer vm.close()
	app, err := prepareSources(vm, appSources{browser: "fn mount() -> Bool { true }\n", server: `server fn many(rounds: Int) -> Int {
  var i = 0
  while i < rounds {
    let text = int_text(i)
    i = i + 1
  }
  i
}
`})
	if err != nil {
		t.Fatal(err)
	}
	workers, err := startRequestWorkers(&storage{}, app.image, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer workers.close()
	if _, err := workers.call(t.Context(), "many", raw("100000000")); !errors.Is(err, errCallText) {
		t.Errorf("endless new strings returned %v, want the limit for text and nested calls", err)
	}
}

// Text written in the app is copied into every call's memory, so it must count toward the server's limit.
func TestLiteralTextCountsTowardTheLimit(t *testing.T) {
	text := strings.Repeat("literal ", 1<<17)
	workers := startMemoryWorkers(t, `import std.time
server fn hold(ms: Int) -> Int {
  wait_ms(ms)
  length("`+text+`")
}
server fn quick(x: Int) -> Int { x }
`, &storage{}, 2)
	done := make(chan error, 8)
	for range cap(done) {
		go func() {
			reply, err := workers.call(t.Context(), "hold", raw("300"))
			if err == nil && string(reply.Result) != "1048576" {
				err = errors.New("got " + string(reply.Result))
			}
			done <- err
		}()
	}
	most := int64(0)
	for finished := 0; finished < cap(done); {
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
			finished++
		case <-time.After(5 * time.Millisecond):
			most = max(most, workers.memory.held.Load())
		}
	}
	if most < int64(cap(done))<<20 {
		t.Errorf("%d waiting calls with 1 MB of literal text counted %d bytes", cap(done), most)
	}
	workers.memory.held.Add(serverMemoryLimit)
	if _, err := workers.invoke(t.Context(), "quick", raw("0")); !errors.Is(err, errNoStartMemory) {
		t.Errorf("a full server returned %v, want its memory limit", err)
	}
	workers.memory.held.Add(-serverMemoryLimit)
	// The last call to be let in can find no room left. It gets the busy reply, which is safe to retry.
	workers.memory.held.Add(serverMemoryLimit/8*7 - 1)
	workers.startSize = serverMemoryLimit / 4
	if _, err := workers.call(t.Context(), "quick", raw("0")); !errors.Is(err, errRuntimeBusy) {
		t.Errorf("a call with no room to start returned %v, want busy", err)
	}
	workers.memory.held.Add(-(serverMemoryLimit/8*7 - 1))
	workers.startSize = 17 * wasmPage
	if _, err := workers.call(t.Context(), "hold", raw("0")); err != nil {
		t.Error(err)
	}
	checkClean(t, workers)
}
