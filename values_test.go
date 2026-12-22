package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// Run generated programs on the server and in the compiler's JavaScript engine, with values
// outside and inside memory, and compare all four results.
func TestGeneratedProgramsAgreeOnEveryPath(t *testing.T) {
	script, err := os.ReadFile("tests/generate.js")
	if err != nil {
		t.Fatal(err)
	}
	// Each engine holds a whole compiler, so only a few run at once.
	engines := make(chan struct{}, 4)
	for seed := 1000; seed < 1000+programCount(t, 12); seed++ {
		t.Run(strconv.Itoa(seed), func(t *testing.T) {
			t.Parallel()
			engines <- struct{}{}
			defer func() { <-engines }()
			compareGenerated(t, string(script), seed)
		})
	}
}

// FLINT_PROGRAMS raises the number of generated programs, here and in tests/values.test.js.
func programCount(t *testing.T, usual int) int {
	t.Helper()
	raw := os.Getenv("FLINT_PROGRAMS")
	if raw == "" {
		return usual
	}
	count, err := strconv.Atoi(raw)
	if err != nil || count < 1 {
		t.Fatalf("FLINT_PROGRAMS must be a positive number, got %q", raw)
	}
	return count
}

// The Go engine has no TextDecoder, and only this test runs the browser's code there.
const decoder = `var TextDecoder = class { decode(bytes) {
	return decodeURIComponent(Array.from(bytes, byte => '%' + byte.toString(16).padStart(2, '0')).join(''));
} };
`

func compareGenerated(t *testing.T, script string, seed int) {
	var expected []any
	for _, memory := range []bool{false, true} {
		// Each engine can load the compiler once.
		start := 0
		if memory {
			// Begin near the end of a page, so memory grows partway through the work.
			start = 65536 - 8*(seed%100+1)
		}
		vm := startEngine()
		t.Cleanup(vm.close)
		output, err := vm.eval(script + "\nJSON.stringify(generateProgram(" + strconv.Itoa(seed) + "))")
		if err != nil {
			t.Fatal(err)
		}
		var program struct {
			Source string
			Calls  [][2]json.RawMessage
		}
		if err := json.Unmarshal([]byte(output), &program); err != nil {
			t.Fatal(err)
		}
		app, err := prepareSources(vm, appSources{server: program.Source, browser: "fn mount() -> Bool { true }\n", memory: memory, heapStart: start})
		if err != nil {
			t.Fatal(err)
		}
		output, err = vm.eval(decoder + `(() => {
			const image = ` + string(app.image) + `;
			const map = value => new Map(Object.entries(value));
			const signatures = map(image.signatures);
			for (const signature of signatures.values()) signature.body = true;
			const app = FlintHosted.instantiate({ bytes: Uint8Array.from(image.bytes), imports: image.imports, literals: image.literals,
				signatures, arrays: map(image.arrays), recordTypes: map(image.recordTypes), layouts: image.layouts && map(image.layouts),
				choiceTypes: new Map(Object.entries(image.choiceTypes).map(([name, cases]) => [name, map(cases)])) }, {});
			return JSON.stringify(` + jsonText(t, program.Calls) + `.map(([name, args]) => {
				try { return app.run(name, ...args); } catch (error) {
					if (!/whole number/.test(error.message)) throw error;
					return 'overflow';
				}
			}));
		})()`)
		if err != nil {
			t.Fatal(err)
		}
		vm.close()
		var browser []any
		if err := json.Unmarshal([]byte(output), &browser); err != nil {
			t.Fatal(err)
		}
		if expected == nil {
			expected = browser
		}
		workers, err := startRequestWorkers(&storage{}, app.image, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer workers.close()
		for i, entry := range program.Calls {
			var name string
			var args []json.RawMessage
			if json.Unmarshal(entry[0], &name) != nil || json.Unmarshal(entry[1], &args) != nil {
				t.Fatalf("bad call %s", entry)
			}
			reply, err := workers.call(t.Context(), name, args)
			var server any
			if errors.Is(err, errOverflow) {
				server = "overflow"
			} else if err != nil || json.Unmarshal(reply.Result, &server) != nil {
				t.Fatalf("%s%s: %v %s", name, entry[1], err, reply.Result)
			}
			if !reflect.DeepEqual(server, expected[i]) || !reflect.DeepEqual(browser[i], expected[i]) {
				t.Errorf("%s%s, memory %v: server %v, browser %v, want %v", name, entry[1], memory, server, browser[i], expected[i])
			}
		}
	}
}

func jsonText(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestMemoryLimitStopsOnlyTheGreedyCall(t *testing.T) {
	vm := startEngine()
	app, err := prepareSources(vm, appSources{memory: true, browser: "fn mount() -> Bool { true }\n", server: `type Row {
  number: Int
  ratio: Float
}

server fn fill(rows: Int) -> Row {
  var index = 0
  var row = Row(0, 0.5)
  while index < rows {
    row = Row(row.number + 1, 0.25)
    index = index + 1
  }
  row
}
`})
	vm.close()
	if err != nil {
		t.Fatal(err)
	}
	workers, err := startRequestWorkers(&storage{}, app.image, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer workers.close()
	call := func(rows string) (rpcReply, error) {
		return workers.call(t.Context(), "fill", []json.RawMessage{json.RawMessage(rows)})
	}
	if reply, err := call("15000000"); err != nil || string(reply.Result) != `{"number":15000000,"ratio":0.25}` {
		t.Fatalf("call under the limit returned %s, %v", reply.Result, err)
	}
	if _, err := call("1000000000"); !errors.Is(err, errCallMemory) {
		t.Fatalf("call over the limit returned %v", err)
	}
	if reply, err := call("1"); err != nil || string(reply.Result) != `{"number":1,"ratio":0.25}` {
		t.Fatalf("the next call returned %s, %v", reply.Result, err)
	}
	if reply, err := call(`"many"`); err != nil || reply.Status != 422 {
		t.Fatalf("a malformed call returned %+v, %v", reply, err)
	}
}

// The engine leaves the first argument's upper bits beside a Bool result, so only the low bits count.
func TestBoolResultsIgnoreUnusedBits(t *testing.T) {
	vm := startEngine()
	app, err := prepareSources(vm, appSources{browser: "fn mount() -> Bool { true }\n",
		server: "server fn same(a: Float, b: Float) -> Bool { a == b }\n"})
	vm.close()
	if err != nil {
		t.Fatal(err)
	}
	workers, err := startRequestWorkers(&storage{}, app.image, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer workers.close()
	for _, entry := range [][3]string{{"1.5", "2.5", "false"}, {"1.5", "1.5", "true"}} {
		reply, err := workers.call(t.Context(), "same", []json.RawMessage{json.RawMessage(entry[0]), json.RawMessage(entry[1])})
		if err != nil || string(reply.Result) != entry[2] {
			t.Errorf("same(%s, %s) = %s, %v", entry[0], entry[1], reply.Result, err)
		}
	}
}

// A fatal stack overflow would stop every request, so deep and shared values must fail cleanly.
func TestDeepValuesCannotStopTheServer(t *testing.T) {
	const source = `type Two {
  left: Tree
  right: Tree
}

choice Tree {
  node: Two
  tip: Int
}

server fn kept(depth: Int) -> Int {
  let trees = [grow(depth, false)]
  array_count(trees)
}

server fn returned(depth: Int, shared: Bool) -> Tree { grow(depth, shared) }

fn grow(depth: Int, shared: Bool) -> Tree {
  var tree = tip(1)
  var index = 0
  while index < depth {
    let other = if shared { tree } else { tip(0) }
    tree = node(Two(tree, other))
    index = index + 1
  }
  tree
}
`
	for _, memory := range []bool{false, true} {
		vm := startEngine()
		app, err := prepareSources(vm, appSources{memory: memory, browser: "fn mount() -> Bool { true }\n", server: source})
		vm.close()
		if err != nil {
			t.Fatal(err)
		}
		workers, err := startRequestWorkers(&storage{}, app.image, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer workers.close()
		call := func(name string, args ...string) (string, error) {
			raw := make([]json.RawMessage, len(args))
			for i, arg := range args {
				raw[i] = json.RawMessage(arg)
			}
			reply, err := workers.call(t.Context(), name, raw)
			return string(reply.Result), err
		}
		if result, err := call("kept", "1000000"); err != nil || result != "1" {
			t.Errorf("memory %v: a deep value in a list returned %s, %v", memory, result, err)
		}
		if result, err := call("returned", "2", "true"); err != nil || strings.Count(result, `"tip"`) != 4 {
			t.Errorf("memory %v: a small tree returned %s, %v", memory, result, err)
		}
		// Just under the size limit, which must be the same on both paths.
		if result, err := call("returned", "18", "true"); err != nil || strings.Count(result, `"tip"`) != 1<<18 {
			t.Errorf("memory %v: a large shared tree failed: %v", memory, err)
		}
		if _, err := call("returned", "19", "true"); err == nil || !strings.Contains(err.Error(), "too large") {
			t.Errorf("memory %v: a tree over the size limit returned %v", memory, err)
		}
		if _, err := call("returned", "45", "true"); err == nil || !strings.Contains(err.Error(), "too large") {
			t.Errorf("memory %v: a value that shares its parts 45 times returned %v", memory, err)
		}
		// Each link adds a choice and a record. The last link holds a number.
		if result, err := call("returned", "4999", "false"); err != nil || !json.Valid([]byte(result)) {
			t.Errorf("memory %v: a value just under the depth limit failed: %v", memory, err)
		}
		if _, err := call("returned", "5000", "false"); err == nil || !strings.Contains(err.Error(), "nested too deeply") {
			t.Errorf("memory %v: a value just over the depth limit returned %v", memory, err)
		}
		if _, err := call("returned", "1000000", "false"); err == nil || !strings.Contains(err.Error(), "nested too deeply") {
			t.Errorf("memory %v: a deep result returned %v", memory, err)
		}
	}
}

func TestInputCopyStopsWithItsRequest(t *testing.T) {
	vm := startEngine()
	app, err := prepareSources(vm, appSources{heapStart: 65536, browser: "fn mount() -> Bool { true }\n",
		server: "type Note {\n  size: Int\n}\n\nserver fn echo(note: Note) -> Note { note }\n"})
	vm.close()
	if err != nil {
		t.Fatal(err)
	}
	workers, err := startRequestWorkers(&storage{}, app.image, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer workers.close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := workers.invoke(ctx, "echo", []json.RawMessage{json.RawMessage(`{"size":1}`)}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled call returned %v", err)
	}
}

func TestListsFollowTheMemoryLimits(t *testing.T) {
	vm := startEngine()
	app, err := prepareSources(vm, appSources{memory: true, browser: "fn mount() -> Bool { true }\n", server: `server fn grow(size: Int) -> Int {
  var items: Array[Int] = []
  while array_count(items) < size { items = array_append(items, 1) }
  array_count(items)
}

server fn send(rows: Int, size: Int) -> Array[Array[Float]] {
  var row: Array[Float] = []
  while array_count(row) < size { row = array_append(row, 0.5) }
  var items: Array[Array[Float]] = []
  while array_count(items) < rows { items = array_append(items, row) }
  items
}

server fn echo(items: Array[Float]) -> Array[Float] { array_append(items, 0.5) }
`})
	vm.close()
	if err != nil {
		t.Fatal(err)
	}
	workers, err := startRequestWorkers(&storage{}, app.image, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer workers.close()
	call := func(name string, args ...string) (string, error) {
		raw := make([]json.RawMessage, len(args))
		for i, arg := range args {
			raw[i] = json.RawMessage(arg)
		}
		reply, err := workers.call(t.Context(), name, raw)
		return string(reply.Result), err
	}
	if _, err := call("grow", "20000000"); !errors.Is(err, errCallMemory) {
		t.Errorf("a list past the limit returned %v", err)
	}
	if result, err := call("grow", "1000000"); err != nil || result != "1000000" {
		t.Errorf("a large list returned %s, %v", result, err)
	}
	if result, err := call("send", "2", "3"); err != nil || result != "[[0.5,0.5,0.5],[0.5,0.5,0.5]]" {
		t.Errorf("a list of lists returned %s, %v", result, err)
	}
	// Rows share one list, so this is small in memory and huge once copied out.
	if _, err := call("send", "100000", "100000"); !errors.Is(err, errValueSize) {
		t.Errorf("a shared list past the size limit returned %v", err)
	}
	numbers := "[1.5" + strings.Repeat(",-2.25", 100000) + "]"
	if result, err := call("echo", numbers); err != nil || result != numbers[:len(numbers)-1]+",0.5]" {
		t.Errorf("a large list input came back as %.80s, %v", result, err)
	}
}

// Each call adds one parameter, so copying the whole list every time would run out of memory.
func TestManySQLiteParameters(t *testing.T) {
	const source = `import std.sqlite[Row]

type Row {
  id: String
}

server fn find(size: Int) -> Array[Row] {
  if sqlite_save("a", Row("a")) == false { return [] }
  var params = sqlite_params("a")
  var marks = "?"
  while array_count(params) < size {
    params = sqlite_bind(params, "other " + int_text(array_count(params)))
    marks = marks + ",?"
  }
  sqlite_query_params("SELECT record FROM records WHERE id IN (" + marks + ")", params)
}
`
	for _, memory := range []bool{false, true} {
		vm := startEngine()
		app, err := prepareSources(vm, appSources{memory: memory, server: source, browser: "fn mount() -> Bool { true }\n"})
		vm.close()
		if err != nil {
			t.Fatal(err)
		}
		db, err := openSQLiteRuntime(t.TempDir(), 1)
		if err != nil {
			t.Fatal(err)
		}
		defer db.close()
		workers, err := startRequestWorkers(&storage{db: db}, app.image, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer workers.close()
		for _, size := range []string{"1", "2", "10000"} {
			reply, err := workers.call(t.Context(), "find", []json.RawMessage{json.RawMessage(size)})
			if err != nil || string(reply.Result) != `[{"id":"a"}]` {
				t.Errorf("memory %v: %s parameters returned %.200s, %v", memory, size, reply.Result, err)
			}
		}
	}
}

// An app may declare the binding itself, without std.sqlite. Both paths must give the same result.
func TestSQLiteBindWithoutTheLibrary(t *testing.T) {
	const source = `server extern fn sqlite_bind(params: Array[String], value: String) -> Array[String]

server fn add(items: Array[String]) -> Array[String] {
  let base = sqlite_bind(items, "z")
  sqlite_bind(base, "w")
}
`
	for _, memory := range []bool{false, true} {
		vm := startEngine()
		app, err := prepareSources(vm, appSources{memory: memory, server: source, browser: "fn mount() -> Bool { true }\n"})
		vm.close()
		if err != nil {
			t.Fatal(err)
		}
		workers, err := startRequestWorkers(&storage{}, app.image, 1)
		if err != nil {
			t.Fatal(err)
		}
		defer workers.close()
		reply, err := workers.call(t.Context(), "add", []json.RawMessage{json.RawMessage(`["y"]`)})
		if err != nil || string(reply.Result) != `["y","z","w"]` {
			t.Errorf("memory %v: returned %s, %v", memory, reply.Result, err)
		}
	}
}
