package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tests/optionals.test.js runs the same calls on the browser runtime.
func TestOptionalsMatchTheBrowserRuntime(t *testing.T) {
	for name, memory := range map[string]bool{"outside": false, "memory": true} {
		t.Run(name, func(t *testing.T) {
			workers := checkFixture(t, "optionals", `value_or(some(true), false)`, memory)
			// Only optional fields may be left out or null, and a present value still has to fit.
			for _, person := range []string{`{}`, `{"nickname":"A"}`, `{"name":null}`, `{"name":"Ada","nickname":4}`, `{"name":"Ada","other":1}`, `null`} {
				reply, err := workers.call(t.Context(), "display", []json.RawMessage{json.RawMessage(person)})
				if err != nil || reply.Status != 422 {
					t.Errorf("%s returned %+v, %v", person, reply, err)
				}
			}
			// A deep value stops with an error instead of exhausting the stack.
			reply, err := workers.call(t.Context(), "chained", raw("20000"))
			if err == nil || !strings.Contains(err.Error(), "nested too deeply") {
				t.Errorf("a deep chain returned %d, %v", reply.Status, err)
			}
		})
	}
}

// Adding an optional field to a saved record keeps its old rows readable.
func TestSavedDataGainsAnOptionalField(t *testing.T) {
	for name, memory := range map[string]bool{"outside": false, "memory": true} {
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			start := func(fields, saved string) *requestWorkers {
				t.Helper()
				db, err := openSQLiteRuntime(directory, 1)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(db.close)
				vm := startEngine()
				defer vm.close()
				app, err := prepareSources(vm, appSources{serverMemory: memory, browser: "fn mount() -> Bool { true }\n", server: `import std.sqlite[Note]

type Note {
` + fields + `
}

server fn save(key: String) -> Bool { sqlite_save(key, ` + saved + `) }
server fn find(key: String) -> Note? { sqlite_find(key) }
server fn all() -> Array[Note] { sqlite_query("SELECT record FROM records ORDER BY id") }
`})
				if err != nil {
					t.Fatal(err)
				}
				workers, err := startRequestWorkers(&storage{directory: directory, db: db}, app.image, 1)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(workers.close)
				return workers
			}
			expect := func(workers *requestWorkers, route, want string, args ...string) {
				t.Helper()
				reply, err := workers.call(t.Context(), route, raw(args...))
				if err != nil || string(reply.Result) != want {
					t.Errorf("%s%v returned %s, %v, want %s", route, args, reply.Result, err, want)
				}
			}
			before := start("  text: String", `Note("old")`)
			expect(before, "save", "true", `"a"`)
			expect(before, "find", `{"text":"old"}`, `"a"`)
			after := start("  text: String\n  stars: Int?", `Note("new", some(0))`)
			expect(after, "find", `{"stars":null,"text":"old"}`, `"a"`)
			expect(after, "save", "true", `"b"`)
			expect(after, "all", `[{"stars":null,"text":"old"},{"stars":0,"text":"new"}]`)
			expect(after, "find", "null", `"missing"`)
			expect(after, "find", "null", `"not a key!"`)
		})
	}
}

func TestJSONReadsMissingAndNullFields(t *testing.T) {
	for name, memory := range map[string]bool{"outside": false, "memory": true} {
		t.Run(name, func(t *testing.T) {
			vm := startEngine()
			defer vm.close()
			app, err := prepareSources(vm, appSources{serverMemory: memory, browser: "fn mount() -> Bool { true }\n", server: `import std.json[Place]

type Spot { x: Int? }
type Place {
  name: String
  spot: Spot?
  tags: Array[String]?
}

server fn read(text: String) -> Place? { place_from_json(text) }
server fn copy(text: String) -> String {
  match place_from_json(text) { some(place) { place_to_json(place) } none { "" } }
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
			for text, want := range map[string]string{
				`{"name":"A"}`: `{"name":"A","spot":null,"tags":null}`,
				`{"name":"A","spot":{"y":2},"tags":[],"extra":1}`: `{"name":"A","spot":{"x":null},"tags":[]}`,
				`{"name":"A","spot":{"x":0,"y":2},"tags":null}`:   `{"name":"A","spot":{"x":0},"tags":null}`,
				`{"spot":null}`:            `null`,
				`{"name":null}`:            `null`,
				`{"name":"A","tags":[1]}`:  `null`,
				`{"name":"A","spot":"no"}`: `null`,
				`null`:                     `null`,
				`[]`:                       `null`,
				`{`:                        `null`,
			} {
				reply, err := workers.call(t.Context(), "read", raw(string(mustJSON(text))))
				if err != nil || string(reply.Result) != want {
					t.Errorf("reading %s returned %s, %v, want %s", text, reply.Result, err, want)
				}
			}
			reply, err := workers.call(t.Context(), "copy", raw(string(mustJSON(`{"name":"A","extra":1}`))))
			if want := string(mustJSON(`{"name":"A","spot":null,"tags":null}`)); err != nil || string(reply.Result) != want {
				t.Errorf("copy returned %s, %v", reply.Result, err)
			}
		})
	}
}

// A service that leaves out a choice's value sent a broken reply, even when that value is optional.
func TestJSONNeedsAChoiceValue(t *testing.T) {
	workers := startSource(t, t.TempDir(), `import std.json[Holder]

choice Pick {
  a: Int?
  b: String
}
type Holder { pick: Pick }

server fn read(text: String) -> Holder? { holder_from_json(text) }
server fn echo(holder: Holder) -> Holder { holder }
`)
	for text, want := range map[string]string{
		`{"pick":{"case":"a"}}`:              `null`,
		`{"pick":{"case":"a","x":1}}`:        `null`,
		`{"pick":{"case":"a","value":null}}`: `{"pick":{"case":"a","value":null}}`,
		`{"pick":{"case":"a","value":0}}`:    `{"pick":{"case":"a","value":0}}`,
	} {
		reply, err := workers.call(t.Context(), "read", raw(string(mustJSON(text))))
		if err != nil || string(reply.Result) != want {
			t.Errorf("reading %s returned %s, %v, want %s", text, reply.Result, err, want)
		}
		reply, err = workers.call(t.Context(), "echo", []json.RawMessage{json.RawMessage(text)})
		if err != nil || (want == "null") != (reply.Status == 422) {
			t.Errorf("sending %s returned %+v, %v", text, reply, err)
		}
	}
}

// The template drops fields a type no longer has, even inside a value the template has as none.
func TestStorageListDropsOldFieldsInsideOptionals(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "b.json"), []byte(`{"id":"b","in":{"x":3,"old":1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	workers := startSource(t, directory, `import std.storage[Row]

type In { x: Int }
type Row {
  id: String
  in: In?
}

server fn all() -> Array[Row] { storage_list(Row("", none), "", "") }
`)
	reply, err := workers.call(t.Context(), "all", nil)
	if want := `[{"id":"b","in":{"x":3}}]`; err != nil || string(reply.Result) != want {
		t.Errorf("listing returned %s, %v, want %s", reply.Result, err, want)
	}
}

func startSource(t *testing.T, directory, server string) *requestWorkers {
	t.Helper()
	vm := startEngine()
	defer vm.close()
	app, err := prepareSources(vm, appSources{serverMemory: true, browser: "fn mount() -> Bool { true }\n", server: server})
	if err != nil {
		t.Fatal(err)
	}
	workers, err := startRequestWorkers(&storage{directory: directory}, app.image, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(workers.close)
	return workers
}
