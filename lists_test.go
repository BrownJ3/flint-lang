package main

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// tests/lists.test.js runs the same calls on the browser runtime.
func TestListsMatchTheBrowserRuntime(t *testing.T) {
	for name, memory := range map[string]bool{"outside": false, "memory": true} {
		t.Run(name, func(t *testing.T) {
			workers := checkFixture(t, "lists", "sum(numbers()) == 0", memory)
			for _, name := range []string{"out_of_range", "empty_index"} {
				if _, err := workers.call(t.Context(), name, nil); err == nil || !strings.Contains(err.Error(), "out of bounds") {
					t.Errorf("%s returned %v", name, err)
				}
			}
		})
	}
}

// checkFixture runs the calls in a fixture and returns its workers for more checks.
func checkFixture(t *testing.T, fixture, mount string, memory bool) *requestWorkers {
	t.Helper()
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	vm := startEngine()
	app, err := prepareSources(vm, appSources{
		memory:  memory,
		server:  read("tests/fixtures/" + fixture + ".fl"),
		browser: "fn mount() -> Bool { " + mount + " }\n",
	})
	vm.close()
	if err != nil {
		t.Fatal(err)
	}
	workers, err := startRequestWorkers(&storage{}, app.image, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(workers.close)

	var calls [][3]json.RawMessage
	if err := json.Unmarshal([]byte(read("tests/fixtures/"+fixture+".json")), &calls); err != nil {
		t.Fatal(err)
	}
	for _, entry := range calls {
		var name string
		var args []json.RawMessage
		if json.Unmarshal(entry[0], &name) != nil || json.Unmarshal(entry[1], &args) != nil {
			t.Fatalf("bad fixture %s", entry)
		}
		started := time.Now()
		reply, err := workers.call(t.Context(), name, args)
		if err != nil || reply.Status != 200 {
			t.Errorf("%s%s returned %v, %+v", name, entry[1], err, reply)
			continue
		}
		var actual, expected any
		if json.Unmarshal(reply.Result, &actual) != nil || json.Unmarshal(entry[2], &expected) != nil {
			t.Fatalf("%s returned invalid JSON: %s", name, reply.Result)
		}
		if !reflect.DeepEqual(actual, expected) {
			t.Errorf("%s%s = %s, want %s", name, entry[1], reply.Result, entry[2])
		}
		if elapsed := time.Since(started); elapsed > time.Second {
			t.Errorf("%s took %s", name, elapsed)
		}
	}
	return workers
}
