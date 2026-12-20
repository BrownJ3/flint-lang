# Flint runtime reference

A Flint app has two entry files. `browser.fl` defines `mount()` and can import browser bindings. `server.fl` declares shared types and helpers and exposes endpoints with `server fn`. The browser receives types, endpoint signatures, and the helper functions that `browser.fl` calls or names as event handlers, directly or through another helper. It can call the endpoints as typed functions. Endpoint bodies, storage imports, comments, and other helpers stay on the server. The browser entry points `mount`, `mount_failed`, `submit_form`, `submit_failed`, and `collection_row` are always sent, so define them in `browser.fl`. During `flint dev`, the local preview can show the `server.fl` line that caused a build error. Anything in `browser.fl`, or in a helper it calls, is public, so keep secrets out of both.

The standalone macOS runtime uses JavaScriptCore to bootstrap the compiler and wazero to execute server WebAssembly. Go provides HTTP and storage bindings. The browser adapter requires WebAssembly JavaScript Promise Integration for server calls. Chrome on Apple silicon is the verified environment.

The launcher builds `bin/flint` if it is missing. To rebuild it after changing the runtime, run `go build -trimpath -o bin/flint .` with Go and the macOS command line tools. The executable can run from another compatible Mac with the two application source files.

Use `FLINT_PORT` to override the default port of 8787 and `FLINT_DATA_DIR` to override the app's `data/` directory. The runtime binds to localhost.

## Live reload

Run `./flint dev <app-directory>` to rebuild when `browser.fl` or `server.fl` changes. Valid builds reload the browser. During a compile error, the preview shows the diagnostic over the last working build and resumes after you save a fix. The same data directory serves every build. The preview reloads the page, so submit any in-progress form before editing its source. Use `flint run` to serve a fixed build.

## Check an app

Run `./flint check feedback` for a diagnostic with a source excerpt and caret, or use `./flint check feedback --json` in scripts. The JSON result contains `ok` and a `diagnostics` array. Locations use 1-based UTF-16 columns and an exclusive `end_column`. A command or runtime error without a source token uses zero for the location fields. The compiler stops at the first error. A successful check exits 0 and leaves the app directory and storage untouched.

The [agent reference](llms.txt) includes the language, standard library, and a complete app. `flint new` copies it into the new project as `AGENTS.md`.

## Local bindings

Use `let name = value` for an immutable local. Use `var name = value` when the code needs to update it. An assignment such as `name = next` requires an existing `var` of the same type. Function parameters are immutable.

A binding is visible after its initializer in the block that declares it and in nested blocks. A declaration cannot reuse a visible local, parameter, or list name. Sibling blocks can use the same name independently. Prefer an `if` expression such as `let heading = if editing { "Edit issue" } else { "New issue" }` when choosing a value.

For existing code, add `let` to each first assignment and use `var` for any local that changes later. A frame list is declared with `let`. The list operations and field updates on iteration items can still change the list contents.

## Concurrent requests

Flint compiles the server app once. Each request runs in an isolated WebAssembly instance and holds an execution slot while computing. Server storage calls release the slot while waiting for I/O, then resume the same request. Flint code uses ordinary function calls. Browser calls also suspend while waiting for the server. Set `FLINT_WORKERS` to override the default of two to four execution slots. The runtime admits up to five requests per slot, including suspended requests. A full queue or a wait of more than 250 ms for an initial slot returns HTTP 503.

SQLite uses write-ahead logging, separate read connections, and one writer. Reads can proceed while writes wait for the writer. A handler error ends that request. Requests have a five-second execution deadline after admission, and a canceled request waiting for the writer leaves the queue. A write that has already entered SQLite can still commit after cancellation. The runtime does not automatically replay requests.

## Runtime bindings

`link` and `attribute` refuse `javascript:` URLs in `href`, `src`, `action`, and `formaction`. They remove the attribute and return `false`, so a link with a saved script URL appears as plain text.

In browser code, write `import std.browser` to use DOM and event functions such as `element`, `set_text`, `on_submit`, and `document_title`. The definitions are in [std/browser.fl](../std/browser.fl).

For a typed browser form, import `std.form[MyRecord]`. The compiler generates `MyRecordLabels` with one string label per member in declaration order. Pass those labels to `bind_form(parent, id, labels, button_text)`. The runtime renders the controls and passes a `MyRecord` to `fn submit_form(input: MyRecord) -> Bool`. This prototype binds one record type per page and supports `String`, `Int`, `Float`, and `Bool` fields. [The feedback walkthrough](../feedback/README.md#add-a-required-field) shows what happens when the record changes.

For a list with editing, import `std.collection[Entry]` alongside `std.browser` and a typed form. The entry needs `id: String` and `draft` of the form's record type. Define `fn collection_row(parent: String, entry: Entry) -> Bool` to render one row. The library provides `collection_render` for the list, `collection_open` to populate the selected record, and `collection_after_save` to clear a create form or refill an edit form. The app owns the list query and save handler. See [Flint Issues](../issues/README.md).

On the server, write `import std.storage[MyRecord]` once per app, using the record type you want to persist. It provides `new_id`, `utc_now`, and storage functions:

- `storage_exists(key: String) -> Bool` checks for a saved record by key without reading the list.
- `storage_write(key: String, record: MyRecord) -> Bool` saves one JSON record atomically under an app-local key.
- `storage_list(defaults: MyRecord, sort_field: String, legacy_sort_field: String) -> Array[MyRecord]` reads records, fills missing fields from the template, and optionally sorts descending by a string field. Pass empty strings to omit sorting or the legacy field alias. Storage uses one directory per app.

The declarations live in [std/storage.fl](../std/storage.fl). An `extern fn` declaration is still available when defining new host bindings.

On the server, `import std.sqlite[MyRecord]` opens an embedded SQLite database at `data/app.sqlite3` by default. One app database stores one imported record type. Flint creates the `records` table with an `id` text primary key and a `record` JSON text column. The first startup imports legacy JSON records from the same directory in one transaction and keeps the original files.

- `sqlite_exists(key: String) -> Bool` checks the key. `sqlite_save(key: String, record: MyRecord) -> Bool` inserts or updates a record. Both bind the key as a parameter.
- `sqlite_get(key: String) -> Array[MyRecord]` reads a record by key and returns an empty array when the key is absent.
- `sqlite_update(key: String, version_field: String, expected: String, record: MyRecord) -> Bool` updates an existing record atomically if its version field matches the expected string. The replacement record must carry a new version string. A stale or missing record returns `false`.
- `sqlite_query(sql: String) -> Array[MyRecord]` runs a read-only SQL statement that returns a single JSON column of records. Use app-defined SQL such as `SELECT record FROM records WHERE json_extract(record, '$.draft.closed') = 0`. Use `sqlite_query_params(sql: String, params: Array[String]) -> Array[MyRecord]` to bind text values separately from the SQL. Use `sqlite_params(value)` for the first value and `sqlite_bind(params, value)` to return a new array with one more value. The array is bound in order to placeholders such as `?1` and `?2`. Keep the SQL fixed in the app and pass user-entered strings as values.
- `new_id()` and `utc_now()` are available with the SQLite import.

See [std/sqlite.fl](../std/sqlite.fl) and [the issue tracker’s server](../issues/server.fl).

A server function can return any hosted Flint value. A record with an integer `status` field can select the HTTP status for its JSON response.
