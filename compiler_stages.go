package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

var compilerScripts = []string{"compiler.js", "hosted.js", "runtime/bootstrap.js", "runtime/typecheck.js", "runtime/codegen.js", "runtime/native.js"}

// stageFile is runtime/stages.json: the parts of the compiler written in Flint, already compiled.
type stageFile struct {
	Sources string          // what the stages were built from
	Stages  json.RawMessage // see buildStages in runtime/native.js
}

// loadCompiler runs the compiler's scripts and returns the Flint sources it needs.
func loadCompiler(vm *engine) (library, compilerSources map[string]string, err error) {
	for _, script := range compilerScripts {
		if _, err := vm.eval(string(mustEmbed(script))); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", script, err)
		}
	}
	library, compilerSources = map[string]string{}, map[string]string{}
	for _, name := range []string{"browser", "storage", "sqlite", "collection", "form", "http", "json", "time"} {
		library[name] = string(mustEmbed("std/" + name + ".fl"))
	}
	for _, name := range []string{"lexer", "expressions", "program", "types", "wasm"} {
		compilerSources[name] = string(mustEmbed("compiler/" + name + ".fl"))
	}
	return library, compilerSources, nil
}

func stageSources() string {
	hash := sha256.New()
	for _, name := range append(append([]string{}, compilerScripts...), "compiler/lexer.fl", "compiler/expressions.fl", "compiler/program.fl", "compiler/types.fl", "compiler/wasm.fl",
		"std/browser.fl", "std/storage.fl", "std/sqlite.fl", "std/collection.fl", "std/form.fl", "std/http.fl", "std/json.fl", "std/time.fl") {
		content := sha256.Sum256(mustEmbed(name))
		hash.Write(content[:])
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// shippedStages returns the stages Flint ships with. While someone is changing the compiler they can be
// out of date. Then it returns null, and the compiler builds itself first, which takes about two seconds.
func shippedStages() json.RawMessage {
	var file stageFile
	if json.Unmarshal(mustEmbed("runtime/stages.json"), &file) != nil || file.Sources != stageSources() {
		return json.RawMessage("null")
	}
	return file.Stages
}

func buildStages() ([]byte, error) {
	vm := startEngine()
	defer vm.close()
	library, compilerSources, err := loadCompiler(vm)
	if err != nil {
		return nil, err
	}
	stages, err := vm.call("(...sources) => JSON.stringify(buildStages(...sources).stages)", library, compilerSources)
	if err != nil {
		return nil, err
	}
	file, err := json.Marshal(stageFile{Sources: stageSources(), Stages: json.RawMessage(stages)})
	return append(file, '\n'), err
}
