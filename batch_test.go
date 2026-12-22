package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const batchSource = `import std.storage[Note]

type Note {
  text: String
}

choice Half {
  whole: Int
  odd: String
}

type Reply {
  status: Int
}

fn hidden(x: Int) -> Int { x }

server fn double(x: Int) -> Int { x * 2 }

server fn half(x: Int) -> Half {
  if x == x / 2 * 2 { whole(x / 2) } else { odd("odd " + int_text(x)) }
}

server fn teapot() -> Reply { Reply(418) }

server fn echo(items: Array[String]) -> Array[String] { array_append(items, "end") }

server fn save(text: String) -> Bool { storage_write(new_id(), Note(text)) }

server fn spin() -> Int {
  var x = 0
  while true { x = x + 1 }
  x
}

server fn broken() -> Int {
  let empty: Array[Int] = []
  array_at(empty, 0)
}

server fn long_text(doublings: Int) -> String {
  var text = "x"
  var index = 0
  while index < doublings {
    text = text + text
    index = index + 1
  }
  text
}
`

// batchApp serves batchSource with the given number of execution slots.
func batchApp(t *testing.T, memory bool, slots int) (*runtimeServer, string) {
	t.Helper()
	vm := startEngine()
	app, err := prepareSources(vm, appSources{memory: memory, server: batchSource, browser: "fn mount() -> Bool { true }\n"})
	vm.close()
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	app.workers, err = startRequestWorkers(&storage{directory: directory}, app.image, slots)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.workers.close)
	return app, directory
}

func sendBatch(ctx context.Context, app *runtimeServer, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/rpc", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	app.ServeHTTP(out, request)
	return out
}

// checkIdle fails if a finished batch kept a ticket or an execution slot.
func checkIdle(t *testing.T, app *runtimeServer) {
	t.Helper()
	if tickets, slots := len(app.workers.tickets), len(app.workers.cpu); tickets != 0 || slots != 0 {
		t.Errorf("the batch kept %d tickets and %d slots", tickets, slots)
	}
}

func savedNotes(t *testing.T, directory string) int {
	t.Helper()
	files, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

func TestBatchReplies(t *testing.T) {
	for _, memory := range []bool{false, true} {
		app, directory := batchApp(t, memory, 2)
		sixteen := "[" + strings.Repeat(`["double",[4]],`, 15) + `["double",[5]]]`
		for _, test := range []struct {
			name, body string
			status     int
			want       string
		}{
			{"results keep their order", `[["double",[1]],["double",[2]],["half",[6]]]`, 200, `[2,4,{"case":"whole","value":3}]`},
			{"a typed error is a result", `[["half",[3]],["double",[2]]]`, 200, `[{"case":"odd","value":"odd 3"},4]`},
			{"a record's status is only data", `[["teapot",[]],["double",[2]]]`, 200, `[{"status":418},4]`},
			{"sixteen calls on two slots", sixteen, 200, "[" + strings.Repeat("8,", 15) + "10]"},
			{"a failed call fails the batch", `[["double",[1]],["broken",[]]]`, 500, `could not handle`},
			{"a wrong argument fails the batch", `[["double",[1]],["double",["no"]]]`, 422, `Expected Int at x.`},
			{"seventeen calls", "[" + strings.Repeat(`["double",[4]],`, 16) + `["double",[5]]]`, 422, "1 to 16 calls"},
			{"no calls", `[]`, 422, "1 to 16 calls"},
			{"not a list", `{"double":[1]}`, 422, "1 to 16 calls"},
			{"null", `null`, 422, "1 to 16 calls"},
			{"a null name", `[[null,[1]]]`, 422, "1 to 16 calls"},
			{"null arguments", `[["double",null]]`, 422, "1 to 16 calls"},
			{"a missing part", `[["double"]]`, 422, "1 to 16 calls"},
			{"broken JSON", `[["double",[1]]`, 400, "valid JSON"},
			{"an unknown function stops every call", `[["save",["a"]],["missing",[]]]`, 404, "not found"},
			{"a helper is not a route", `[["save",["a"]],["hidden",[1]]]`, 404, "not found"},
			{"arguments at the limit", `[["save",["b"]],["echo",[["` + strings.Repeat("x", maxCallBytes-6) + `"]]]]`, 200, `x","end"]]`},
			{"arguments past the limit", `[["save",["a"]],["echo",[["` + strings.Repeat("x", maxCallBytes-5) + `"]]]]`, 413, "too large"},
			{"a body past the limit", `[["save",["a"]],["double",[1]]` + strings.Repeat(" ", maxBatchBytes) + `]`, 413, "too large"},
		} {
			reply := sendBatch(t.Context(), app, test.body)
			got := strings.TrimSpace(reply.Body.String())
			if reply.Code != test.status || !strings.Contains(got, test.want) || (test.status == 200 && strings.HasPrefix(test.want, "[") && got != test.want) {
				t.Errorf("memory %v, %s: got %d %.200s", memory, test.name, reply.Code, got)
			}
			// The browser treats a reply without this header as a failure.
			if typed := reply.Header().Get("X-Flint-Result") == "1"; typed != (test.status == 200) {
				t.Errorf("memory %v, %s: X-Flint-Result present is %v", memory, test.name, typed)
			}
			checkIdle(t, app)
		}
		// Only the allowed save may have run.
		if count := savedNotes(t, directory); count != 1 {
			t.Errorf("memory %v: refused batches left %d saved notes, want 1", memory, count)
		}
		// Each text fits alone. Together they pass the limit for one reply.
		big := `["long_text",[23]]`
		if reply := sendBatch(t.Context(), app, "["+big+"]"); reply.Code != 200 {
			t.Errorf("memory %v: one long text returned %d", memory, reply.Code)
		}
		if reply := sendBatch(t.Context(), app, "["+strings.Repeat(big+",", 9)+big+"]"); reply.Code != 500 {
			t.Errorf("memory %v: ten long texts returned %d with %d bytes", memory, reply.Code, reply.Body.Len())
		}
	}
}

func TestBatchRouteChecksTheRequest(t *testing.T) {
	app, _ := batchApp(t, false, 1)
	for _, test := range []struct {
		method, kind string
		status       int
	}{{"GET", "application/json", 405}, {"POST", "text/plain", 415}, {"POST", "", 415}} {
		request := httptest.NewRequest(test.method, "/rpc", strings.NewReader(`[["double",[1]]]`))
		request.Header.Set("Content-Type", test.kind)
		out := httptest.NewRecorder()
		app.ServeHTTP(out, request)
		if out.Code != test.status {
			t.Errorf("%s with type %q returned %d, want %d", test.method, test.kind, out.Code, test.status)
		}
	}
}

func TestBusyServerRunsNoneOfABatch(t *testing.T) {
	app, directory := batchApp(t, false, 2)
	body := `[["save",["a"]],["save",["b"]],["save",["c"]]]`
	refuse := func(name string) {
		t.Helper()
		started := time.Now()
		reply := sendBatch(t.Context(), app, body)
		if took := time.Since(started); took > 2*time.Second {
			t.Errorf("%s: turning the batch away took %v", name, took)
		}
		if reply.Code != 503 || reply.Header().Get("Retry-After") != "1" {
			t.Errorf("%s: got %d %s", name, reply.Code, reply.Body)
		}
		if count := savedNotes(t, directory); count != 0 {
			t.Errorf("%s: %d calls ran", name, count)
		}
	}
	// One ticket is left and this batch needs two.
	for range cap(app.workers.tickets) - 1 {
		app.workers.tickets <- struct{}{}
	}
	refuse("a nearly full queue")
	if len(app.workers.tickets) != cap(app.workers.tickets)-1 {
		t.Errorf("a refused batch changed the queue to %d tickets", len(app.workers.tickets))
	}
	for len(app.workers.tickets) > 0 {
		<-app.workers.tickets
	}

	app.workers.cpu <- struct{}{}
	app.workers.cpu <- struct{}{}
	refuse("no execution slot")
	<-app.workers.cpu
	// One slot is enough to finish every call. Waiting for the second must not turn the batch away.
	if reply := sendBatch(t.Context(), app, body); reply.Code != 200 || reply.Body.String() != "[true,true,true]" {
		t.Errorf("a batch with one free slot returned %d %s", reply.Code, reply.Body)
	}
	<-app.workers.cpu
	checkIdle(t, app)
}

func TestBatchStopsTogether(t *testing.T) {
	for _, memory := range []bool{false, true} {
		app, directory := batchApp(t, memory, 2)

		started := time.Now()
		reply := sendBatch(t.Context(), app, `[["spin",[]],["broken",[]],["save",["a"]]]`)
		if reply.Code != 500 || time.Since(started) > 3*time.Second {
			t.Errorf("a failure beside an endless call returned %d after %v", reply.Code, time.Since(started))
		}
		if count := savedNotes(t, directory); count != 0 {
			t.Errorf("a call started after another had failed")
		}
		checkIdle(t, app)

		// The reply is the first failure, not the error of the call it stopped.
		if reply := sendBatch(t.Context(), app, `[["spin",[]],["double",["no"]]]`); reply.Code != 422 {
			t.Errorf("a wrong argument beside an endless call returned %d %s", reply.Code, reply.Body)
		}

		// Both calls run at the same time, and closing the page stops them.
		ctx, leave := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			sendBatch(ctx, app, `[["spin",[]],["spin",[]]]`)
		}()
		until := time.Now().Add(2 * time.Second)
		for len(app.workers.cpu) < 2 && time.Now().Before(until) {
			time.Sleep(time.Millisecond)
		}
		if len(app.workers.cpu) != 2 {
			t.Error("two calls did not run at the same time")
		}
		leave()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("a batch kept running after its page closed")
		}
		checkIdle(t, app)
	}

	// One slot is taken, so a call waits for the other one far longer than a new request may.
	// The batch has begun, so it ends at its deadline and is not turned away as busy.
	app, _ := batchApp(t, false, 2)
	app.workers.cpu <- struct{}{}
	started := time.Now()
	reply := sendBatch(t.Context(), app, `[["double",[1]],["spin",[]],["spin",[]]]`)
	if took := time.Since(started); reply.Code != 504 || took < 4*time.Second || took > 7*time.Second {
		t.Errorf("an endless batch returned %d after %v, want 504 after one shared five-second deadline", reply.Code, took)
	}
	<-app.workers.cpu
	checkIdle(t, app)
	if reply := sendBatch(t.Context(), app, `[["double",[1]],["double",[2]]]`); reply.Body.String() != "[2,4]" {
		t.Errorf("the next batch returned %d %s", reply.Code, reply.Body)
	}
}

// Run with -race.
func TestBatchesStayApart(t *testing.T) {
	for _, memory := range []bool{false, true} {
		app, _ := batchApp(t, memory, 4)
		var wait sync.WaitGroup
		for client := range 4 {
			wait.Go(func() {
				for round := range 40 {
					var calls, want []any
					for call := range 8 {
						text := fmt.Sprintf("client %d round %d call %d", client, round, call)
						calls = append(calls, []any{"echo", []any{[]string{text}}})
						want = append(want, []string{text, "end"})
					}
					body, _ := json.Marshal(calls)
					expected, _ := json.Marshal(want)
					reply := sendBatch(t.Context(), app, string(body))
					if reply.Code != 200 || reply.Body.String() != string(expected) {
						t.Errorf("memory %v: got %d %s, want %s", memory, reply.Code, reply.Body, expected)
						return
					}
				}
			})
		}
		wait.Wait()
		checkIdle(t, app)
	}
}

func TestPanicInABatchBecomesAnError(t *testing.T) {
	app, _ := batchApp(t, false, 2)
	// A signature with no matching function makes the runtime panic.
	app.workers.program.Signatures["ghost"] = app.workers.program.Signatures["double"]
	args := []json.RawMessage{json.RawMessage("1")}
	if _, err := app.workers.batch(t.Context(), []batchCall{{"ghost", args}, {"double", args}}); err == nil || !strings.Contains(err.Error(), "panicked") {
		t.Errorf("a panic returned %v", err)
	}
	checkIdle(t, app)
}

func TestEveryBatchThatFitsIsAdmitted(t *testing.T) {
	pool := &requestWorkers{tickets: make(chan struct{}, 4)}
	for range 20000 {
		var wait sync.WaitGroup
		var admitted atomic.Int64
		for range 3 {
			wait.Go(func() {
				if pool.admit(2) {
					admitted.Add(1)
				}
			})
		}
		wait.Wait()
		if admitted.Load() != 2 || len(pool.tickets) != 4 {
			t.Fatalf("%d of three batches were admitted with %d tickets, want two with four", admitted.Load(), len(pool.tickets))
		}
		for range 4 {
			<-pool.tickets
		}
	}
}
