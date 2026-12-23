package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"
)

type sqliteDB struct {
	connection *sqlite3.Conn
	// budget limits what the running call may read.
	budget *readBudget
}

// openSQLite opens an app's database with a table for each type of record it keeps.
func openSQLite(directory string, tables ...string) (*sqliteDB, error) {
	directory, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(directory, "app.sqlite3")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err == nil {
		err = file.Close()
	}
	if err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}

	db, err := connectSQLite(path, sqlite3.OPEN_READWRITE, 5*time.Second)
	if err != nil {
		return nil, err
	}
	if rows, err := db.run("PRAGMA journal_mode = WAL", false); err != nil || len(rows) != 1 || string(rows[0]) != "wal" {
		db.close()
		return nil, fmt.Errorf("could not enable SQLite WAL for %s: %v", path, err)
	}
	// Apps say which files to take in once the database is open. See takeLoose.
	var loose []string
	if len(tables) == 0 {
		tables, loose = []string{defaultTable}, []string{directory}
	}
	if err := db.migrate(tables, loose...); err != nil {
		db.close()
		return nil, fmt.Errorf("initialize %s: %w", path, err)
	}
	return db, nil
}

func connectSQLite(path string, mode sqlite3.OpenFlag, wait time.Duration) (*sqliteDB, error) {
	connection, err := sqlite3.OpenFlags(path, mode|sqlite3.OPEN_NOFOLLOW)
	if err != nil {
		return nil, fmt.Errorf("SQLite: %w", err)
	}
	if err := connection.BusyTimeout(wait); err != nil {
		connection.Close()
		return nil, fmt.Errorf("SQLite: %w", err)
	}
	return &sqliteDB{connection: connection}, nil
}

type sqliteRuntime struct {
	writer  *sqliteDB
	readers chan *sqliteDB
	write   chan struct{}
}

func openSQLiteRuntime(directory string, count int, tables ...string) (*sqliteRuntime, error) {
	path, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return nil, err
	}
	writer, err := openSQLite(path, tables...)
	if err != nil {
		return nil, err
	}
	// An external writer should fail promptly without occupying the request pool for seconds.
	if err := writer.connection.BusyTimeout(200 * time.Millisecond); err != nil {
		writer.close()
		return nil, err
	}
	db := &sqliteRuntime{writer: writer, readers: make(chan *sqliteDB, count), write: make(chan struct{}, 1)}
	for range count {
		reader, err := connectSQLite(filepath.Join(path, "app.sqlite3"), sqlite3.OPEN_READONLY, 200*time.Millisecond)
		if err != nil {
			db.close()
			return nil, err
		}
		db.readers <- reader
	}
	return db, nil
}

// addTables makes any tables that a new version of the app needs while the database is open.
func (db *sqliteRuntime) addTables(tables []string) error {
	db.write <- struct{}{}
	defer func() { <-db.write }()
	return db.writer.migrate(tables)
}

// takeLoose copies the files that std.storage saved without a name into the records without a name. It
// happens at the first start only. When there are records with names too, the files may be what one of those
// kinds saved before it had a name. Flint can't tell, so it asks. Files in the records folder are the answer.
func (db *sqliteRuntime) takeLoose(directory string, folders []string) error {
	db.write <- struct{}{}
	defer func() { <-db.write }()
	taken, err := db.writer.run("SELECT 1 FROM flint_migrations WHERE name = 'json-v1'", true)
	if err != nil || len(taken) > 0 {
		return err
	}
	// The tables are already made, and one from an earlier version of the app counts as well.
	named, err := db.writer.run("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT IN ('"+defaultTable+"', 'flint_migrations') AND name NOT LIKE 'sqlite\\_%' ESCAPE '\\'", true)
	if err != nil {
		return err
	}
	answers := filepath.Join(directory, defaultTable)
	files, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	asked := false
	for _, file := range files {
		// Flint makes the records folder when it asks, so it keeps asking until every file has been moved.
		asked = asked || file.Name() == defaultTable
		if file.Name() == defaultTable || slices.Contains(folders, file.Name()) || !folderName.MatchString(file.Name()) {
			continue
		}
		// An earlier version of the app may have saved records here.
		if inside, err := os.ReadDir(filepath.Join(directory, file.Name())); err == nil && countRecords(inside) > 0 {
			folders = append(folders, file.Name())
		}
	}
	if len(folders)+len(named) > 0 || asked {
		if count := countRecords(files); count > 0 {
			if err := os.MkdirAll(answers, 0755); err != nil {
				return fmt.Errorf("Flint needs a folder called %s in %s to ask where its record files belong: %w", defaultTable, directory, err)
			}
			choices := ""
			for _, folder := range folders {
				choices += fmt.Sprintf("\n  %s, if they belong to %s", filepath.Join(directory, folder), folder)
			}
			return fmt.Errorf("%s has %s saved by an import std.storage without a name, and Flint can't tell which records they are now. "+
				"No records were changed. Move the files, then restart Flint. Move them to:%s\n  %s, if they belong to the std.sqlite without a name\n  a folder outside the data folder, if they belong to anything else. Flint can't copy files into a std.sqlite with a name",
				directory, plural(count, "record file"), choices, answers)
		}
	}
	return db.writer.migrate([]string{defaultTable}, directory, answers)
}

func (db *sqliteRuntime) close() {
	for len(db.readers) > 0 {
		(<-db.readers).close()
	}
	db.writer.close()
}

// saveGroup is what one call has open between sqlite_begin and sqlite_commit. It holds the only writer.
type saveGroup struct{ failed bool }

var errUnfinishedGroup = errors.New("the call ended without sqlite_commit or sqlite_rollback, so nothing it saved after sqlite_begin was kept")

func (db *sqliteRuntime) call(ctx context.Context, table, operation string, args []json.RawMessage) (any, error) {
	call, _ := ctx.Value(callContextKey{}).(*serverCall)
	if call != nil && call.group != nil {
		return db.inGroup(ctx, call, table, operation, args)
	}
	switch operation {
	case "sqlite_commit", "sqlite_rollback":
		return nil, fmt.Errorf("%s needs sqlite_begin first", operation)
	case "sqlite_begin", "sqlite_save", "sqlite_update", "sqlite_delete":
		select {
		case db.write <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if operation == "sqlite_begin" && call != nil {
			_, err := db.writer.within(ctx, func() (any, error) { return db.writer.run("BEGIN IMMEDIATE", false) })
			if err != nil {
				<-db.write
				return nil, err
			}
			call.group = &saveGroup{}
			return true, nil
		}
		defer func() { <-db.write }()
		return db.writer.within(ctx, func() (any, error) { return db.writer.call(table, operation, args) })
	}
	if guest := visitorFrom(ctx); guest != nil {
		// Slow reads can't be paused, so one visitor gets at most half of the connections.
		select {
		case guest.readers <- struct{}{}:
			defer func() { <-guest.readers }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	select {
	case reader := <-db.readers:
		defer func() { db.readers <- reader }()
		return reader.within(ctx, func() (any, error) { return reader.call(table, operation, args) })
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// inGroup runs an operation on the writer that this call holds, so its reads see its own saves.
func (db *sqliteRuntime) inGroup(ctx context.Context, call *serverCall, table, operation string, args []json.RawMessage) (any, error) {
	switch operation {
	case "sqlite_begin":
		return nil, errors.New("sqlite_begin was called again before sqlite_commit or sqlite_rollback")
	case "sqlite_rollback":
		db.endGroup(call, false)
		return true, nil
	case "sqlite_commit":
		return db.endGroup(call, true), nil
	}
	// SQLite can end the group by itself, such as when the disk is full. Anything saved after that would be
	// kept alone, so a group that has failed saves nothing more.
	writes := operation == "sqlite_save" || operation == "sqlite_update" || operation == "sqlite_delete"
	ended := db.writer.connection.GetAutocommit()
	if ended {
		call.group.failed = true
	}
	if call.group.failed && writes {
		return false, nil
	}
	if ended {
		return nil, errors.New("SQLite ended this group of saves after an error, so nothing in it can be read or kept")
	}
	value, err := db.writer.within(ctx, func() (any, error) { return db.writer.call(table, operation, args) })
	if saved, _ := value.(bool); err != nil || ((operation == "sqlite_save" || operation == "sqlite_update") && !saved) {
		call.group.failed = true
	}
	return value, err
}

// endGroup keeps every save in the group or none of them, and says whether it kept them. SQLite can end a
// transaction by itself, such as when the disk is full.
func (db *sqliteRuntime) endGroup(call *serverCall, keep bool) bool {
	failed := call.group.failed
	call.group = nil
	defer func() { <-db.write }()
	if keep && !failed && !db.writer.connection.GetAutocommit() {
		_, err := db.writer.run("COMMIT", false)
		if err == nil {
			return true
		}
		log.Printf("could not finish a group of saves: %s", oneLine(err))
	}
	if !db.writer.connection.GetAutocommit() {
		if _, err := db.writer.run("ROLLBACK", false); err != nil {
			log.Printf("could not undo a group of saves: %s", oneLine(err))
		}
	}
	return false
}

// within stops SQLite at the call's deadline. A save that is stopped changes nothing.
func (db *sqliteDB) within(ctx context.Context, work func() (any, error)) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	before := db.connection.SetInterrupt(ctx)
	db.budget = budgetFrom(ctx)
	defer func() {
		db.budget = nil
		db.connection.SetInterrupt(before)
	}()
	value, err := work()
	if err != nil && errors.Is(err, sqlite3.INTERRUPT) && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return value, err
}

func (db *sqliteDB) close() {
	db.connection.Close()
}

// onlySelect stops a query from doing anything but reading.
func onlySelect(action sqlite3.AuthorizerActionCode, _, _, _, _ string) sqlite3.AuthorizerReturnCode {
	switch action {
	case sqlite3.AUTH_SELECT, sqlite3.AUTH_READ, sqlite3.AUTH_FUNCTION, sqlite3.AUTH_RECURSIVE:
		return sqlite3.AUTH_OK
	default:
		return sqlite3.AUTH_DENY
	}
}

// The selected column contains the JSON representation of the imported Flint type.
func (db *sqliteDB) run(sql string, readOnly bool, params ...string) ([]json.RawMessage, error) {
	if strings.IndexByte(sql, 0) >= 0 {
		return nil, errors.New("SQLite statement contains a zero byte")
	}
	if readOnly {
		if err := db.connection.SetAuthorizer(onlySelect); err != nil {
			return nil, fmt.Errorf("SQLite: %w", err)
		}
		defer db.connection.SetAuthorizer(nil)
	}
	stmt, tail, err := db.connection.Prepare(sql)
	if err != nil {
		return nil, fmt.Errorf("SQLite: %w", err)
	}
	defer stmt.Close()
	if stmt == nil || strings.TrimSpace(tail) != "" {
		return nil, errors.New("SQLite needs one statement")
	}
	if readOnly && (!stmt.ReadOnly() || stmt.ColumnCount() != 1) {
		return nil, errors.New("sqlite_query needs a read-only statement returning one column")
	}
	if stmt.BindCount() != len(params) {
		return nil, errors.New("SQLite parameter count does not match")
	}
	for index, param := range params {
		if err := stmt.BindText(index+1, param); err != nil {
			return nil, fmt.Errorf("SQLite: %w", err)
		}
	}

	rows := make([]json.RawMessage, 0)
	for stmt.Step() {
		// SQLite owns the text and reuses it for the next row.
		row := stmt.ColumnRawText(0)
		if err := db.budget.add(len(row)); err != nil {
			return nil, err
		}
		rows = append(rows, append([]byte{}, row...))
	}
	if err := stmt.Err(); err != nil {
		return nil, fmt.Errorf("SQLite: %w", err)
	}
	return rows, nil
}

// migrate makes the tables an app needs. No names means the one table of an app that doesn't name its records.
// With any loose folders, it also takes in the files that std.storage saved in them without a name, once.
func (db *sqliteDB) migrate(tables []string, loose ...string) error {
	if _, err := db.run("BEGIN IMMEDIATE", false); err != nil {
		return err
	}
	defer db.run("ROLLBACK", false)

	if _, err := db.run("CREATE TABLE IF NOT EXISTS flint_migrations (name TEXT PRIMARY KEY)", false); err != nil {
		return err
	}
	for _, table := range tables {
		if _, err := db.run("CREATE TABLE IF NOT EXISTS "+quoteName(table)+" (id TEXT PRIMARY KEY, record TEXT NOT NULL)", false); err != nil {
			return err
		}
	}
	if len(loose) > 0 {
		migrations, err := db.run("SELECT 1 FROM flint_migrations WHERE name = 'json-v1'", true)
		if err != nil {
			return err
		}
		if len(migrations) == 0 {
			for _, folder := range loose {
				if err := db.importJSON(folder); err != nil {
					return err
				}
			}
			if _, err := db.run("INSERT INTO flint_migrations VALUES ('json-v1')", false); err != nil {
				return err
			}
		}
	}
	_, err := db.run("COMMIT", false)
	return err
}

func quoteName(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func (db *sqliteDB) importJSON(directory string) error {
	files, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, file := range files {
		key, suffix := strings.CutSuffix(file.Name(), ".json")
		if !suffix || !file.Type().IsRegular() || !recordKey.MatchString(key) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(directory, file.Name()))
		if err != nil {
			return err
		}
		var record map[string]json.RawMessage
		if err := json.Unmarshal(data, &record); err != nil || record == nil {
			return fmt.Errorf("cannot migrate %s: expected a JSON record", filepath.Join(directory, file.Name()))
		}
		if _, err := db.run("INSERT INTO records VALUES (?, ?) ON CONFLICT(id) DO NOTHING", false, key, string(data)); err != nil {
			return fmt.Errorf("import %s: %w", file.Name(), err)
		}
	}
	return nil
}

func (db *sqliteDB) call(table, operation string, args []json.RawMessage) (any, error) {
	table = quoteName(table)
	var first string
	expected := 1
	switch operation {
	case "sqlite_save", "sqlite_query_params":
		expected = 2
	case "sqlite_update":
		expected = 4
	}
	if len(args) != expected || json.Unmarshal(args[0], &first) != nil {
		return nil, fmt.Errorf("invalid arguments to %s", operation)
	}
	switch operation {
	case "sqlite_query":
		return db.run(first, true)
	case "sqlite_query_params":
		var values []string
		if err := json.Unmarshal(args[1], &values); err != nil || values == nil {
			return nil, errors.New("sqlite_query_params requires an array of text parameters")
		}
		return db.run(first, true, values...)
	}
	if !recordKey.MatchString(first) {
		switch operation {
		case "sqlite_get":
			return []json.RawMessage{}, nil
		case "sqlite_find":
			return nil, nil
		}
		return false, nil
	}
	if operation == "sqlite_get" {
		return db.run("SELECT record FROM "+table+" WHERE id = ?", true, first)
	}
	if operation == "sqlite_find" {
		rows, err := db.run("SELECT record FROM "+table+" WHERE id = ?", true, first)
		if err != nil || len(rows) == 0 {
			return nil, err
		}
		var record any
		err = json.Unmarshal(rows[0], &record)
		return record, err
	}
	if operation == "sqlite_update" {
		var field, version string
		if json.Unmarshal(args[1], &field) != nil || json.Unmarshal(args[2], &version) != nil || field == "" {
			return nil, errors.New("sqlite_update needs a version field and its expected string value")
		}
		path := "$." + field
		rows, err := db.run(`UPDATE `+table+` SET record = ? WHERE id = ?
			AND json_extract(record, ?) = ? AND json_extract(?, ?) <> ? RETURNING 1`,
			false, string(args[3]), first, path, version, string(args[3]), path, version)
		return len(rows) != 0, err
	}
	if operation == "sqlite_delete" {
		rows, err := db.run("DELETE FROM "+table+" WHERE id = ? RETURNING 1", false, first)
		return len(rows) != 0, err
	}
	if operation == "sqlite_exists" {
		rows, err := db.run("SELECT 1 FROM "+table+" WHERE id = ?", true, first)
		return len(rows) != 0, err
	}
	_, err := db.run("INSERT INTO "+table+" VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET record = excluded.record", false, first, string(args[1]))
	if errors.Is(err, sqlite3.INTERRUPT) {
		return nil, err
	}
	if err != nil {
		log.Printf("could not save %s: %s", first, oneLine(err))
	}
	return err == nil, nil
}
