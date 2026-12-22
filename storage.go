package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	case "sqlite_exists", "sqlite_save", "sqlite_query", "sqlite_query_params", "sqlite_get", "sqlite_find", "sqlite_update":
		if s.db == nil {
			return nil, errors.New("SQLite is unavailable")
		}
		return s.db.call(ctx, operation, args)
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
			fmt.Fprintln(os.Stderr, err)
			return false, nil
		}
		return true, nil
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
		return s.list(defaults, sortField, legacyField)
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

func (s storage) list(defaults any, sortField, legacyField string) ([]any, error) {
	files, err := os.ReadDir(s.directory)
	if err != nil {
		return nil, err
	}
	entries := make([]any, 0, len(files))
	for _, file := range files {
		key, suffix := strings.CutSuffix(file.Name(), ".json")
		if !suffix || !file.Type().IsRegular() || !recordKey.MatchString(key) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.directory, file.Name()))
		if err != nil {
			return nil, err
		}
		var value any
		if err := json.Unmarshal(data, &value); err != nil {
			return nil, err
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
