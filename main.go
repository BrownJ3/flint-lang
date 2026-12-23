package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed compiler.js hosted.js style.css runtime/browser.js runtime/native.js runtime/shell.html runtime/source.html runtime/dev.js starter/browser.fl starter/server.fl docs/llms.txt std/browser.fl std/storage.fl std/sqlite.fl std/form.fl std/collection.fl std/http.fl std/json.fl std/time.fl runtime/bootstrap.js compiler/lexer.fl compiler/expressions.fl compiler/program.fl compiler/types.fl runtime/typecheck.js compiler/wasm.fl runtime/codegen.js runtime/stages.json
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
	if err := start(os.Args[1:]); err != nil {
		if !errors.Is(err, errCheckFailed) {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}

func start(args []string) error {
	program, err := os.Executable()
	if err != nil {
		return run(args)
	}
	built, err := readBuiltApp(program)
	if err != nil {
		return err
	}
	if built == nil {
		return run(args)
	}
	if len(args) == 2 && args[0] == "backup" {
		return backupCommand("data", args[1])
	}
	if len(args) != 0 {
		return errors.New("This is a built Flint app. Start it with no arguments. To back up its data, use: backup <new-folder>")
	}
	return serve("data", func(builder *appBuilder) (http.Handler, func(), string, error) {
		app := built.server()
		if err := builder.start(app); err != nil {
			return nil, nil, "", err
		}
		return app, app.workers.close, "The app is running at", nil
	})
}

func run(args []string) error {
	const usage = "Usage:\n  flint new <app-directory>\n  flint run <app-directory>\n  flint dev <app-directory>\n  flint check <app-directory> [--json]\n  flint build <app-directory> [-o <file>] [--target <system>/<processor>]\n  flint backup <app-directory> <new-folder>"
	if len(args) == 3 && args[0] == "backup" {
		return backupCommand(filepath.Join(args[1], "data"), args[2])
	}
	if len(args) > 0 && args[0] == "check" {
		return checkApp(args[1:], os.Stdout, os.Stderr)
	}
	if len(args) > 0 && args[0] == "build" {
		return buildCommand(args[1:], os.Stdout, os.Stderr)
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

	if args[0] == "dev" && os.Getenv("FLINT_HOST") != "" {
		return errors.New("flint dev can show private server code in errors, so it only serves this computer. Unset FLINT_HOST, or use flint run.")
	}
	return serve(filepath.Join(args[1], "data"), func(builder *appBuilder) (http.Handler, func(), string, error) {
		if args[0] == "dev" {
			dev := startDevelopment(args[1], builder)
			return dev, dev.close, "Flint is watching server.fl, browser.fl, and style.css at", nil
		}
		app, err := builder.build(readAppSources(args[1]))
		if err != nil {
			return nil, nil, "", err
		}
		return app, app.workers.close, "Flint is running at", nil
	})
}

// serve opens the port and storage, then answers requests with whatever prepare returns.
func serve(directory string, prepare func(*appBuilder) (http.Handler, func(), string, error)) error {
	// Only this computer can connect unless FLINT_HOST says otherwise, such as 0.0.0.0 on a server.
	host := os.Getenv("FLINT_HOST")
	if host == "" {
		host = "127.0.0.1"
	}
	port := 8787
	if raw := os.Getenv("FLINT_PORT"); raw != "" {
		number, err := strconv.Atoi(raw)
		if err != nil || number < 0 || number > 65535 {
			return errors.New("FLINT_PORT must be from 0 through 65535")
		}
		port = number
	}

	if chosen := os.Getenv("FLINT_DATA_DIR"); chosen != "" {
		directory = chosen
	}
	count := min(16, max(2, runtime.GOMAXPROCS(0)))
	if raw := os.Getenv("FLINT_WORKERS"); raw != "" {
		number, err := strconv.Atoi(raw)
		if err != nil || number < 1 || number > 32 {
			return errors.New("FLINT_WORKERS must be from 1 through 32")
		}
		count = number
	}

	raiseCollectionFloor()
	if err := os.MkdirAll(directory, 0755); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	defer listener.Close()

	builder := appBuilder{directory: directory, count: count}
	defer builder.close()
	handler, stop, message, err := prepare(&builder)
	if err != nil {
		return err
	}
	defer stop()
	guard, err := newSiteGuard(handler, os.Getenv("FLINT_SITE"), os.Getenv("FLINT_HOST") != "")
	if err != nil {
		return err
	}
	fmt.Printf("%s http://%s/\n", message, listener.Addr())
	server := &http.Server{Handler: guard, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 60 * time.Second}
	return serveUntilStopped(server, listener)
}

// heapFloor is never read or written, so it takes address space but no real memory.
var heapFloor []byte

// raiseCollectionFloor lets about 64 MB of garbage build up before a collection. A server that holds
// little data would otherwise collect after every few megabytes, which took a third of its speed.
// Collecting at 50% growth instead of 100% keeps the garbage small when thousands of calls are waiting.
// Setting GOGC chooses the timing yourself.
func raiseCollectionFloor() {
	if os.Getenv("GOGC") == "" {
		heapFloor = make([]byte, 128<<20)
		debug.SetGCPercent(50)
	}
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
	style           string // the app's own style.css, which it may leave out
	readError       string
	missingFile     string
	memory          bool // values in memory on both sides
	serverMemory    bool // values in memory on the server only
	heapStart       int  // tests only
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
	// The server keeps values in memory unless FLINT_VALUES=outside. FLINT_VALUES=memory tries the
	// unfinished browser side too. See docs/plans/values-in-memory.md.
	values := os.Getenv("FLINT_VALUES")
	style, err := os.ReadFile(filepath.Join(dir, "style.css"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return appSources{readError: err.Error(), missingFile: "style.css"}
	}
	return appSources{server: string(server), browser: string(browser), style: string(style), memory: values == "memory", serverMemory: values != "outside"}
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
	if err := builder.start(app); err != nil {
		return nil, err
	}
	return app, nil
}

// start opens the storage a compiled app needs and gets it ready for requests.
func (builder *appBuilder) start(app *runtimeServer) (err error) {
	backend := &storage{directory: builder.directory}
	tables, folders, err := keptRecords(app.image)
	if err != nil {
		return err
	}
	for _, folder := range folders {
		if err := os.MkdirAll(filepath.Join(builder.directory, folder), 0755); err != nil {
			return err
		}
	}
	if app.sqlite {
		if builder.db == nil {
			builder.db, err = openSQLiteRuntime(builder.directory, builder.count, tables...)
		} else {
			err = builder.db.addTables(tables)
		}
		if err == nil && slices.Contains(tables, defaultTable) {
			err = builder.db.takeLoose(builder.directory, folders)
		}
		if err != nil {
			return err
		}
		backend.db = builder.db
	}
	app.workers, err = startRequestWorkers(backend, app.image, builder.count)
	app.image = nil
	return err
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
	library, compilerSources, err := loadCompiler(vm)
	if err != nil {
		return nil, err
	}
	var memory any = sources.memory
	if sources.heapStart > 0 {
		memory = map[string]int{"start": sources.heapStart}
	}
	serverMemory := memory
	if !sources.memory && sources.serverMemory {
		serverMemory = true
	}
	output, err := vm.call("prepareNative", sources.server, sources.browser, library, compilerSources, shippedStages(), memory, serverMemory)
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
	shell := mustEmbed("runtime/shell.html")
	if sources.memory {
		shell = bytes.Replace(shell, []byte(`<div id="app"`), []byte(`<div id="app" data-flint-values="memory"`), 1)
	}
	if sources.style != "" {
		// It comes after Flint's own styles, so its rules win.
		const link = `<link rel="stylesheet" href="/_flint/style.css">`
		shell = bytes.Replace(shell, []byte(link), []byte(link+"\n"+`<link rel="stylesheet" href="/style.css">`), 1)
	}
	assets := map[string]asset{
		"/":                         {shell, "text/html"},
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
	if sources.style != "" {
		assets["/style.css"] = asset{[]byte(sources.style), "text/css"}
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
	if r.URL.Path == "/rpc" {
		app.rpcBatch(w, r)
		return
	}
	if route, ok := strings.CutPrefix(r.URL.Path, "/rpc/"); ok {
		app.rpc(w, r, route)
		return
	}
	file, found := app.assets[r.URL.Path]
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || !found {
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
	payload, ok := readJSON(w, r, maxCallBytes)
	if !ok {
		return
	}
	var args []json.RawMessage
	if err := json.Unmarshal(payload, &args); err != nil || args == nil {
		fail(w, 422, "Send a list of arguments.")
		return
	}
	app.answer(w, r, route, 1, func(ctx context.Context) (rpcReply, error) {
		return app.workers.call(ctx, route, args)
	})
}

// rpcBatch runs the calls of one together block.
func (app *runtimeServer) rpcBatch(w http.ResponseWriter, r *http.Request) {
	payload, ok := readJSON(w, r, maxBatchBytes)
	if !ok {
		return
	}
	calls, status, message := readBatch(payload)
	if status != 0 {
		fail(w, status, message)
		return
	}
	for _, call := range calls {
		if !app.routes[call.route] {
			fail(w, 404, "Flint server function not found.")
			return
		}
	}
	names := make([]string, len(calls))
	for i, call := range calls {
		names[i] = call.route
	}
	app.answer(w, r, strings.Join(names, "+"), len(calls), func(ctx context.Context) (rpcReply, error) {
		return app.workers.batch(ctx, calls)
	})
}

// readJSON checks a call's method, type, and size. It has already replied when ok is false.
func readJSON(w http.ResponseWriter, r *http.Request, limit int64) (payload []byte, ok bool) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		fail(w, 405, "Use POST.")
		return nil, false
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		fail(w, 415, "Send application/json.")
		return nil, false
	}

	payload, err = io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var sizeError *http.MaxBytesError
		if errors.As(err, &sizeError) {
			fail(w, 413, "Request is too large.")
		} else {
			fail(w, 400, "Could not read the request.")
		}
		return nil, false
	}
	if !json.Valid(payload) {
		fail(w, 400, "Send valid JSON.")
		return nil, false
	}
	return payload, true
}

// answer runs calls for one visitor and sends their reply. A failure goes in the log with the same number
// that the visitor sees.
func (app *runtimeServer) answer(w http.ResponseWriter, r *http.Request, name string, calls int, run func(context.Context) (rpcReply, error)) {
	started, id := time.Now(), w.Header().Get("X-Request-Id")
	number := ""
	if id != "" {
		number = " Request number: " + id + "."
	}
	guests := &app.workers.visitors
	address := guests.address(r)
	guest, welcome := guests.enter(address, calls, cap(app.workers.cpu))
	if !welcome {
		failures.refused(http.StatusTooManyRequests, fmt.Errorf("one address already has %d calls running. Behind a proxy, set FLINT_VISITOR_HEADER", maxVisitorCalls))
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusTooManyRequests, "Too many requests at once. Try again shortly.")
		return
	}
	defer guests.leave(address, calls)
	ctx := r.Context()
	if guest != nil {
		ctx = context.WithValue(ctx, visitorContextKey{}, guest)
	}
	reply, err := run(ctx)
	if errors.Is(err, errRuntimeBusy) {
		failures.refused(http.StatusServiceUnavailable, err)
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusServiceUnavailable, "Flint is busy. Try again shortly.")
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		failures.call(id, name, http.StatusGatewayTimeout, started, err)
		fail(w, http.StatusGatewayTimeout, "Flint request timed out."+number)
		return
	}
	if err != nil {
		// A visitor who left can't read the reply, and nothing went wrong here.
		if r.Context().Err() == nil {
			failures.call(id, name, 500, started, err)
		}
		fail(w, 500, "Flint could not handle the request."+number)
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
