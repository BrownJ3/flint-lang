package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSQLiteMigrationRetriesWithoutLosingEdits(t *testing.T) {
	directory := t.TempDir()
	writeLegacy := func(key, record string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(directory, key+".json"), []byte(record), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const original = `{"title":"Original"}`
	writeLegacy("a", original)
	writeLegacy("b", `{"title":`)
	if db, err := openSQLite(directory); err == nil {
		db.close()
		t.Fatal("migration accepted malformed JSON")
	}

	// A failed migration must leave no partial records behind.
	const repaired = `{"title":"Repaired before retry"}`
	writeLegacy("a", repaired)
	writeLegacy("b", `{"title":"Another record"}`)
	queryRecords := func(db *sqliteDB) []json.RawMessage {
		t.Helper()
		rows, err := db.run("SELECT record FROM records ORDER BY id", true)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	db, err := openSQLite(directory)
	if err != nil {
		t.Fatal(err)
	}
	rows := queryRecords(db)
	if len(rows) != 2 || string(rows[0]) != repaired {
		db.close()
		t.Fatalf("retry loaded %s", rows)
	}
	const edited = `{"title":"Updated with SQLite"}`
	if saved, err := db.call("records", "sqlite_save", []json.RawMessage{[]byte(`"a"`), []byte(edited)}); err != nil || saved != true {
		db.close()
		t.Fatalf("save returned %v, %v", saved, err)
	}
	if _, err := db.run("DELETE FROM records", true); err == nil {
		db.close()
		t.Fatal("sqlite_query accepted a write")
	}
	db.close()

	db, err = openSQLite(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	rows = queryRecords(db)
	if len(rows) != 2 || string(rows[0]) != edited {
		t.Fatalf("restart loaded %s", rows)
	}
	legacy, err := os.ReadFile(filepath.Join(directory, "a.json"))
	if err != nil || string(legacy) != repaired {
		t.Fatalf("legacy file now contains %s, %v", legacy, err)
	}
}

func TestSQLiteQueryBindsTextInOrder(t *testing.T) {
	db, err := openSQLite(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()

	const title = "O'Reilly & 100%_ ready"
	const sql = "SELECT json_object('title', ?1, 'category', ?2)"
	rows, err := db.call("records", "sqlite_query_params", []json.RawMessage{
		[]byte(`"` + sql + `"`),
		[]byte(`["` + title + `","Open"]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	result := rows.([]json.RawMessage)
	const expected = `{"title":"` + title + `","category":"Open"}`
	if len(result) != 1 || string(result[0]) != expected {
		t.Fatalf("bound result = %s, want %s", result, expected)
	}

	if _, err := db.call("records", "sqlite_query_params", []json.RawMessage{[]byte(`"` + sql + `"`), []byte(`["missing second value"]`)}); err == nil {
		t.Fatal("query accepted too few parameters")
	}
}

const shopServer = `import std.sqlite[Person] as people
import std.sqlite[Order] as orders
import std.storage[Note] as notes
import std.storage[Setting]

type Person { name: String }
type Order { person: String
  total: Int }
type Note { text: String
  at: String }
type Setting { value: String }

server fn fill() -> Bool {
  sqlite_begin()
  people_save("1", Person("Ada"))
  orders_save("1", Order("1", 40))
  orders_save("2", Order("1", 2))
  let kept = sqlite_commit()
  kept and notes_write("1", Note("Hello", "1")) and storage_write("1", Setting("dark"))
}
server fn undo() -> Bool {
  sqlite_begin()
  people_save("9", Person("Gone"))
  orders_delete("1")
  sqlite_rollback()
  people_exists("9") or not orders_exists("1")
}
server fn read() -> String {
  let name = value_or(people_find("1"), Person("nobody")).name
  let found = orders_query_params("SELECT o.record FROM orders o JOIN people p ON p.id = json_extract(o.record, '$.person') WHERE json_extract(p.record, '$.name') = ?1 ORDER BY o.id", sqlite_params("Ada"))
  var total = 0
  for order in found { total += order.total }
  let note = array_at(notes_list(Note("", ""), "at", ""), 0)
  let setting = array_at(storage_list(Setting(""), "", ""), 0)
  "#{name} #{total} #{array_count(people_query("SELECT record FROM people"))} #{note.text} #{setting.value}"
}
server fn change() -> Bool { orders_update("2", "person", "1", Order("2", 5)) and not orders_update("2", "person", "1", Order("3", 6)) }
server fn clear() -> Bool { people_delete("1") and orders_exists("1") and notes_delete("1") and storage_exists("1") and not notes_exists("1") }
`

// An app can keep several types of record, each apart from the others, and share one group of saves.
func TestNamedRecordsAreKeptApart(t *testing.T) {
	for name, memory := range map[string]bool{"outside": false, "memory": true} {
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			// Loose files belong to std.storage here, so the database must not take them in.
			if err := os.WriteFile(filepath.Join(directory, "loose.json"), []byte(`{"value":"z"}`), 0600); err != nil {
				t.Fatal(err)
			}
			builder := &appBuilder{directory: directory, count: 2}
			defer builder.close()
			start := func(server string) *runtimeServer {
				t.Helper()
				app, err := builder.build(appSources{memory: memory, serverMemory: memory, server: server, browser: "fn mount() -> Bool { true }\n"})
				if err != nil {
					t.Fatal(err)
				}
				return app
			}
			check := func(app *runtimeServer, call, want string) {
				t.Helper()
				reply, err := app.workers.call(t.Context(), call, raw())
				if err != nil || string(reply.Result) != want {
					t.Fatalf("%s returned %s, %v, want %s", call, reply.Result, err, want)
				}
			}
			app := start(shopServer)
			check(app, "fill", "true")
			check(app, "undo", "false")
			check(app, "read", `"Ada 42 1 Hello dark"`)
			check(app, "change", "true")

			target := filepath.Join(t.TempDir(), "copy")
			if records, err := backup(directory, target); err != nil || records != "3 records in app.sqlite3 and 3 record files" {
				t.Errorf("the backup reported %q, %v", records, err)
			}
			if data, err := os.ReadFile(filepath.Join(target, "notes", "1.json")); err != nil || string(data) != `{"at":"1","text":"Hello"}` && string(data) != `{"text":"Hello","at":"1"}` {
				t.Errorf("the backup has %s, %v", data, err)
			}
			check(app, "clear", "true")
			app.workers.close()

			// A newer version adds a table while the database stays open, as flint dev does.
			app = start("import std.sqlite[Tag] as tags\n" + `type Tag { word: String }
server fn tag() -> Bool { tags_save("1", Tag("new")) and tags_exists("1") }
`)
			defer app.workers.close()
			check(app, "tag", "true")
			rows, err := builder.db.writer.run("SELECT name FROM flint_migrations", false)
			if err != nil || len(rows) != 0 {
				t.Errorf("an app that names its records took in loose files: %s, %v", rows, err)
			}
		})
	}
}

func TestLooseFilesAreNeverGuessedAt(t *testing.T) {
	const database = "import std.sqlite[B]\n"
	const notes = "import std.storage[A] as notes\ntype A { x: String }\n"
	const rest = "type B { x: String }\nserver fn all() -> Int { array_count(sqlite_query(\"SELECT record FROM records\")) }\n"
	const file = `{"x":"note"}`
	var directory string
	start := func(server string) (string, error) {
		t.Helper()
		builder := &appBuilder{directory: directory, count: 1}
		defer builder.close()
		app, err := builder.build(appSources{serverMemory: true, server: server, browser: "fn mount() -> Bool { true }\n"})
		if err != nil {
			return "", err
		}
		defer app.workers.close()
		reply, err := app.workers.call(t.Context(), "all", raw())
		return string(reply.Result), err
	}
	want := func(server, count string) {
		t.Helper()
		if got, err := start(server); err != nil || got != count {
			t.Errorf("found %s, %v, want %s", got, err, count)
		}
	}
	fresh := func(files ...string) {
		t.Helper()
		directory = t.TempDir()
		for _, name := range files {
			if err := os.WriteFile(filepath.Join(directory, name), []byte(file), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Without a named std.storage, the files belong to the records without a name. They are taken in once.
	fresh("one.json")
	want(database+rest, "1")
	want(database+rest, "1")
	want(database+notes+rest, "1")

	// With one, they could be either, so nothing starts until someone has said which.
	for folder, count := range map[string]string{"notes": "0", "records": "1"} {
		fresh("one.json")
		for range 2 {
			if _, err := start(database + notes + rest); err == nil || !strings.Contains(err.Error(), "1 record file") {
				t.Fatalf("unclear files gave %v", err)
			}
		}
		if err := os.MkdirAll(filepath.Join(directory, folder), 0755); err != nil {
			t.Fatal(err)
		}
		moved := filepath.Join(directory, folder, "one.json")
		if err := os.Rename(filepath.Join(directory, "one.json"), moved); err != nil {
			t.Fatal(err)
		}
		want(database+notes+rest, count)
		want(database+rest, count)
		if data, err := os.ReadFile(moved); err != nil || string(data) != file {
			t.Errorf("%s has %s, %v", moved, data, err)
		}
	}

	// Files in the records folder are found whatever else the app imports, along with any not moved yet.
	fresh("one.json", "two.json")
	if _, err := start(database + notes + rest); err == nil {
		t.Fatal("unclear files were accepted")
	}
	if err := os.Rename(filepath.Join(directory, "one.json"), filepath.Join(directory, "records", "one.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := start(database + rest); err == nil {
		t.Fatal("a file that wasn't moved was accepted")
	}
	if err := os.Rename(filepath.Join(directory, "two.json"), filepath.Join(directory, "records", "two.json")); err != nil {
		t.Fatal(err)
	}
	want(database+rest, "2")
	want(database+notes+rest, "2")

	// A folder that an earlier version saved named records in counts too, but not one with other things in it.
	for name, unclear := range map[string]bool{"old.json": true, "photo.png": false} {
		fresh("one.json")
		if err := os.Mkdir(filepath.Join(directory, "earlier"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "earlier", name), []byte(file), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := start(database + rest); (err != nil) != unclear || !unclear && got != "1" {
			t.Errorf("beside a folder with %s, the start gave %s, %v", name, got, err)
		}
	}

	// A named table makes them just as unclear, even when only an earlier version of the app had it.
	const people = "import std.sqlite[C] as people\ntype C { x: String }\n"
	fresh("one.json")
	want(people+"server fn all() -> Int { array_count(people_query(\"SELECT record FROM people\")) }\n", "0")
	for _, server := range []string{database + people + rest, database + rest} {
		if _, err := start(server); err == nil || !strings.Contains(err.Error(), "1 record file") {
			t.Fatalf("files beside a named table gave %v", err)
		}
	}

	// Files that turn up after the first start are never mixed in.
	fresh()
	want(database+notes+rest, "0")
	if err := os.WriteFile(filepath.Join(directory, "late.json"), []byte(file), 0600); err != nil {
		t.Fatal(err)
	}
	want(database+notes+rest, "0")
	want(database+rest, "0")
}
