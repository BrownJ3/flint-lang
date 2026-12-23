package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type storage struct {
	directory string
	db        *sqliteRuntime
	// table names the records an operation is about. An app with one type of record doesn't name it.
	table string
}

const defaultTable = "records"

// of returns the storage for records that an app named with as. Files for them have their own folder.
func (s storage) of(table string) storage {
	if table != "" {
		s.table = table
		s.directory = filepath.Join(s.directory, table)
	}
	return s
}

// keptRecords lists the tables and folders an app's imports need.
func keptRecords(image json.RawMessage) (tables, folders []string, err error) {
	var program struct{ Imports []wasmImport }
	if err := json.Unmarshal(image, &program); err != nil {
		return nil, nil, err
	}
	for _, binding := range program.Imports {
		switch binding.operation() {
		case "sqlite_save":
			tables = append(tables, cmp.Or(binding.Table, defaultTable))
		case "storage_write":
			if binding.Table != "" {
				folders = append(folders, binding.Table)
			}
		}
	}
	return tables, folders, nil
}

var recordKey = regexp.MustCompile(`^[a-zA-Z0-9-]{1,100}$`)

func (s storage) operate(ctx context.Context, operation string, args []json.RawMessage) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch operation {
	case "new_id":
		var bytes [16]byte
		if _, err := rand.Read(bytes[:]); err != nil {
			return nil, err
		}
		return hex.EncodeToString(bytes[:]), nil
	case "utc_now":
		return time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z"), nil
	case "sqlite_exists", "sqlite_save", "sqlite_query", "sqlite_query_params", "sqlite_get", "sqlite_find", "sqlite_update",
		"sqlite_delete", "sqlite_begin", "sqlite_commit", "sqlite_rollback":
		if s.db == nil {
			return nil, errors.New("SQLite is unavailable")
		}
		return s.db.call(ctx, cmp.Or(s.table, defaultTable), operation, args)
	case "storage_exists":
		var key string
		if len(args) != 1 || json.Unmarshal(args[0], &key) != nil || !recordKey.MatchString(key) {
			return false, nil
		}
		info, err := os.Lstat(filepath.Join(s.directory, key+".json"))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return nil, err
		}
		return info.Mode().IsRegular(), nil

	case "storage_write":
		var key string
		if len(args) != 2 || json.Unmarshal(args[0], &key) != nil || !recordKey.MatchString(key) {
			return false, nil
		}
		if err := s.write(key, args[1]); err != nil {
			log.Printf("could not save %s.json: %s", key, oneLine(err))
			return false, nil
		}
		return true, nil
	case "storage_delete":
		var key string
		if len(args) != 1 || json.Unmarshal(args[0], &key) != nil || !recordKey.MatchString(key) {
			return false, nil
		}
		path := filepath.Join(s.directory, key+".json")
		info, err := os.Lstat(path)
		if err == nil && !info.Mode().IsRegular() {
			return false, nil
		}
		if err == nil {
			err = os.Remove(path)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("could not delete %s.json: %s", key, oneLine(err))
		}
		return err == nil, nil
	case "storage_list":
		if len(args) != 3 {
			return nil, errors.New("storage_list needs three arguments")
		}
		var defaults any
		var sortField, legacyField string
		if err := json.Unmarshal(args[0], &defaults); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(args[1], &sortField); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(args[2], &legacyField); err != nil {
			return nil, err
		}
		return s.list(ctx, defaults, sortField, legacyField)
	default:
		return nil, errors.New("unknown storage operation")
	}
}

func (s storage) write(key string, record []byte) error {
	file, err := os.CreateTemp(s.directory, ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(record)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(s.directory, key+".json"))
}

func (s storage) list(ctx context.Context, defaults any, sortField, legacyField string) ([]any, error) {
	files, err := os.ReadDir(s.directory)
	if err != nil {
		return nil, err
	}
	entries, budget := make([]any, 0, len(files)), budgetFrom(ctx)
	for _, file := range files {
		key, suffix := strings.CutSuffix(file.Name(), ".json")
		if !suffix || !file.Type().IsRegular() || !recordKey.MatchString(key) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, err := os.ReadFile(filepath.Join(s.directory, file.Name()))
		if errors.Is(err, os.ErrNotExist) {
			// Another call deleted it after this list began.
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := budget.add(len(data)); err != nil {
			return nil, err
		}
		var value any
		if err := json.Unmarshal(data, &value); err != nil {
			return nil, fmt.Errorf("%s is damaged: %w", file.Name(), err)
		}
		if entry, ok := value.(map[string]any); ok && legacyField != "" {
			_, current := entry[sortField]
			if old, exists := entry[legacyField]; !current && exists {
				entry[sortField] = old
			}
		}
		entries = append(entries, fillDefaults(defaults, value))
	}
	if sortField != "" {
		sort.SliceStable(entries, func(i, j int) bool {
			return fieldString(entries[i], sortField) > fieldString(entries[j], sortField)
		})
	}
	return entries, nil
}

func fieldString(value any, field string) string {
	record, _ := value.(map[string]any)
	text, _ := record[field].(string)
	return text
}

func fillDefaults(defaults, value any) any {
	template, isTemplate := defaults.(map[string]any)
	record, isRecord := value.(map[string]any)
	if !isTemplate || !isRecord {
		return value
	}
	filled := make(map[string]any, len(template))
	for key, fallback := range template {
		if actual, ok := record[key]; ok {
			filled[key] = fillDefaults(fallback, actual)
		} else {
			filled[key] = fallback
		}
	}
	return filled
}

// readBudget counts what a call reads from storage against the memory all calls share, until the records
// are inside the call and counted there. A record takes about eight times its text while it is read.
type readBudget struct {
	pool             *requestWorkers
	visitor          *visitor
	pending, charged int64
}

const (
	readCost     = 8
	maxReadBytes = 32 << 20
)

type readBudgetKey struct{}

var errReadSize = errors.New("this read returns more than 32 MB of records. Ask for fewer, such as with LIMIT in the SQL")

// budgetFrom returns nothing when Flint itself is reading, such as while it starts. That has no limit.
func budgetFrom(ctx context.Context) *readBudget {
	budget, _ := ctx.Value(readBudgetKey{}).(*readBudget)
	return budget
}

func (budget *readBudget) add(size int) error {
	if budget == nil {
		return nil
	}
	// Small reads never touch the shared count.
	if budget.pending += readCost * int64(size+32); budget.pending < 256<<10 {
		return nil
	}
	if budget.charged+budget.pending > readCost*maxReadBytes {
		return errReadSize
	}
	if err := budget.charge(budget.pending); err != nil {
		return err
	}
	budget.pending = 0
	return nil
}

func (budget *readBudget) charge(size int64) error {
	memory := &budget.pool.memory
	if !budget.visitor.charge(size, memory.most()) {
		return errServerMemory
	}
	if !memory.charge(size) {
		budget.visitor.give(size)
		return errServerMemory
	}
	budget.charged += size
	return nil
}

func (budget *readBudget) release() {
	budget.pool.memory.held.Add(-budget.charged)
	budget.visitor.give(budget.charged)
}
