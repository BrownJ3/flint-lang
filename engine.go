package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"github.com/dop251/goja"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// engine runs the Flint compiler. The compiler is JavaScript that loads its own later stages as
// WebAssembly, so this joins a JavaScript engine written in Go to wazero, which runs the stages.
type engine struct {
	lock   sync.Mutex
	js     *goja.Runtime
	stages []*stage
}

func startEngine() *engine {
	vm := &engine{js: goja.New()}
	// Without a limit, JavaScript that never stops calling itself would take all of the memory.
	vm.js.SetMaxCallStackSize(10_000)
	library := vm.js.NewObject()
	_ = library.Set("Module", vm.module)
	_ = library.Set("Instance", vm.instance)
	_ = vm.js.Set("WebAssembly", library)
	return vm
}

func (vm *engine) close() {
	vm.lock.Lock()
	defer vm.lock.Unlock()
	for _, made := range vm.stages {
		_ = made.runtime.Close(context.Background())
	}
	vm.stages = nil
}

func (vm *engine) eval(script string) (string, error) {
	vm.lock.Lock()
	defer vm.lock.Unlock()
	value, err := vm.js.RunString(script)
	if err != nil {
		var deep *goja.StackOverflowError
		if errors.As(err, &deep) {
			return "", errors.New("This code is nested too deeply. Split it into smaller functions.")
		}
		var thrown *goja.Exception
		if errors.As(err, &thrown) {
			return "", errors.New(thrown.Value().String())
		}
		return "", err
	}
	return value.String(), nil
}

func (vm *engine) call(function string, values ...any) (string, error) {
	arguments, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	encoded, _ := json.Marshal(string(arguments))
	return vm.eval(fmt.Sprintf("(%s)(...JSON.parse(%s))", function, encoded))
}

// throw raises a JavaScript error, keeping the original when JavaScript itself threw it.
func (vm *engine) throw(err error) {
	var thrown *goja.Exception
	if errors.As(err, &thrown) {
		panic(thrown.Value())
	}
	panic(vm.js.NewGoError(err))
}

// stage is one compiled module. Its imports are linked once, because that takes far longer than starting
// an instance, and the compiler starts one for every call into a stage.
type stage struct {
	runtime wazero.Runtime
	module  wazero.CompiledModule
	imports []stageImport
}

type stageImport struct{ space, name string }

// importsKey finds the JavaScript functions that belong to the running instance.
type importsKey struct{}

// module is new WebAssembly.Module(bytes).
func (vm *engine) module(call goja.ConstructorCall) *goja.Object {
	bytes, ok := call.Argument(0).Export().([]byte)
	if !ok {
		vm.throw(errors.New("WebAssembly.Module needs a Uint8Array"))
	}
	ctx := context.Background()
	made := &stage{runtime: wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigCompiler())}
	vm.stages = append(vm.stages, made)
	var err error
	if made.module, err = made.runtime.CompileModule(ctx, bytes); err != nil {
		vm.throw(err)
	}
	return vm.js.ToValue(made).(*goja.Object)
}

// link gives a stage its imports. Each one calls whichever JavaScript function the running instance has.
func (vm *engine) link(made *stage) error {
	builders := map[string]wazero.HostModuleBuilder{}
	for index, definition := range made.module.ImportedFunctions() {
		space, name, _ := definition.Import()
		made.imports = append(made.imports, stageImport{space, name})
		builder := builders[space]
		if builder == nil {
			builder = made.runtime.NewHostModuleBuilder(space)
			builders[space] = builder
		}
		params, results := definition.ParamTypes(), definition.ResultTypes()
		builder.NewFunctionBuilder().WithGoFunction(api.GoFunc(func(ctx context.Context, stack []uint64) {
			values := make([]goja.Value, len(params))
			for i, kind := range params {
				values[i] = vm.fromWasm(kind, stack[i])
			}
			result, err := ctx.Value(importsKey{}).([]goja.Callable)[index](goja.Undefined(), values...)
			if err != nil {
				panic(err)
			}
			if len(results) > 0 {
				stack[0] = toWasm(results[0], result)
			}
		}), params, results).Export(name)
	}
	for _, builder := range builders {
		if _, err := builder.Instantiate(context.Background()); err != nil {
			return err
		}
	}
	return nil
}

// instance is new WebAssembly.Instance(module, imports). The compiler's stages only import and export
// functions that take and return numbers. Reading memory and globals lets tests run finished programs here.
func (vm *engine) instance(call goja.ConstructorCall) *goja.Object {
	made, ok := call.Argument(0).Export().(*stage)
	if !ok {
		vm.throw(errors.New("WebAssembly.Instance needs a WebAssembly.Module"))
	}
	if made.imports == nil {
		if err := vm.link(made); err != nil {
			vm.throw(err)
		}
	}
	spaces := call.Argument(1).ToObject(vm.js)
	functions := make([]goja.Callable, len(made.imports))
	for i, entry := range made.imports {
		if functions[i], ok = goja.AssertFunction(spaces.Get(entry.space).ToObject(vm.js).Get(entry.name)); !ok {
			vm.throw(fmt.Errorf("WebAssembly import %s.%s is not a function", entry.space, entry.name))
		}
	}
	ctx := context.WithValue(context.Background(), importsKey{}, functions)
	instance, err := made.runtime.InstantiateModule(ctx, made.module, wazero.NewModuleConfig().WithName("").WithStartFunctions())
	if err != nil {
		vm.throw(err)
	}
	exports := vm.js.NewObject()
	for name, definition := range instance.ExportedFunctionDefinitions() {
		params, results := definition.ParamTypes(), definition.ResultTypes()
		_ = exports.Set(name, func(call goja.FunctionCall) goja.Value {
			values := make([]uint64, len(params))
			for i, kind := range params {
				values[i] = toWasm(kind, call.Argument(i))
			}
			// JavaScript called from a stage can call back into it, and a function can't run twice at once.
			output, err := instance.ExportedFunction(name).Call(ctx, values...)
			if err != nil {
				vm.throw(err)
			}
			if len(results) == 0 {
				return goja.Undefined()
			}
			return vm.fromWasm(results[0], output[0])
		})
	}
	for name := range instance.ExportedMemoryDefinitions() {
		memory := instance.ExportedMemory(name)
		var seen []byte
		var buffer goja.Value
		vm.export(exports, name, "buffer", func() goja.Value {
			// Growing memory can replace its bytes, and JavaScript expects a new buffer then.
			bytes, _ := memory.Read(0, memory.Size())
			if buffer == nil || len(bytes) != len(seen) || unsafe.SliceData(bytes) != unsafe.SliceData(seen) {
				seen, buffer = bytes, vm.js.ToValue(vm.js.NewArrayBuffer(bytes))
			}
			return buffer
		})
	}
	for _, name := range []string{"flint:failure"} {
		if global := instance.ExportedGlobal(name); global != nil {
			vm.export(exports, name, "value", func() goja.Value { return vm.fromWasm(global.Type(), global.Get()) })
		}
	}
	object := call.This
	_ = object.Set("exports", exports)
	return object
}

// export adds an exported object with one property that is read fresh each time.
func (vm *engine) export(exports *goja.Object, name, property string, read func() goja.Value) {
	object := vm.js.NewObject()
	getter := vm.js.ToValue(func(goja.FunctionCall) goja.Value { return read() })
	_ = object.DefineAccessorProperty(property, getter, nil, goja.FLAG_FALSE, goja.FLAG_TRUE)
	_ = exports.Set(name, object)
}

func (vm *engine) fromWasm(kind api.ValueType, value uint64) goja.Value {
	if kind == api.ValueTypeF64 {
		return vm.js.ToValue(api.DecodeF64(value))
	}
	return vm.js.ToValue(api.DecodeI32(value))
}

func toWasm(kind api.ValueType, value goja.Value) uint64 {
	if kind == api.ValueTypeF64 {
		return api.EncodeF64(value.ToFloat())
	}
	return api.EncodeI32(int32(value.ToInteger()))
}
