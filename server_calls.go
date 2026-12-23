package main

import (
	"context"
	crand "crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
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
	// Operation is the library's own name for a function that is named after a record.
	Operation string
	// Table is the name an app gave these records with import std.sqlite[Record] as name.
	Table string
	Cases []string
	Token struct {
		Line, Column int
		Value        string
	}
}

// wasmLayout places a record or choice in WebAssembly memory. A choice starts with its case number.
type wasmLayout struct {
	Choice bool
	Size   uint64
	// Row is the size of each item when lists hold these records side by side, or 0.
	Row    int
	Fields []struct {
		Name, Type string
		Offset     uint32
	}
}

type serverImage struct {
	Bytes       []byte
	Signatures  map[string]wasmSignature
	Arrays      map[string]string
	RecordTypes map[string][]wasmParam
	ChoiceTypes map[string]map[string]wasmParam
	Layouts     map[string]wasmLayout
	Imports     []wasmImport
	Literals    []string
	// Lines says where each of the app's own functions starts in server.fl.
	Lines map[string]int
}

type rpcReply struct {
	Status int
	Result json.RawMessage
	Typed  bool
}

type serverCall struct {
	pool    *requestWorkers
	module  api.Module
	handles []any
	strings map[string]uint64
	grown   map[*any]int
	// text and stack are what this call holds outside WebAssembly memory, and charged is the part
	// counted against the server.
	text, stack, charged int64
	// handled counts bytes of text since the last look at the deadline.
	handled int
	// function is what this call runs, for measureStack.
	function api.Function
	// tickets are the requests that together blocks in this call have started.
	tickets []serviceTicket
	// tails holds the buffer that each long joined string starts, up to the newest string in it.
	tails map[*byte][]byte
	// turn is when this call last got an execution slot, and long says it holds a place in pool.long.
	turn time.Time
	long bool
	// group is set between sqlite_begin and sqlite_commit.
	group   *saveGroup
	visitor *visitor
}

// callFailure is an expected failure while copying values. It ends the call with an ordinary error.
type callFailure struct{ error }

func (failure callFailure) Unwrap() error { return failure.error }

var (
	errCallMemory   = errors.New("This call needs more memory than the 256 MB limit")
	errArrayIndex   = errors.New("Flint array index is out of bounds")
	errCallText     = errors.New("This call holds more than the 256 MB limit for nested calls and data outside its memory")
	errServerMemory = errors.New("the calls running now need more memory than the server allows")
	// The call never started, so it's safe to try again.
	errNoStartMemory = fmt.Errorf("a call could not start: %w", errServerMemory)
	errValueSize     = errors.New("a Flint value is too large to send or store")
	errOverflow      = errors.New("a whole number went past the largest or smallest Int, 2,147,483,647 or -2,147,483,648")
	errNotFinite     = errors.New("a Float that is infinite or not a number can't be sent or stored")
	errGroupWaits    = errors.New("call sqlite_commit or sqlite_rollback before waiting for a service, because other saves wait for this one")
)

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
	if isWide(name) {
		return api.ValueTypeF64
	}
	return api.ValueTypeI32
}

func (pool *requestWorkers) link(ctx context.Context, runtime wazero.Runtime) (wazero.CompiledModule, error) {
	builders := map[string]wazero.HostModuleBuilder{}
	for _, binding := range pool.program.Imports {
		if binding.Kind == "external" && !serverBinding(binding.operation()) {
			return nil, &buildDiagnostic{
				File: "server.fl", Line: binding.Token.Line, Column: binding.Token.Column,
				EndColumn: binding.Token.Column + len(binding.Token.Value), Severity: "error",
				Message: fmt.Sprintf("Missing host binding %s.", binding.Name),
				Hint:    "Use a binding provided by the Flint server runtime or remove the extern declaration.",
			}
		}
		builder := builders[binding.Module]
		if builder == nil {
			builder = runtime.NewHostModuleBuilder(binding.Module)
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
			return nil, err
		}
	}
	return runtime.CompileModule(ctx, pool.program.Bytes)
}

func serverBinding(operation string) bool {
	switch operation {
	case "wait_ms", "http_get", "http_post", "http_send", "url_encode", "secret", "record_from_json", "record_to_json",
		"new_id", "utc_now", "storage_exists", "storage_write", "storage_list",
		"sqlite_exists", "sqlite_save", "sqlite_query", "sqlite_query_params", "sqlite_params", "sqlite_bind", "sqlite_get", "sqlite_find", "sqlite_update",
		"sqlite_delete", "sqlite_begin", "sqlite_commit", "sqlite_rollback", "storage_delete":
		return true
	default:
		return false
	}
}

func (pool *requestWorkers) invoke(ctx context.Context, name string, args []json.RawMessage) (reply rpcReply, failed error) {
	signature := pool.program.Signatures[name]
	if len(args) != len(signature.Params) {
		return boundaryError{name + " arguments", strconv.Itoa(len(signature.Params)) + " arguments"}.response(), nil
	}
	values := make([]any, len(args))
	for i, param := range signature.Params {
		var value any
		if err := json.Unmarshal(args[i], &value); err != nil {
			return boundaryError{param.Token.Value, param.Type}.response(), nil
		}
		checked, err := pool.program.validate(param.Type, value, param.Token.Value)
		if err != nil {
			return err.response(), nil
		}
		values[i] = checked
	}

	call := &serverCall{pool: pool, strings: make(map[string]uint64), turn: time.Now(), visitor: visitorFrom(ctx)}
	defer func() {
		pool.memory.held.Add(-call.charged)
		call.visitor.give(call.charged)
		call.endTurns()
		if call.group != nil {
			pool.backend.db.endGroup(call, false)
			if failed == nil {
				reply, failed = rpcReply{}, errUnfinishedGroup
			}
		}
	}()
	ctx = context.WithValue(ctx, callContextKey{}, call)
	setup, memory := ctx, (*pooledMemory)(nil)
	if pool.program.Layouts != nil {
		var allocator experimental.MemoryAllocator
		memory, allocator = pool.memory.forCall(call.visitor)
		setup = experimental.WithMemoryAllocator(ctx, allocator)
		if !memory.take(pool.startSize) {
			return rpcReply{}, errNoStartMemory
		}
	}
	runtime := pool.runtimes[rand.IntN(len(pool.runtimes))]
	instance, err := runtime.InstantiateModule(setup, runtime.wasm, moduleConfig)
	if err != nil {
		if memory != nil {
			memory.Free()
		}
		return rpcReply{}, err
	}
	defer func() {
		if memory != nil {
			// A loop can move the end of the heap back, so also look at how far it ever reached.
			memory.release(max(instance.ExportedGlobal("flint:heap").Get(), instance.ExportedGlobal("flint:reached").Get()))
		}
		instance.Close(ctx)
	}()
	call.module = instance
	reason := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Code in the module leaves its reason in a global before it stops the call.
		if failure := instance.ExportedGlobal("flint:failure"); failure != nil {
			switch failure.Get() {
			case 1:
				if memory.refused {
					return errServerMemory
				}
				return errCallMemory
			case 2:
				return errArrayIndex
			case 3:
				return errOverflow
			}
		}
		// With values outside memory there is no such global, and only a number that doesn't fit stops here.
		if text := err.Error(); strings.HasPrefix(text, "wasm error: integer overflow") || strings.HasPrefix(text, "wasm error: invalid conversion to integer") ||
			(pool.program.Layouts == nil && strings.HasPrefix(text, "wasm error: unreachable")) {
			return errOverflow
		}
		return err
	}
	explain := func(err error) error { return pool.program.locate(reason(err), err) }
	defer func() {
		switch problem := recover().(type) {
		case nil:
		case callFailure:
			reply, failed = rpcReply{}, explain(problem)
		default:
			panic(problem)
		}
	}()
	inputs := make([]uint64, len(values))
	for i, param := range signature.Params {
		inputs[i] = call.place(ctx, param.Type, values[i])
	}
	call.function = instance.ExportedFunction(name)
	result, err := call.function.Call(ctx, inputs...)
	if err != nil {
		return rpcReply{}, explain(err)
	}
	data := call.reveal(ctx, signature.Result, call.decode(signature.Result, result[0]), 0)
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

// optional returns the type inside an optional type.
func optional(kind string) (present string, ok bool) { return strings.CutSuffix(kind, "?") }

// boxed says whether an optional of this type needs a box in a call. A missing value is 0, and numbers,
// Bools, and lists can also be 0. Records, choices, and strings never are.
func boxed(present string) bool {
	return present == "Int" || isWide(present) || present == "Bool" || strings.HasPrefix(present, "Array[")
}

func (image *serverImage) validate(kind string, value any, path string) (any, *boundaryError) {
	if present, ok := optional(kind); ok {
		if value == nil {
			return nil, nil
		}
		return image.validate(present, value, path)
	}
	switch kind {
	case "Int":
		if number, ok := numeric(value); ok && number == math.Trunc(number) && number >= math.MinInt32 && number <= math.MaxInt32 {
			return int32(number), nil
		}
	case "Float":
		if number, ok := numeric(value); ok && !math.IsInf(number, 0) && !math.IsNaN(number) {
			return number, nil
		}
	case "Long":
		if number, ok := numeric(value); ok && number == math.Trunc(number) && math.Abs(number) <= maxLong {
			return number + 0, nil
		}
	case "Decimal":
		if number, ok := numeric(value); ok && isDecimal(number) {
			return number + 0, nil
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
		if fields, exists := image.RecordTypes[kind]; exists && ok && len(record)+absent(fields, record) == len(fields) {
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
		payload, given := record["value"]
		if variants, exists := image.ChoiceTypes[kind]; exists && given && len(record) == 2 {
			tag, _ := record["case"].(string)
			field, exists := variants[tag]
			if !exists {
				return nil, &boundaryError{path + ".case", "a case of " + kind}
			}
			checked, err := image.validate(field.Type, payload, path+".value")
			if err != nil {
				return nil, err
			}
			record["value"] = checked
			return record, nil
		}
	}
	return nil, &boundaryError{path, kind}
}

// absent counts the optional fields a record leaves out. They read as none, so adding an optional field
// keeps older data readable.
func absent(fields []wasmParam, record map[string]any) int {
	count := 0
	for _, field := range fields {
		if _, found := record[field.Token.Value]; !found && strings.HasSuffix(field.Type, "?") {
			count++
		}
	}
	return count
}

// callError adds the place in the app's code to a failure.
type callError struct {
	cause error
	text  string
}

func (err callError) Error() string { return err.text }
func (err callError) Unwrap() error { return err.cause }

// locate says which of the app's functions was running. The engine lists them in its error, newest first,
// after its own description.
func (image *serverImage) locate(cause, trace error) error {
	// The engine's own part comes last. The error before it can quote what a visitor sent.
	const heading = "\nwasm stack trace:"
	text := trace.Error()
	end := strings.LastIndex(text, heading)
	if end < 0 {
		return cause
	}
	text, frames := text[:end], text[end+len(heading):]
	if cause == trace {
		text = strings.TrimSuffix(strings.TrimPrefix(text, "wasm error: "), " (recovered by wazero)")
	} else {
		text = cause.Error()
	}
	// A long error is cut here, so the log still has room for the place.
	text = shorten(text, 2000)
	for _, frame := range strings.Split(frames, "\n") {
		name, _, _ := strings.Cut(strings.TrimSpace(frame), "(")
		name = name[strings.LastIndexByte(name, '.')+1:]
		if line, ok := image.Lines[name]; ok {
			return callError{cause, fmt.Sprintf("%s, in %s (server.fl:%d)", text, name, line)}
		}
	}
	return callError{cause, text}
}

// allocate moves the end of the heap itself while there is room, because calling into the module is
// slower. The module's own allocator handles growth and the limit.
func (call *serverCall) allocate(ctx context.Context, size uint64) uint32 {
	heap := call.module.ExportedGlobal("flint:heap").(api.MutableGlobal)
	start := heap.Get()
	if start+size <= uint64(call.module.Memory().Size()) {
		heap.Set(start + size)
		return uint32(start)
	}
	result, err := call.module.ExportedFunction("flint:allocate").Call(ctx, size)
	if err != nil {
		panic(callFailure{err})
	}
	return uint32(result[0])
}

// memoryAddress stands for a record, choice, or list in memory while it is inside a call. Only place and
// reveal copy its contents, when a value enters or leaves the call.
type memoryAddress uint32

func (call *serverCall) place(ctx context.Context, kind string, value any) uint64 {
	image := &call.pool.program
	if image.Layouts == nil {
		return call.encode(kind, value)
	}
	if present, ok := optional(kind); ok {
		if value == nil {
			return 0
		}
		stored := call.place(ctx, present, value)
		if !boxed(present) {
			return stored
		}
		address := call.allocate(ctx, 8)
		if !call.module.Memory().WriteUint64Le(address, stored) {
			panic("Flint wrote outside its memory")
		}
		return uint64(address)
	}
	if element, ok := image.Arrays[kind]; ok {
		items := value.([]any)
		if len(items) == 0 {
			return 0
		}
		return call.writeList(ctx, element, items)
	}
	if layout, ok := image.Layouts[kind]; ok {
		return call.write(ctx, layout, value.(map[string]any))
	}
	if kind == "String" {
		return call.writeText(ctx, value.(string))
	}
	return call.encode(kind, value)
}

// writeText makes a string in memory: its length in bytes, the address of its text, and 0, because it has
// no buffer to grow in.
func (call *serverCall) writeText(ctx context.Context, text string) uint64 {
	address, memory := call.allocate(ctx, uint64(16+len(text)+7)&^7), call.module.Memory()
	if !memory.WriteUint32Le(address, uint32(len(text))) || !memory.WriteUint64Le(address+4, uint64(address+16)) ||
		!memory.WriteString(address+16, text) {
		panic("Flint wrote outside its memory")
	}
	return uint64(address)
}

func (call *serverCall) readText(address uint32) string {
	memory := call.module.Memory()
	size, ok := memory.ReadUint32Le(address)
	start, found := memory.ReadUint32Le(address + 4)
	text, whole := memory.Read(start, size)
	if !ok || !found || !whole {
		panic("Flint read outside its memory")
	}
	// The view changes when the memory does, so take a copy.
	return string(text)
}

const (
	// The standard JSON reader stops at the same depth, so deeper values could not be read back.
	maxValueDepth = 10000
	// Stored values start here, which leaves room for the lists and records they are returned in.
	storedValueDepth = 100
	// Each value counts as 64 bytes plus its text, which is close to what its copy and JSON need.
	maxValueSize = 64 << 20
)

// reveal turns a value into plain data for JSON. Without these limits, a deep value would exhaust the
// stack and a small value that shares its parts many times would exhaust memory. Either one would
// stop the whole server.
func (call *serverCall) reveal(ctx context.Context, kind string, value any, depth int) any {
	walk := valueWalk{call: call, ctx: ctx}
	return walk.copy(kind, value, depth)
}

type valueWalk struct {
	call *serverCall
	ctx  context.Context
	size int
	seen int
}

func (walk *valueWalk) count(size int) {
	if walk.size += size; walk.size > maxValueSize {
		panic(callFailure{errValueSize})
	}
	if walk.seen++; walk.seen%1024 == 0 && walk.ctx.Err() != nil {
		panic(callFailure{walk.ctx.Err()})
	}
}

// copy returns the same value when nothing is held in memory, because it is already plain data.
func (walk *valueWalk) copy(kind string, value any, depth int) any {
	if present, ok := optional(kind); ok {
		if value == nil {
			walk.count(64)
			return nil
		}
		if walk.call.pool.program.Layouts != nil && boxed(present) {
			raw, ok := walk.call.module.Memory().ReadUint64Le(uint32(value.(memoryAddress)))
			if !ok {
				panic("Flint read outside its memory")
			}
			value = walk.call.decode(present, raw)
		}
		return walk.copy(present, value, depth)
	}
	switch kind {
	case "Float":
		if number := value.(float64); math.IsInf(number, 0) || math.IsNaN(number) {
			panic(callFailure{errNotFinite})
		}
		walk.count(64)
		return value
	case "Int", "Bool", "Long", "Decimal":
		walk.count(64)
		return value
	case "String":
		walk.count(64 + len(value.(string)))
		return value
	}
	walk.count(64)
	if depth >= maxValueDepth {
		panic(callFailure{errors.New("a Flint value is nested too deeply to send or store")})
	}
	image := &walk.call.pool.program
	inMemory := image.Layouts != nil
	if element, ok := image.Arrays[kind]; ok {
		if inMemory {
			return walk.readList(element, uint32(value.(memoryAddress)), depth)
		}
		items := value.([]any)
		for _, item := range items {
			walk.copy(element, item, depth+1)
		}
		return items
	}
	if inMemory {
		return walk.read(image.Layouts[kind], uint32(value.(memoryAddress)), depth)
	}
	record := value.(map[string]any)
	if fields, ok := image.RecordTypes[kind]; ok {
		for _, field := range fields {
			walk.copy(field.Type, record[field.Token.Value], depth+1)
		}
	} else {
		walk.copy(image.ChoiceTypes[kind][record["case"].(string)].Type, record["value"], depth+1)
	}
	return record
}

func (call *serverCall) write(ctx context.Context, layout wasmLayout, value map[string]any) uint64 {
	stored, tag := call.placeFields(ctx, layout, value)
	address := call.allocate(ctx, layout.Size)
	call.fill(layout, address, stored, tag)
	return uint64(address)
}

// placeFields puts what a record or choice holds into memory. tag is the case number, or -1 for a record.
func (call *serverCall) placeFields(ctx context.Context, layout wasmLayout, value map[string]any) ([]uint64, int) {
	fields, tag := layout.Fields, -1
	if layout.Choice {
		for i, field := range fields {
			if field.Name == value["case"] {
				tag = i
			}
		}
		fields = fields[tag : tag+1]
	}
	stored := make([]uint64, len(fields))
	for i, field := range fields {
		if layout.Choice {
			stored[i] = call.place(ctx, field.Type, value["value"])
		} else {
			stored[i] = call.place(ctx, field.Type, value[field.Name])
		}
	}
	return stored, tag
}

func (call *serverCall) fill(layout wasmLayout, address uint32, stored []uint64, tag int) {
	fields, memory := layout.Fields, call.module.Memory()
	if tag >= 0 {
		fields = fields[tag : tag+1]
	}
	ok := tag < 0 || memory.WriteUint32Le(address, uint32(tag))
	for i, field := range fields {
		if isWide(field.Type) {
			ok = memory.WriteUint64Le(address+field.Offset, stored[i]) && ok
		} else {
			ok = memory.WriteUint32Le(address+field.Offset, uint32(stored[i])) && ok
		}
	}
	if !ok {
		panic("Flint wrote outside its memory")
	}
}

func (image *serverImage) itemSize(kind string) int {
	if row := image.Layouts[kind].Row; row > 0 {
		return row
	}
	if isWide(kind) {
		return 8
	}
	return 4
}

// writeList makes a list whose items have no spare room, so appending to it copies them first.
func (call *serverCall) writeList(ctx context.Context, element string, items []any) uint64 {
	layout := call.pool.program.Layouts[element]
	var stored []uint64
	var rows [][]uint64
	for _, item := range items {
		if layout.Row > 0 {
			fields, _ := call.placeFields(ctx, layout, item.(map[string]any))
			rows = append(rows, fields)
		} else {
			stored = append(stored, call.place(ctx, element, item))
		}
	}
	size, length := call.pool.program.itemSize(element), uint32(len(items))
	bytes := (16 + size*len(items) + 7) &^ 7
	address := call.allocate(ctx, uint64(bytes))
	// The view reaches the module's memory directly.
	data, ok := call.module.Memory().Read(address, uint32(bytes))
	if !ok {
		panic("Flint wrote outside its memory")
	}
	for i, part := range []uint32{length, address + 8, length, length} {
		binary.LittleEndian.PutUint32(data[4*i:], part)
	}
	for i, fields := range rows {
		call.fill(layout, address+uint32(16+size*i), fields, -1)
	}
	for i, item := range stored {
		if size == 8 {
			binary.LittleEndian.PutUint64(data[16+8*i:], item)
		} else {
			binary.LittleEndian.PutUint32(data[16+4*i:], uint32(item))
		}
	}
	return uint64(address)
}

func (walk *valueWalk) readList(element string, address uint32, depth int) []any {
	if address == 0 {
		return []any{}
	}
	memory := walk.call.module.Memory()
	length, ok := memory.ReadUint32Le(address)
	start, found := memory.ReadUint32Le(address + 4)
	if !ok || !found {
		panic("Flint read outside its memory")
	}
	// Each item counts as at least 64 bytes, so check before making room for them all.
	if int(length)*64 > maxValueSize-walk.size {
		panic(callFailure{errValueSize})
	}
	size, row := walk.call.pool.program.itemSize(element), walk.call.pool.program.Layouts[element].Row > 0
	data, ok := memory.Read(start+8, length*uint32(size))
	if !ok {
		panic("Flint read outside its memory")
	}
	items := make([]any, length)
	for i := range items {
		var raw uint64
		if row {
			raw = uint64(start) + 8 + uint64(size*i)
		} else if size == 8 {
			raw = binary.LittleEndian.Uint64(data[8*i:])
		} else {
			raw = uint64(binary.LittleEndian.Uint32(data[4*i:]))
		}
		items[i] = walk.copy(element, walk.call.decode(element, raw), depth+1)
	}
	return items
}

func (walk *valueWalk) read(layout wasmLayout, address uint32, depth int) map[string]any {
	memory := walk.call.module.Memory()
	load := func(kind string, offset uint32) any {
		if isWide(kind) {
			raw, ok := memory.ReadUint64Le(address + offset)
			if !ok {
				panic("Flint read outside its memory")
			}
			return walk.copy(kind, walk.call.decode(kind, raw), depth+1)
		}
		raw, ok := memory.ReadUint32Le(address + offset)
		if !ok {
			panic("Flint read outside its memory")
		}
		return walk.copy(kind, walk.call.decode(kind, uint64(raw)), depth+1)
	}
	if layout.Choice {
		tag, ok := memory.ReadUint32Le(address)
		if !ok {
			panic("Flint read outside its memory")
		}
		field := layout.Fields[tag]
		return map[string]any{"case": field.Name, "value": load(field.Type, field.Offset)}
	}
	record := make(map[string]any, len(layout.Fields))
	for _, field := range layout.Fields {
		record[field.Name] = load(field.Type, field.Offset)
	}
	return record
}

func (call *serverCall) encode(kind string, value any) uint64 {
	if address, ok := value.(memoryAddress); ok {
		return uint64(address)
	}
	if present, ok := optional(kind); ok {
		if value == nil {
			return 0
		}
		if !boxed(present) {
			return call.encode(present, value)
		}
	}
	switch kind {
	case "Int":
		return api.EncodeI32(value.(int32))
	case "Float", "Long":
		return api.EncodeF64(value.(float64))
	case "Decimal":
		// Inside a call a Decimal is a count of ten thousandths.
		return api.EncodeF64(toUnits(value.(float64)))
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
		call.hold(len(text))
	}
	call.handles = append(call.handles, value)
	return uint64(len(call.handles))
}

func (call *serverCall) decode(kind string, value uint64) any {
	if present, ok := optional(kind); ok {
		if uint32(value) == 0 {
			return nil
		}
		if !boxed(present) {
			return call.decode(present, value)
		}
	}
	switch kind {
	case "Int":
		return api.DecodeI32(value)
	case "Float", "Long":
		return api.DecodeF64(value)
	case "Decimal":
		return api.DecodeF64(value) / decimalUnit
	case "Bool":
		// Only the low 32 bits hold the value. The engine can leave others in the rest.
		return uint32(value) != 0
	default:
		if call.pool.program.Layouts != nil {
			if kind == "String" {
				return call.readText(uint32(value))
			}
			return memoryAddress(value)
		}
		// Only an empty list has handle 0.
		if uint32(value) == 0 {
			return []any{}
		}
		return call.handles[uint32(value)-1]
	}
}

const (
	// Each string also costs its header, its handle, and its place in the map of known strings.
	stringOverhead = 100
	// A joined string's buffer also has a place in tails.
	bufferOverhead = 60
	// The first 32 KB of a call are free, so most calls never touch the shared count.
	freeText        = 32 << 10
	maxOutsideBytes = 256 << 20
)

func (call *serverCall) hold(size int) {
	call.text += int64(size) + stringOverhead
	call.settle()
}

// measureStack reads the size of this call's stack. wazero keeps it on the Go heap, lets it reach about
// 100 MB, and has no public way to ask, so this looks at the engine's own field.
func (call *serverCall) measureStack() {
	if stackField == nil || call.function == nil {
		return
	}
	if size := int64(reflect.ValueOf(call.function).Elem().FieldByIndex(stackField).Len()); size > call.stack {
		call.stack = size
		call.settle()
	}
}

// stackField finds wazero's stack once. TestStacksAndStringsAreCounted fails if an upgrade moves it.
var stackField = func() []int {
	engine := reflect.TypeOf(callEngineOf())
	if engine == nil || engine.Kind() != reflect.Pointer || engine.Elem().Kind() != reflect.Struct {
		return nil
	}
	field, ok := engine.Elem().FieldByName("stack")
	if !ok || field.Type != reflect.TypeFor[[]byte]() {
		return nil
	}
	return field.Index
}()

// callEngineOf returns a function from the smallest module that has one.
func callEngineOf() api.Function {
	ctx := context.Background()
	runtime := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigCompiler())
	defer runtime.Close(ctx)
	// (module (func (export "f")))
	module, err := runtime.Instantiate(ctx, []byte("\x00asm\x01\x00\x00\x00\x01\x04\x01\x60\x00\x00\x03\x02\x01\x00\x07\x05\x01\x01f\x00\x00\x0a\x04\x01\x02\x00\x0b"))
	if err != nil {
		return nil
	}
	return module.ExportedFunction("f")
}

// join adds two strings. When left is the newest string in a buffer with room to spare, right goes in
// after it, so building a long text piece by piece doesn't keep a copy of every step. Older strings in
// the buffer never see the new bytes, because each one keeps its own length.
func (call *serverCall) join(left, right string) uint64 {
	size := len(left) + len(right)
	if size < 256 || left == "" || right == "" {
		return call.encode("String", left+right)
	}
	buffer, taken := call.tails[unsafe.StringData(left)], 0
	if len(buffer) != len(left) || cap(buffer)-len(buffer) < len(right) {
		taken = size
		if len(buffer) == len(left) {
			taken += size / 2
		}
		buffer = append(make([]byte, 0, taken), left...)
		taken += bufferOverhead
	}
	buffer = append(buffer, right...)
	text := unsafe.String(&buffer[0], size)
	if handle, ok := call.strings[text]; ok {
		return handle
	}
	if call.tails == nil {
		call.tails = make(map[*byte][]byte)
	}
	call.tails[&buffer[0]] = buffer
	call.handles = append(call.handles, text)
	handle := uint64(len(call.handles))
	call.strings[text] = handle
	call.hold(taken)
	return handle
}

// settle counts what this call holds against its own limit and the memory all calls share.
func (call *serverCall) settle() {
	held := call.text + call.stack
	if held > maxOutsideBytes {
		panic(callFailure{errCallText})
	}
	if more := held - freeText - call.charged; more > 0 {
		if !call.visitor.charge(more, call.pool.memory.most()) {
			panic(callFailure{errServerMemory})
		}
		if !call.pool.memory.charge(more) {
			call.visitor.give(more)
			panic(callFailure{errServerMemory})
		}
		call.charged += more
	}
}

// handle looks at the deadline after about every megabyte of text.
func (call *serverCall) handle(ctx context.Context, size int) {
	if call.handled += size; call.handled < 1<<20 {
		return
	}
	call.handled = 0
	if err := ctx.Err(); err != nil {
		panic(callFailure{err})
	}
}

// appendItem shares storage between a list and the lists built from it. Only the
// longest one may grow in place, so appending never changes an older list.
func (call *serverCall) appendItem(items []any, item any) []any {
	if len(items) > 0 && len(items) < cap(items) && call.grown[&items[0]] == len(items) {
		items = append(items, item)
	} else {
		items = append(append(make([]any, 0, max(4, 2*len(items)+1)), items...), item)
	}
	if call.grown == nil {
		call.grown = make(map[*any]int)
	}
	call.grown[&items[0]] = len(items)
	return items
}

// checkInterval is how many loop turns and function calls run between looks at the deadline. Leaving
// compiled code costs far more than one turn. Text is handled outside compiled code, where one turn can
// take milliseconds, so handle counts that separately.
const checkInterval = 4096

func (call *serverCall) host(ctx context.Context, binding wasmImport, stack []uint64) uint64 {
	arg := func(i int) any { return call.decode(binding.Params[i].Type, stack[i]) }
	var result any
	for i, param := range binding.Params {
		if param.Type == "String" {
			call.handle(ctx, len(arg(i).(string)))
		}
	}
	switch binding.Kind {
	case "check":
		// Compiled code can't be paused, so this is also where other calls and the Go runtime get a turn.
		if err := ctx.Err(); err != nil {
			panic(callFailure{err})
		}
		if err := call.takeTurns(ctx); err != nil {
			panic(callFailure{err})
		}
		call.measureStack()
		return checkInterval
	case "literal":
		result = call.pool.program.Literals[uint32(stack[0])]
	case "int_text":
		result = strconv.FormatInt(int64(arg(0).(int32)), 10)
	case "concat":
		return call.join(arg(0).(string), arg(1).(string))
	case "array_count":
		result = int32(len(arg(0).([]any)))
	case "array_append":
		result = call.appendItem(arg(0).([]any), arg(1))
	case "array_at":
		entries, index := arg(0).([]any), arg(1).(int32)
		if index < 0 || int(index) >= len(entries) {
			panic(errArrayIndex)
		}
		result = entries[index]
	case "trim":
		result = trimText(arg(0).(string))
	case "length":
		result = int32(utf8.RuneCountInString(arg(0).(string)))
	case "some", "value":
		result = arg(0)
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
	case "finish":
		call.measureStack()
		return call.receive(ctx, binding, call.finish(ctx, stack[0]))
	case "external", "start":
		switch binding.Name {
		case "sqlite_params":
			return call.place(ctx, binding.Result, []any{arg(0)})
		case "sqlite_bind":
			// With std.sqlite in memory, the compiler writes this as a list append. An app that declares
			// it without std.sqlite still reaches here, so copy that list out first.
			params, ok := arg(0).([]any)
			if !ok {
				params = call.reveal(ctx, binding.Params[0].Type, arg(0), storedValueDepth).([]any)
			}
			return call.place(ctx, binding.Result, append(slices.Clone(params), arg(1)))
		}
		raw := make([]json.RawMessage, len(binding.Params))
		for i := range raw {
			var err error
			raw[i], err = json.Marshal(call.reveal(ctx, binding.Params[i].Type, arg(i), storedValueDepth))
			if err != nil {
				panic(err)
			}
		}
		if call.group != nil && (binding.Kind == "start" || binding.waits()) {
			panic(callFailure{errGroupWaits})
		}
		if binding.Kind == "start" {
			return call.start(ctx, binding, raw)
		}
		if binding.waits() {
			call.measureStack()
			return call.receive(ctx, binding, call.pool.waitFor(ctx, binding, raw))
		}
		budget := &readBudget{pool: call.pool, visitor: call.visitor}
		defer budget.release()
		return call.place(ctx, binding.Result, call.external(context.WithValue(ctx, readBudgetKey{}, budget), binding, raw))
	default:
		var budget *readBudget
		defer func() {
			if budget != nil {
				budget.release()
			}
		}()
		hold := func(size int) {
			budget = &readBudget{pool: call.pool, visitor: call.visitor}
			if err := budget.charge(int64(size)); err != nil {
				panic(callFailure{err})
			}
		}
		done, known := textWork(binding.Kind, func(i int) any {
			value := arg(i)
			if address, ok := value.(memoryAddress); ok {
				return call.reveal(ctx, binding.Params[i].Type, address, storedValueDepth)
			}
			return value
		}, hold)
		if !known {
			panic("Unknown Flint import " + binding.Name)
		}
		if _, ok := done.(string); !ok {
			return call.place(ctx, binding.Result, done)
		}
		result = done
	}
	if text, ok := result.(string); ok {
		call.handle(ctx, len(text))
		return call.place(ctx, "String", text)
	}
	return call.encode(binding.Result, result)
}

func (call *serverCall) external(ctx context.Context, binding wasmImport, args []json.RawMessage) any {
	if err := ctx.Err(); err != nil {
		panic(callFailure{err})
	}
	// Thousands of calls can wait here at once, so count this one's stack first.
	call.measureStack()
	var value any
	var err error
	if result, handled := call.pool.service(ctx, binding, args); handled {
		value, err = result.value, result.err
	} else if binding.Name == "new_id" || binding.Name == "utc_now" {
		value, err = call.pool.backend.operate(ctx, binding.Name, args)
	} else {
		value, err = call.pool.storageIO(ctx, binding.Table, binding.operation(), args)
		if err == nil && binding.operation() == "storage_list" {
			// The template drops old fields, but it can't see inside a value that it has as none.
			value = call.pool.program.known(binding.Result, value)
		}
	}
	return call.checked(binding, value, err)
}

// checked makes sure a value from outside fits the type the compiled code expects.
func (call *serverCall) checked(binding wasmImport, value any, err error) any {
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

// moduleConfig is shared by every call. Its shared random source keeps wazero from
// seeding a new generator for each call; Flint modules never read it.
var moduleConfig = wazero.NewModuleConfig().WithName("").WithRandSource(crand.Reader)
