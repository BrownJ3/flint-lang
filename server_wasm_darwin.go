package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

type wasmParam struct {
	Type  string
	Token struct{ Value string }
}

type wasmSignature struct {
	Params []wasmParam
	Result string
}

type wasmImport struct {
	wasmSignature
	Module, Name, Kind, Field, CaseName string
	Cases                               []string
	Token                               struct {
		Line, Column int
		Value        string
	}
}

type serverImage struct {
	Bytes       []byte
	Signatures  map[string]wasmSignature
	Arrays      map[string]string
	RecordTypes map[string][]wasmParam
	ChoiceTypes map[string]map[string]wasmParam
	Imports     []wasmImport
	Literals    []string
}

type rpcReply struct {
	Status int
	Result json.RawMessage
	Typed  bool
}

type serverCall struct {
	pool    *requestWorkers
	handles []any
	strings map[string]uint64
}

type callContextKey struct{}

type boundaryError struct {
	path string
	want string
}

func (err boundaryError) Error() string {
	return "Expected " + err.want + " at " + err.path + "."
}

func (err boundaryError) response() rpcReply {
	field := err.path[strings.LastIndexByte(err.path, '.')+1:]
	result, _ := json.Marshal(map[string]string{"field": field, "message": err.Error()})
	return rpcReply{Status: 422, Result: result}
}

func abiType(name string) api.ValueType {
	if name == "Float" {
		return api.ValueTypeF64
	}
	return api.ValueTypeI32
}

func (pool *requestWorkers) link(ctx context.Context) error {
	builders := map[string]wazero.HostModuleBuilder{}
	for _, binding := range pool.program.Imports {
		if binding.Kind == "external" && !serverStorageBinding(binding.Name) {
			return &buildDiagnostic{
				File: "server.fl", Line: binding.Token.Line, Column: binding.Token.Column,
				EndColumn: binding.Token.Column + len(binding.Token.Value), Severity: "error",
				Message: fmt.Sprintf("Missing host binding %s.", binding.Name),
				Hint:    "Use a binding provided by the Flint server runtime or remove the extern declaration.",
			}
		}
		builder := builders[binding.Module]
		if builder == nil {
			builder = pool.runtime.NewHostModuleBuilder(binding.Module)
			builders[binding.Module] = builder
		}
		params := make([]api.ValueType, len(binding.Params))
		for i, param := range binding.Params {
			params[i] = abiType(param.Type)
		}
		builder.NewFunctionBuilder().WithGoFunction(api.GoFunc(func(ctx context.Context, stack []uint64) {
			call := ctx.Value(callContextKey{}).(*serverCall)
			stack[0] = call.host(ctx, binding, stack)
		}), params, []api.ValueType{abiType(binding.Result)}).Export(binding.Name)
	}
	for _, builder := range builders {
		if _, err := builder.Instantiate(ctx); err != nil {
			return err
		}
	}
	var err error
	pool.wasm, err = pool.runtime.CompileModule(ctx, pool.program.Bytes)
	return err
}

func serverStorageBinding(name string) bool {
	switch name {
	case "new_id", "utc_now", "storage_exists", "storage_write", "storage_list",
		"sqlite_exists", "sqlite_save", "sqlite_query", "sqlite_query_params", "sqlite_params", "sqlite_bind", "sqlite_get", "sqlite_update":
		return true
	default:
		return false
	}
}

func (pool *requestWorkers) invoke(ctx context.Context, name string, args []json.RawMessage) (rpcReply, error) {
	signature := pool.program.Signatures[name]
	if len(args) != len(signature.Params) {
		return boundaryError{name + " arguments", strconv.Itoa(len(signature.Params)) + " arguments"}.response(), nil
	}
	call := &serverCall{pool: pool, strings: make(map[string]uint64)}
	inputs := make([]uint64, len(args))
	for i, param := range signature.Params {
		var value any
		if err := json.Unmarshal(args[i], &value); err != nil {
			return boundaryError{param.Token.Value, param.Type}.response(), nil
		}
		checked, err := pool.program.validate(param.Type, value, param.Token.Value)
		if err != nil {
			return err.response(), nil
		}
		inputs[i] = call.encode(param.Type, checked)
	}

	ctx = context.WithValue(ctx, callContextKey{}, call)
	instance, err := pool.runtime.InstantiateModule(ctx, pool.wasm, wazero.NewModuleConfig().WithName(""))
	if err != nil {
		return rpcReply{}, err
	}
	defer instance.Close(ctx)
	result, err := instance.ExportedFunction(name).Call(ctx, inputs...)
	if err != nil {
		if ctx.Err() != nil {
			return rpcReply{}, ctx.Err()
		}
		return rpcReply{}, err
	}
	data := call.decode(signature.Result, result[0])
	status := 200
	if record, ok := data.(map[string]any); ok && record["status"] != nil {
		value, ok := numeric(record["status"])
		if !ok || value != math.Trunc(value) || value < 200 || value > 599 || value == 204 || value == 205 || value == 304 {
			return rpcReply{}, errors.New("Flint RPC must return a status that allows a JSON response")
		}
		status = int(value)
	}
	body, err := json.Marshal(data)
	return rpcReply{Status: status, Result: body, Typed: true}, err
}

func numeric(value any) (float64, bool) {
	switch value := value.(type) {
	case float64:
		return value, true
	case int32:
		return float64(value), true
	default:
		return 0, false
	}
}

func (image *serverImage) validate(kind string, value any, path string) (any, *boundaryError) {
	switch kind {
	case "Int":
		if number, ok := numeric(value); ok && number == math.Trunc(number) && number >= math.MinInt32 && number <= math.MaxInt32 {
			return int32(number), nil
		}
	case "Float":
		if number, ok := numeric(value); ok && !math.IsInf(number, 0) && !math.IsNaN(number) {
			return number, nil
		}
	case "String":
		if _, ok := value.(string); ok {
			return value, nil
		}
	case "Bool":
		if _, ok := value.(bool); ok {
			return value, nil
		}
	default:
		if element, exists := image.Arrays[kind]; exists {
			if entries, ok := value.([]any); ok {
				for i, entry := range entries {
					checked, err := image.validate(element, entry, path+"["+strconv.Itoa(i)+"]")
					if err != nil {
						return nil, err
					}
					entries[i] = checked
				}
				return entries, nil
			}
		}
		record, ok := value.(map[string]any)
		if fields, exists := image.RecordTypes[kind]; exists && ok && len(record) == len(fields) {
			for _, field := range fields {
				name := field.Token.Value
				checked, err := image.validate(field.Type, record[name], path+"."+name)
				if err != nil {
					return nil, err
				}
				record[name] = checked
			}
			return record, nil
		}
		if variants, exists := image.ChoiceTypes[kind]; exists && ok && len(record) == 2 {
			tag, _ := record["case"].(string)
			field, exists := variants[tag]
			if !exists {
				return nil, &boundaryError{path + ".case", "a case of " + kind}
			}
			checked, err := image.validate(field.Type, record["value"], path+".value")
			if err != nil {
				return nil, err
			}
			record["value"] = checked
			return record, nil
		}
	}
	return nil, &boundaryError{path, kind}
}

func (call *serverCall) encode(kind string, value any) uint64 {
	switch kind {
	case "Int":
		return api.EncodeI32(value.(int32))
	case "Float":
		return api.EncodeF64(value.(float64))
	case "Bool":
		if value.(bool) {
			return 1
		}
		return 0
	case "String":
		text := value.(string)
		if handle, ok := call.strings[text]; ok {
			return handle
		}
		call.strings[text] = uint64(len(call.handles) + 1)
	}
	call.handles = append(call.handles, value)
	return uint64(len(call.handles))
}

func (call *serverCall) decode(kind string, value uint64) any {
	switch kind {
	case "Int":
		return api.DecodeI32(value)
	case "Float":
		return api.DecodeF64(value)
	case "Bool":
		return value != 0
	default:
		return call.handles[uint32(value)-1]
	}
}

func (call *serverCall) host(ctx context.Context, binding wasmImport, stack []uint64) uint64 {
	arg := func(i int) any { return call.decode(binding.Params[i].Type, stack[i]) }
	var result any
	switch binding.Kind {
	case "literal":
		result = call.pool.program.Literals[stack[0]]
	case "int_text":
		result = strconv.FormatInt(int64(arg(0).(int32)), 10)
	case "concat":
		result = arg(0).(string) + arg(1).(string)
	case "array_count":
		result = int32(len(arg(0).([]any)))
	case "array_at":
		entries, index := arg(0).([]any), arg(1).(int32)
		if index < 0 || int(index) >= len(entries) {
			panic("Flint array index is out of bounds")
		}
		result = entries[index]
	case "trim":
		result = strings.TrimFunc(arg(0).(string), func(r rune) bool {
			return (r != '\u0085' && unicode.IsSpace(r)) || r == '\ufeff'
		})
	case "length":
		result = int32(utf8.RuneCountInString(arg(0).(string)))
	case "new":
		record := make(map[string]any, len(binding.Params))
		for i, param := range binding.Params {
			record[param.Token.Value] = arg(i)
		}
		result = record
	case "choice_new":
		result = map[string]any{"case": binding.CaseName, "value": arg(0)}
	case "choice_tag":
		result = int32(slices.Index(binding.Cases, arg(0).(map[string]any)["case"].(string)))
	case "choice_payload":
		choice := arg(0).(map[string]any)
		if choice["case"] != binding.CaseName {
			panic("Unexpected Flint choice case")
		}
		result = choice["value"]
	case "get":
		result = arg(0).(map[string]any)[binding.Field]
	case "external":
		switch binding.Name {
		case "sqlite_params":
			return call.encode(binding.Result, []any{arg(0)})
		case "sqlite_bind":
			return call.encode(binding.Result, append(slices.Clone(arg(0).([]any)), arg(1)))
		}
		raw := make([]json.RawMessage, len(binding.Params))
		for i := range raw {
			var err error
			raw[i], err = json.Marshal(arg(i))
			if err != nil {
				panic(err)
			}
		}
		result = call.external(ctx, binding, raw)
	default:
		panic("Unknown Flint import " + binding.Name)
	}
	return call.encode(binding.Result, result)
}

func (call *serverCall) external(ctx context.Context, binding wasmImport, args []json.RawMessage) any {
	var value any
	var err error
	if binding.Name == "new_id" || binding.Name == "utc_now" {
		value, err = call.pool.backend.operate(ctx, binding.Name, args)
	} else {
		value, err = call.pool.storageIO(ctx, binding.Name, args)
	}
	if err != nil {
		panic(err)
	}
	if rows, ok := value.([]json.RawMessage); ok {
		entries := make([]any, len(rows))
		for i, row := range rows {
			if err := json.Unmarshal(row, &entries[i]); err != nil {
				panic(err)
			}
		}
		value = entries
	}
	checked, invalid := call.pool.program.validate(binding.Result, value, binding.Name+" result")
	if invalid != nil {
		panic(invalid)
	}
	return checked
}
