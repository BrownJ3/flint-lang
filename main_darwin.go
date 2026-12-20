package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

//go:embed compiler.js hosted.js style.css runtime/browser.js runtime/native.js runtime/shell.html runtime/source.html runtime/dev.js starter/browser.fl starter/server.fl docs/llms.txt std/browser.fl std/storage.fl std/sqlite.fl std/form.fl std/collection.fl runtime/bootstrap.js compiler/lexer.fl compiler/expressions.fl compiler/program.fl compiler/types.fl runtime/typecheck.js compiler/wasm.fl runtime/codegen.js
var files embed.FS

type asset struct {
	body []byte
	mime string
}

type runtimeServer struct {
	workers *requestWorkers
	image   json.RawMessage
	routes  map[string]bool
	assets  map[string]asset
	sqlite  bool
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		if !errors.Is(err, errCheckFailed) {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	const usage = "Usage:\n  flint new <app-directory>\n  flint run <app-directory>\n  flint dev <app-directory>\n  flint check <app-directory> [--json]"
	if len(args) > 0 && args[0] == "check" {
		return checkApp(args[1:], os.Stdout, os.Stderr)
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Println(usage)
		return nil
	}
	if len(args) != 2 || (args[0] != "new" && args[0] != "run" && args[0] != "dev") {
		return errors.New(usage)
	}
	if args[0] == "new" {
		if err := newApp(args[1]); err != nil {
			return err
		}
		fmt.Printf("Created %s with browser.fl, server.fl, and AGENTS.md.\n", args[1])
		return nil
	}

	port := 8787
	if raw := os.Getenv("FLINT_PORT"); raw != "" {
		number, err := strconv.Atoi(raw)
		if err != nil || number < 0 || number > 65535 {
			return errors.New("FLINT_PORT must be from 0 through 65535")
		}
		port = number
	}

	directory := os.Getenv("FLINT_DATA_DIR")
	if directory == "" {
		directory = filepath.Join(args[1], "data")
	}
	count := min(4, max(2, runtime.GOMAXPROCS(0)))
	if raw := os.Getenv("FLINT_WORKERS"); raw != "" {
		number, err := strconv.Atoi(raw)
		if err != nil || number < 1 || number > 32 {
			return errors.New("FLINT_WORKERS must be from 1 through 32")
		}
		count = number
	}

	if err := os.MkdirAll(directory, 0755); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	defer listener.Close()

	builder := appBuilder{directory: directory, count: count}
	defer builder.close()
	var handler http.Handler
	if args[0] == "dev" {
		dev := startDevelopment(args[1], &builder)
		defer dev.close()
		handler = dev
		fmt.Printf("Flint is watching server.fl and browser.fl at http://%s/\n", listener.Addr())
	} else {
		app, err := builder.build(readAppSources(args[1]))
		if err != nil {
			return err
		}
		defer app.workers.close()
		handler = app
		fmt.Printf("Flint is running at http://%s/\n", listener.Addr())
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	err = server.Serve(listener)
	_ = server.Shutdown(context.Background())
	return err
}

func mustEmbed(path string) []byte {
	bytes, err := files.ReadFile(path)
	if err != nil {
		panic(err)
	}
	return bytes
}

type appSources struct {
	server, browser string
	readError       string
	missingFile     string
}

func readAppSources(dir string) appSources {
	server, err := os.ReadFile(filepath.Join(dir, "server.fl"))
	if err != nil {
		return appSources{readError: err.Error(), missingFile: "server.fl"}
	}
	browser, err := os.ReadFile(filepath.Join(dir, "browser.fl"))
	if err != nil {
		return appSources{readError: err.Error(), missingFile: "browser.fl"}
	}
	return appSources{server: string(server), browser: string(browser)}
}

type appBuilder struct {
	directory string
	count     int
	db        *sqliteRuntime
}

func (builder *appBuilder) build(sources appSources) (*runtimeServer, error) {
	vm := startEngine()
	app, err := prepareSources(vm, sources)
	vm.close()
	if err != nil {
		return nil, err
	}

	backend := &storage{directory: builder.directory}
	if app.sqlite {
		if builder.db == nil {
			builder.db, err = openSQLiteRuntime(builder.directory, builder.count)
			if err != nil {
				return nil, err
			}
		}
		backend.db = builder.db
	}
	app.workers, err = startRequestWorkers(backend, app.image, builder.count)
	if err != nil {
		return nil, err
	}
	app.image = nil
	return app, nil
}

func (builder *appBuilder) close() {
	if builder.db != nil {
		builder.db.close()
	}
}

type linkedApp struct {
	Shared     string
	Routes     []string
	SQLite     bool
	Image      json.RawMessage
	Diagnostic *buildDiagnostic
}

func compileSources(vm *engine, sources appSources) (*linkedApp, error) {
	if sources.readError != "" {
		return nil, &buildDiagnostic{File: sources.missingFile, Severity: "error", Message: sources.readError}
	}
	for _, script := range []string{"compiler.js", "hosted.js", "runtime/bootstrap.js", "runtime/typecheck.js", "runtime/codegen.js", "runtime/native.js"} {
		if _, err := vm.eval(string(mustEmbed(script))); err != nil {
			return nil, fmt.Errorf("%s: %w", script, err)
		}
	}

	library := map[string]string{
		"browser":    string(mustEmbed("std/browser.fl")),
		"storage":    string(mustEmbed("std/storage.fl")),
		"sqlite":     string(mustEmbed("std/sqlite.fl")),
		"collection": string(mustEmbed("std/collection.fl")),
		"form":       string(mustEmbed("std/form.fl")),
	}
	compilerSources := map[string]string{
		"lexer":       string(mustEmbed("compiler/lexer.fl")),
		"expressions": string(mustEmbed("compiler/expressions.fl")),
		"program":     string(mustEmbed("compiler/program.fl")),
		"types":       string(mustEmbed("compiler/types.fl")),
		"wasm":        string(mustEmbed("compiler/wasm.fl")),
	}
	output, err := vm.call("prepareNative", sources.server, sources.browser, library, compilerSources)
	if err != nil {
		return nil, err
	}
	var linked linkedApp
	if err := json.Unmarshal([]byte(output), &linked); err != nil {
		return nil, err
	}
	if linked.Diagnostic != nil {
		return nil, linked.Diagnostic
	}
	return &linked, nil
}

func prepareSources(vm *engine, sources appSources) (*runtimeServer, error) {
	linked, err := compileSources(vm, sources)
	if err != nil {
		return nil, err
	}
	assets := map[string]asset{
		"/":                         {mustEmbed("runtime/shell.html"), "text/html"},
		"/server.fl":                {[]byte(linked.Shared), "text/plain"},
		"/browser.fl":               {[]byte(sources.browser), "text/plain"},
		"/_flint/compiler.js":       {mustEmbed("compiler.js"), "text/javascript"},
		"/_flint/hosted.js":         {mustEmbed("hosted.js"), "text/javascript"},
		"/_flint/browser.js":        {mustEmbed("runtime/browser.js"), "text/javascript"},
		"/_flint/style.css":         {mustEmbed("style.css"), "text/css"},
		"/_flint/bootstrap.js":      {mustEmbed("runtime/bootstrap.js"), "text/javascript"},
		"/_flint/codegen.js":        {mustEmbed("runtime/codegen.js"), "text/javascript"},
		"/_flint/wasm.fl":           {mustEmbed("compiler/wasm.fl"), "text/plain"},
		"/_flint/typecheck.js":      {mustEmbed("runtime/typecheck.js"), "text/javascript"},
		"/_flint/types.fl":          {mustEmbed("compiler/types.fl"), "text/plain"},
		"/_flint/program.fl":        {mustEmbed("compiler/program.fl"), "text/plain"},
		"/_flint/expressions.fl":    {mustEmbed("compiler/expressions.fl"), "text/plain"},
		"/_flint/lexer.fl":          {mustEmbed("compiler/lexer.fl"), "text/plain"},
		"/_flint/std/collection.fl": {mustEmbed("std/collection.fl"), "text/plain"},
		"/_flint/std/form.fl":       {mustEmbed("std/form.fl"), "text/plain"},
		"/_flint/std/browser.fl":    {mustEmbed("std/browser.fl"), "text/plain"},
	}
	for _, view := range []struct {
		url, title, description, file, raw, source string
	}{
		{"/source/browser", "Browser code", "The page is built in Flint. Start with the form, then follow the submit handler and the two possible responses.", "browser.fl", "/browser.fl", sources.browser},
		{"/source/server", "Server contract", "The browser can see shared types, validation, and endpoint signatures. Server implementations stay in the local server.fl file.", "server.fl", "/server.fl", linked.Shared},
	} {
		page, err := sourcePage(vm, view.title, view.description, view.file, view.raw, view.source)
		if err != nil {
			return nil, err
		}
		assets[view.url] = asset{page, "text/html"}
	}

	routes := make(map[string]bool, len(linked.Routes))
	for _, route := range linked.Routes {
		routes[route] = true
	}
	return &runtimeServer{routes: routes, assets: assets, sqlite: linked.SQLite, image: linked.Image}, nil
}

func (app *runtimeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if route, ok := strings.CutPrefix(r.URL.Path, "/rpc/"); ok {
		app.rpc(w, r, route)
		return
	}
	file, found := app.assets[r.URL.Path]
	if r.Method != http.MethodGet || !found {
		fail(w, 404, "Page not found.")
		return
	}
	w.Header().Set("Content-Type", file.mime+"; charset=utf-8")
	w.Write(file.body)
}

func (app *runtimeServer) rpc(w http.ResponseWriter, r *http.Request, route string) {
	if !app.routes[route] {
		fail(w, 404, "Flint server function not found.")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		fail(w, 405, "Use POST.")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		fail(w, 415, "Send application/json.")
		return
	}

	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
	if err != nil {
		var sizeError *http.MaxBytesError
		if errors.As(err, &sizeError) {
			fail(w, 413, "Request is too large.")
		} else {
			fail(w, 400, "Could not read the request.")
		}
		return
	}
	if !json.Valid(payload) {
		fail(w, 400, "Send valid JSON.")
		return
	}
	var args []json.RawMessage
	if err := json.Unmarshal(payload, &args); err != nil || args == nil {
		fail(w, 422, "Send a list of arguments.")
		return
	}
	reply, err := app.workers.call(r.Context(), route, args)
	if errors.Is(err, errRuntimeBusy) {
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusServiceUnavailable, "Flint is busy. Try again shortly.")
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		fail(w, http.StatusGatewayTimeout, "Flint request timed out.")
		return
	}
	if err != nil {
		log.Print(err)
		fail(w, 500, "Flint could not handle the request.")
		return
	}
	if reply.Typed {
		w.Header().Set("X-Flint-Result", "1")
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(reply.Status)
	w.Write(reply.Result)
}

func fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"message": message})
}
