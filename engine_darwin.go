package main

/*
#cgo LDFLAGS: -framework JavaScriptCore
#include <stdlib.h>
#include "jsc_darwin.h"
*/
import "C"

import (
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"
)

type evaluation struct {
	script string
	reply  chan evaluationResult
}

type evaluationResult struct {
	text string
	err  error
}

type engine struct {
	requests chan evaluation
	done     chan struct{}
	stop     sync.Once
}

func startEngine() *engine {
	vm := &engine{requests: make(chan evaluation), done: make(chan struct{})}
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(vm.done)
		context := C.flint_context()
		defer C.JSGlobalContextRelease(context)
		for request := range vm.requests {
			request.reply <- evaluate(context, request.script)
		}
	}()
	return vm
}

func (vm *engine) close() {
	vm.stop.Do(func() { close(vm.requests) })
	<-vm.done
}

func evaluate(context C.JSGlobalContextRef, script string) evaluationResult {
	input := C.CString(script)
	defer C.free(unsafe.Pointer(input))
	var failed C.int
	output := C.flint_eval(context, input, &failed)
	if output == nil {
		return evaluationResult{err: errors.New("JavaScriptCore returned no result")}
	}
	defer C.free(unsafe.Pointer(output))
	text := C.GoString(output)
	if failed != 0 {
		return evaluationResult{err: errors.New(text)}
	}
	return evaluationResult{text: text}
}

func (vm *engine) eval(script string) (string, error) {
	reply := make(chan evaluationResult)
	vm.requests <- evaluation{script, reply}
	result := <-reply
	return result.text, result.err
}

func (vm *engine) call(function string, values ...any) (string, error) {
	arguments, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	encoded, _ := json.Marshal(string(arguments))
	return vm.eval(fmt.Sprintf("%s(...JSON.parse(%s))", function, encoded))
}
