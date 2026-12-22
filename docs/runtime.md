# Flint runtime reference

A Flint app has two entry files. `browser.fl` defines `mount()` and can import browser bindings. `server.fl` declares shared types and helpers and exposes endpoints with `server fn`. The browser receives types, endpoint signatures, and the helper functions that `browser.fl` calls or names as event handlers, directly or through another helper. It can call the endpoints as typed functions. Endpoint bodies, storage imports, comments, and other helpers stay on the server. The browser entry points `mount`, `mount_failed`, `submit_form`, `submit_failed`, and `collection_row` are always sent, so define them in `browser.fl`. During `flint dev`, the local preview can show the `server.fl` line that caused a build error. Anything in `browser.fl`, or in a helper it calls, is public, so keep secrets out of both.

The runtime is one Go program with no C code. It runs the compiler with goja, a JavaScript engine written in Go, and server WebAssembly with wazero. Go provides HTTP and storage bindings. The browser adapter requires WebAssembly JavaScript Promise Integration for server calls. Pages have been tested in Chrome on a Mac.

The launcher builds `bin/flint` if it is missing. To rebuild it after changing the runtime, run `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/flint .`. The file runs on any computer with the same system and processor.

Use `FLINT_PORT` to override the default port of 8787 and `FLINT_DATA_DIR` to override the app's `data/` directory. Only this computer can connect unless you set `FLINT_HOST`, such as `FLINT_HOST=0.0.0.0` in a container. Flint has no login support yet, so anyone who can reach that address can use the app. `flint dev` refuses `FLINT_HOST`, because its error messages can show private server code.

## Build one file

`./flint build <app-directory>` makes a single program with the compiled app inside. Name it with `-o`, or it becomes `<app-directory>-app`. It replaces an earlier build with that name but no other file. The computer that runs it needs no Flint, Go, or sources. Start it with no arguments. It uses the same settings as `flint run` and keeps its data in `data/` in the folder you start it from.

To build for another system, make Flint for that system once, then name it as the target:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o bin/flint-linux-amd64 .
./flint build my-app --target linux/amd64
```

On a Mac, a built app runs but fails strict signature checks, because the app is added after the program was signed. Sign and package it another way before giving it to other Mac users.

## Windows

The automatic tests pass on Windows, but nobody has used Flint by hand there yet. The `flint` launcher is a shell script, so build and run the program directly:

```sh
go build -trimpath -o bin/flint.exe .
bin/flint.exe dev feedback
```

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

Flint compiles the server app once. Each request runs in an isolated WebAssembly instance and holds an execution slot while computing. Storage calls and requests to other services release the slot while they wait, then resume the same request. At most 64 file operations from `std.storage` run at once, and the rest wait their turn. Flint code uses ordinary function calls. Browser calls also suspend while waiting for the server. Set `FLINT_WORKERS` to override the default of one execution slot per CPU core, from two to sixteen. The runtime admits up to 16,384 requests at once, including suspended requests. A batch counts as one request for each call it runs at once. A full server or a wait of more than 250 ms for an initial slot returns HTTP 503.

Each request may use up to 256 MB of WebAssembly memory for its records, lists, and text, plus 256 MB for nested calls. Flint has no garbage collector. A request's memory is freed when it ends, and loops reuse space as they go: when a turn of a `while` or `for` loop assigns no text, record, choice, list, or optional value to a variable from outside the loop, the next turn uses the same space again. So a loop that only counts or adds up can run as long as the deadline allows. A loop that builds a list or a text keeps what every turn made until the request ends.

Building a long text by adding to its end shares one buffer, so `out = out + row` copies each row once or a few times. Adding to the front copies the whole text at every step, so a few thousand rows can reach the limit. Text written in the app itself is copied into every request's memory, so it's best to keep more than about 64 KB of it in storage instead. A small waiting request costs the server about 100 KB in all, including its connection. All requests together may add up to 2 GB beyond their first 64 KB of memory and first 32 KB of nested calls. The limit doesn't count connections, request bodies, or the temporary copies made while reading and writing JSON. Near that limit the server returns 503 to new requests, and a running request that needs more fails with a server error.

A request has five seconds. Compiled code can't be interrupted, so the compiler adds a countdown to every loop and function, and the server checks the deadline each time it runs out. Loops take from the countdown 64 turns at a time. Copying or comparing a lot of data counts as extra steps. Sending the reply has its own limit of 60 seconds, so a browser on a very slow connection can lose a reply of many megabytes partway.

The server keeps text, records, choices, and lists in WebAssembly memory. `FLINT_VALUES=outside` returns to the older path, which admits only five requests per slot and doesn't check the deadline during recursion without loops. The server also collects garbage less often than Go's default, which costs up to about 64 MB. Set `GOGC` to choose that yourself.

`POST /rpc/<name>` runs one server function. `POST /rpc` runs up to 16 independent calls, as many at once as there are execution slots, sent as `[["name", [arguments]], ...]`, and replies with a list of their results in the same order. A busy server turns the whole batch away before any call runs. After that, its calls wait for slots and share one five-second deadline. If a call fails or the deadline passes, the others are told to stop and the failure is the reply, but anything already saved stays saved. Each call takes up to 16 KB of arguments, and all the results together up to 64 MB. The browser doesn't send batches yet ([plan](plans/together.md)).

SQLite uses write-ahead logging, separate read connections, and one writer. Reads can proceed while writes wait for the writer. A handler error ends that request. Requests have a five-second execution deadline after admission, and a canceled request waiting for the writer leaves the queue. A write that has already entered SQLite can still commit after cancellation. The runtime does not automatically replay requests.

## Runtime bindings

`link` and `attribute` refuse `javascript:` URLs in `href`, `src`, `action`, and `formaction`. They remove the attribute and return `false`, so a link with a saved script URL appears as plain text.

In browser code, write `import std.browser` to use DOM and event functions such as `element`, `set_text`, `on_submit`, and `document_title`. The definitions are in [std/browser.fl](../std/browser.fl).

For a typed browser form, import `std.form[MyRecord]`. The compiler generates `MyRecordLabels` with one string label per member in declaration order. Pass those labels to `bind_form(parent, id, labels, button_text)`. The runtime renders the controls and passes a `MyRecord` to `fn submit_form(input: MyRecord) -> Bool`. This prototype binds one record type per page and supports `String`, `Int`, `Float`, and `Bool` fields. `String?`, `Int?`, and `Float?` fields may be left blank, which gives `none`. [The feedback walkthrough](../feedback/README.md#add-a-required-field) shows what happens when the record changes.

For a list with editing, import `std.collection[Entry]` alongside `std.browser` and a typed form. The entry needs `id: String` and `draft` of the form's record type. Define `fn collection_row(parent: String, entry: Entry) -> Bool` to render one row. The library provides `collection_render` for the list, `collection_open` to populate the selected record, and `collection_after_save` to clear a create form or refill an edit form. The app owns the list query and save handler. See [Flint Issues](../issues/README.md).

On the server, write `import std.storage[MyRecord]` once per app, using the record type you want to persist. It provides `new_id`, `utc_now`, and storage functions:

- `storage_exists(key: String) -> Bool` checks for a saved record by key without reading the list.
- `storage_write(key: String, record: MyRecord) -> Bool` saves one JSON record atomically under an app-local key.
- `storage_list(defaults: MyRecord, sort_field: String, legacy_sort_field: String) -> Array[MyRecord]` reads records, fills missing fields from the template, and optionally sorts descending by a string field. Pass empty strings to omit sorting or the legacy field alias. Storage uses one directory per app.

The declarations live in [std/storage.fl](../std/storage.fl). An `extern fn` declaration is still available when defining new host bindings.

On the server, `import std.sqlite[MyRecord]` opens an embedded SQLite database at `data/app.sqlite3` by default. One app database stores one imported record type. Flint creates the `records` table with an `id` text primary key and a `record` JSON text column. The first startup imports legacy JSON records from the same directory in one transaction and keeps the original files.

- `sqlite_exists(key: String) -> Bool` checks the key. `sqlite_save(key: String, record: MyRecord) -> Bool` inserts or updates a record. Both bind the key as a parameter.
- `sqlite_find(key: String) -> MyRecord?` reads a record by key and returns `none` when the key is absent. `sqlite_get(key: String) -> Array[MyRecord]` does the same with a list.
- `sqlite_update(key: String, version_field: String, expected: String, record: MyRecord) -> Bool` updates an existing record atomically if its version field matches the expected string. The replacement record must carry a new version string. A stale or missing record returns `false`.
- `sqlite_query(sql: String) -> Array[MyRecord]` runs a read-only SQL statement that returns a single JSON column of records. Use app-defined SQL such as `SELECT record FROM records WHERE json_extract(record, '$.draft.closed') = 0`. Use `sqlite_query_params(sql: String, params: Array[String]) -> Array[MyRecord]` to bind text values separately from the SQL. Use `sqlite_params(value)` for the first value and `sqlite_bind(params, value)` to return a new array with one more value. The array is bound in order to placeholders such as `?1` and `?2`. Keep the SQL fixed in the app and pass user-entered strings as values.
- `new_id()` and `utc_now()` are available with the SQLite import.

To add a field to a record that already has saved rows, make it optional. Old rows read as `none`. `flint check` can't see saved data, so a new required field passes the check and then every old row fails to load.

See [std/sqlite.fl](../std/sqlite.fl) and [the issue tracker’s server](../issues/server.fl).

### Calling other services

On the server, write `import std.http` to call another service:

```flint
import std.http
import std.json[Forecast]

type Forecast {
  city: String
  high: Float
}

choice ForecastResult {
  ready: Forecast
  unavailable: String
}

server fn forecast(city: String) -> ForecastResult {
  match http_get("https://weather.example/today?city=" + url_encode(city)) {
    received(reply) {
      match forecast_from_json(reply.body) {
        some(forecast) { ready(forecast) }
        none { unavailable("The weather service sent something unexpected.") }
      }
    }
    no_reply(reason) { unavailable("The weather service isn't answering.") }
  }
}
```

- `http_get(url: String) -> HttpResult` and `http_post(url: String, body: String) -> HttpResult` make a request. A body is sent as JSON.
- `http_send(method: String, url: String, headers: Array[HttpHeader], body: String) -> HttpResult` also sets headers, such as `[HttpHeader("Authorization", "Bearer " + secret("WEATHER_KEY"))]`.
- `HttpResult` is `received` or `no_reply`. `received` holds an `HttpReply` with the `code` and `body`, even for codes such as 404 and 500. Both types stay on the server, so copy what the page needs into a record of your own. `no_reply` holds the reason: `timeout`, `unreachable`, `private address`, `too large`, `bad address`, or `bad request`.
- `url_encode(value: String) -> String` makes a value safe to put in an address.
- `secret(name: String) -> String` reads a key from the server's environment. If it isn't set, the call fails and the server's log names it. Browser code can't call it. Don't return a key from a server function.

`import std.json[Forecast]` adds `forecast_from_json(text: String) -> Forecast?` and `forecast_to_json(value: Forecast) -> String`. A record named `DayPlan` gets `day_plan_from_json`. Import it once for each record you need. Reading returns `none` when the text isn't JSON, is over 1 MB, or doesn't fit the type. Extra fields are ignored. A field the service may leave out or send as null needs an optional type, such as `high: Float?`. An `Int` holds up to 2,147,483,647, so a service's larger numbers don't fit.

`import std.time` adds `wait_ms(ms: Int) -> Bool`, which waits without using the processor.

These limits apply:

- **Time:** a request stops after 3 seconds, or sooner if the call's own five seconds are nearly up. Redirects count toward it.
- **Size:** a reply over 1 MB is `too large`.
- **Connections:** at most 1,024 requests to one service, and 16,384 to all of them, run at once. The rest wait within their 3 seconds.
- **Private addresses:** requests to this computer or a private network are refused, so an address typed by a user can't reach them. This includes the computer's own public addresses and its neighbors on the same IPv6 network. It can't recognize a public address that a cloud provider or router forwards to this computer. The check uses the address the name really leads to, on every connection, including redirects. To let an app call its own internal service, list it in `FLINT_HTTP_ALLOW`, such as `FLINT_HTTP_ALLOW=localhost:9000,billing.internal`. A name without a port allows every port. Proxy settings are ignored.
- **Redirects:** `http_get` follows up to five. Headers you set are dropped when a redirect leads to another service. A redirect after sending a body isn't followed, and arrives as the reply.

To make several requests at the same time, put them in a [`together` block](language.md#call-several-server-functions-with-together). [Compare packages](../examples/packages/server.fl) does this.

A server function can return any hosted Flint value. A record with an integer `status` field can select the HTTP status for its JSON response.
