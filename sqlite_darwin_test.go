package main

import (
	"encoding/json"
	"os"
	"path/filepath"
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
	if saved, err := db.call("sqlite_save", []json.RawMessage{[]byte(`"a"`), []byte(edited)}); err != nil || saved != true {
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
	rows, err := db.call("sqlite_query_params", []json.RawMessage{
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

	if _, err := db.call("sqlite_query_params", []json.RawMessage{[]byte(`"` + sql + `"`), []byte(`["missing second value"]`)}); err == nil {
		t.Fatal("query accepted too few parameters")
	}
}
