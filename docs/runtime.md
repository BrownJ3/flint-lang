# Flint runtime reference

A Flint app has two entry files. `browser.fl` defines `mount()` and can import browser bindings. `server.fl` declares shared types and helpers and exposes endpoints with `server fn`. The browser receives types, endpoint signatures, and the helper functions that `browser.fl` calls or names as event handlers without parameters, directly or through another helper. It can call the endpoints as typed functions. Endpoint bodies, storage imports, comments, and other helpers stay on the server. The browser entry points `mount`, `mount_failed`, `submit_form`, `submit_failed`, and `collection_row` are always sent, so define them in `browser.fl`. During `flint dev`, the local preview can show the `server.fl` line that caused a build error. Anything in `browser.fl`, or in a helper it calls, is public, so keep secrets out of both.

The runtime is one Go program with no C code. It runs the compiler with goja, a JavaScript engine written in Go, and server WebAssembly with wazero. Go provides HTTP and storage bindings. The browser adapter requires WebAssembly JavaScript Promise Integration for server calls. Pages have been tested in Chrome on a Mac.

The launcher builds `bin/flint` if it is missing. To rebuild it after changing the runtime, run `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/flint .`. The file runs on any computer with the same system and processor.

Use `FLINT_PORT` to override the default port of 8787 and `FLINT_DATA_DIR` to override the app's `data/` directory. Only this computer can connect unless you set `FLINT_HOST`, such as `FLINT_HOST=0.0.0.0` in a container. Flint has no login support yet, so anyone who can reach that address can use the app. [Run an app on a server](#run-an-app-on-a-server) lists the other settings. `flint dev` refuses `FLINT_HOST`, because its error messages can show private server code.

## Run an app on a server

| Setting | What it does |
| --- | --- |
| `FLINT_SITE` | The app's own names, such as `app.example.com,www.example.com`. Other names get a 421 reply. Set it whenever the app has a name. |
| `FLINT_VISITOR_HEADER` | The header where your proxy puts the visitor's address, such as `X-Forwarded-For`, `CF-Connecting-IP`, or `Fly-Client-IP`. Flint uses the last address in it. Set it only when every request comes through that proxy, because a visitor could otherwise invent an address. |
| `FLINT_MEMORY` | The megabytes that all calls together may use, from 64. The default is 2048, or half of a container's memory limit when that is less. |
| `FLINT_WORKERS` | How many calls compute at once, from 1 to 32. The default is one for each processor core, from 2 to 16. |

**Names.** Without `FLINT_SITE`, an app that only this computer can reach answers to `localhost` and to plain addresses, so a proxy on the same computer that passes its own name along needs `FLINT_SITE`. With `FLINT_HOST` set and no `FLINT_SITE`, the app answers to any name, and another website could point its own name at it.

**Other websites.** A page on another site can't call the app. The browser says where a request came from, and Flint refuses those with 403. Programs such as `curl` aren't affected. Without HTTPS, browsers don't say, so Flint compares names instead. If a proxy changes the name or drops the port, set `FLINT_SITE`.

**Headers.** Pages can only run Flint's own scripts, and other sites can't show the app in a frame. Pictures, sound, and frames from other sites still work. Flint doesn't handle HTTPS, so put a proxy in front of it and add `Strict-Transport-Security` there.

**Health.** `GET /healthz` replies `ok` without running any app code.

**Stopping.** After SIGTERM or Ctrl+C, Flint takes no new connections and gives running calls up to ten seconds to finish. A second signal stops it at once.

**Visitors.** One address may have 1,024 calls running or waiting, half of the memory for calls, and half of the database connections. More calls get a 429 reply. Requests from this computer have no such limit unless `FLINT_VISITOR_HEADER` names someone else. An IPv6 visitor is counted by network, because one phone or home has many addresses.

**Failures.** Each failed call writes one line, and the visitor's error message holds the same request number:

```
2026/12/22 14:03:11 9f2c41d07ab3 save_order failed with 500 after 4 ms: Flint array index is out of bounds, in line_total (server.fl:42)
```

The line number is where that function starts. Line breaks in an error are written as `\n`, so visitors can't make up entries. Calls turned away because the server is full are counted and written at most once a second.

## Back up an app

`./flint backup my-app saved/monday` copies an app's saved data into a new folder while the app runs. A built app does the same with `./my-server backup saved/monday`. Both use `FLINT_DATA_DIR` if it's set. Flint checks the copy before giving the folder its name. Don't copy `app.sqlite3` yourself while the app runs, because the newest records can still be in a second file.

The backup is a complete data folder. To restore it, stop the app, move its data folder aside, and put a copy of the backup in its place. To look at a backup first, start the app with `FLINT_DATA_DIR` set to a copy of it.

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

Run `./flint dev <app-directory>` to rebuild when `browser.fl`, `server.fl`, or `style.css` changes. Valid builds reload the browser. During a compile error, the preview shows the diagnostic over the last working build and resumes after you save a fix. The same data directory serves every build. The preview reloads the page, so submit any in-progress form before editing its source. Use `flint run` to serve a fixed build.

## Check an app

Run `./flint check feedback` for a diagnostic with a source excerpt and caret, or use `./flint check feedback --json` in scripts. The JSON result contains `ok` and a `diagnostics` array. Locations use 1-based UTF-16 columns and an exclusive `end_column`. A command or runtime error without a source token uses zero for the location fields. The compiler stops at the first error. A successful check exits 0 and leaves the app directory and storage untouched.

The [agent reference](llms.txt) includes the language, standard library, and a complete app. `flint new` copies it into the new project as `AGENTS.md`.

## Local bindings

Use `let name = value` for an immutable local. Use `var name = value` when the code needs to update it. An assignment such as `name = next` requires an existing `var` of the same type. Function parameters are immutable.

A binding is visible after its initializer in the block that declares it and in nested blocks. A declaration cannot reuse a visible local, parameter, or list name. Sibling blocks can use the same name independently. Prefer an `if` expression such as `let heading = if editing { "Edit issue" } else { "New issue" }` when choosing a value.

For existing code, add `let` to each first assignment and use `var` for any local that changes later. A frame list is declared with `let`. The list operations and field updates on iteration items can still change the list contents.

## Concurrent requests

Flint compiles the server app once. Each request runs in an isolated WebAssembly instance and holds an execution slot while computing. Storage calls and requests to other services release the slot while they wait, then resume the same request. At most 64 file operations from `std.storage` run at once, and the rest wait their turn. Flint code uses ordinary function calls. Browser calls also suspend while waiting for the server. Set `FLINT_WORKERS` to override the default of one execution slot per CPU core, from two to sixteen. A call that computes for more than 10 ms lets waiting calls have a turn, so long calls slow others down but don't lock them out. The runtime admits up to 16,384 requests at once, including suspended requests. A batch counts as one request for each call it runs at once. A full server or a wait of more than 250 ms for an initial slot returns HTTP 503.

Each request may use up to 256 MB of WebAssembly memory for its records, lists, and text, plus 256 MB for nested calls. Flint has no garbage collector. A request's memory is freed when it ends, and loops reuse space as they go: when a turn of a `while` or `for` loop assigns no text, record, choice, list, or optional value to a variable from outside the loop, the next turn uses the same space again. So a loop that only counts or adds up can run as long as the deadline allows. A loop that builds a list or a text keeps what every turn made until the request ends.

Building a long text by adding to its end shares one buffer, so `out = out + row` copies each row once or a few times. Adding to the front copies the whole text at every step, so a few thousand rows can reach the limit. Text written in the app itself is copied into every request's memory, so it's best to keep more than about 64 KB of it in storage instead. A small waiting request costs the server about 100 KB in all, including its connection. All requests together may add up to 2 GB, or what `FLINT_MEMORY` says, beyond their first 64 KB of memory and first 32 KB of nested calls. Records being read from storage count for eight times their size until they are in the request, and one read may return at most 32 MB of them. Each piece of text in a `split` or `join` counts for 128 bytes while it runs. The limit doesn't count connections, request bodies, or the temporary copies made while writing JSON. Near that limit the server returns 503 to new requests, and a running request that needs more fails with a server error.

A request has five seconds. Compiled code can't be interrupted, so the compiler adds a countdown to every loop and function, and the server checks the deadline each time it runs out. Loops take from the countdown 64 turns at a time. Copying or comparing a lot of data counts as extra steps. Sending the reply has its own limit of 60 seconds, so a browser on a very slow connection can lose a reply of many megabytes partway.

The server keeps text, records, choices, and lists in WebAssembly memory. `FLINT_VALUES=outside` returns to the older path, which admits only five requests per slot and doesn't check the deadline during recursion without loops. The server also collects garbage less often than Go's default, which costs up to about 64 MB. Set `GOGC` to choose that yourself.

`POST /rpc/<name>` runs one server function. `POST /rpc` runs up to 16 independent calls, as many at once as there are execution slots, sent as `[["name", [arguments]], ...]`, and replies with a list of their results in the same order. A busy server turns the whole batch away before any call runs. After that, its calls wait for slots and share one five-second deadline. If a call fails or the deadline passes, the others are told to stop and the failure is the reply, but anything already saved stays saved. Each call takes up to 16 KB of arguments, and all the results together up to 64 MB. The browser doesn't send batches yet ([plan](plans/together.md)).

SQLite uses write-ahead logging, separate read connections, and one writer. Reads can proceed while writes wait for the writer. A handler error ends that request. Requests have a five-second execution deadline after admission, and a canceled request waiting for the writer leaves the queue. A query or save that is still running at the deadline is stopped, and a stopped save changes nothing. A save that finished just before the deadline stays saved. The runtime does not automatically replay requests.

## Runtime bindings

`link` and `attribute` refuse `javascript:` URLs in `href`, `src`, `action`, and `formaction`. They remove the attribute and return `false`, so a link with a saved script URL appears as plain text.

In browser code, write `import std.browser` to use DOM and event functions such as `element`, `set_text`, `on_submit`, and `document_title`. The definitions are in [std/browser.fl](../std/browser.fl).

A button names the function to call and the text to give it:

```flint
button(row, "Remove", "remove_note", note.id, "remove_failed")

fn remove_note(id: String) -> Bool {
  delete_note(id)
  refresh()
}
```

`remove_failed` runs when `remove_note` stops with an error, such as a lost connection. Pass `""` to leave it out. More clicks are ignored until the first one finishes. `on_click` does the same for any element, and `on_change` calls a function without parameters after someone changes a control. When the name is written right there as text, the compiler checks that the function exists and fits. Write click handlers in `browser.fl`. One in `server.fl` isn't sent to the page, because a function there that takes text may be private. A page can't start a server function by name, so call it from a function in `browser.fl`.

`text_area`, `select_field`, and `date_field` add those controls. Read them with `text_value` and fill them with `set_value`.

Put a `style.css` beside `browser.fl` to style the app. It loads after Flint's own styles, so its rules win, and it can change the colors by setting `--accent`, `--bg`, `--panel`, `--line`, `--muted`, and `--ink` on `:root`. Anyone who can open the app can read this file.

For a typed browser form, import `std.form[MyRecord]`. The compiler generates `MyRecordLabels` with one string label per member in declaration order. Pass those labels to `bind_form(parent, id, labels, button_text)`. The runtime renders the controls and passes a `MyRecord` to `fn submit_form(input: MyRecord) -> Bool`. This prototype binds one record type per page and supports `String`, `Int`, `Long`, `Float`, `Decimal`, and `Bool` fields. Optional fields such as `String?` may be left blank, which gives `none`. A `String` field starts as one line of text. After `bind_form`, call `form_multiline(id, field)`, `form_choices(id, field, choices)`, or `form_date(id, field)` to change its control. A date control holds only a day, so a saved full time becomes its day when the form is saved. If a saved value is no longer one of the choices, it's added to the list, so saving the form again keeps it. [The feedback walkthrough](../feedback/README.md#add-a-required-field) shows what happens when the record changes.

For a list with editing, import `std.collection[Entry]` alongside `std.browser` and a typed form. The entry needs `id: String` and `draft` of the form's record type. Define `fn collection_row(parent: String, entry: Entry) -> Bool` to render one row. The library provides `collection_render` for the list, `collection_open` to populate the selected record, and `collection_after_save` to clear a create form or refill an edit form. The app owns the list query and save handler. See [Flint Issues](../issues/README.md).

On the server, write `import std.storage[MyRecord]`, using the record type you want to persist. To save more than one kind, name the others, as in `import std.storage[Note] as notes`. It provides `new_id`, `utc_now`, and storage functions:

- `storage_exists(key: String) -> Bool` checks for a saved record by key without reading the list.
- `storage_write(key: String, record: MyRecord) -> Bool` saves one JSON record atomically under an app-local key.
- `storage_delete(key: String) -> Bool` removes a record. It returns `false` when there is none.
- `storage_list(defaults: MyRecord, sort_field: String, legacy_sort_field: String) -> Array[MyRecord]` reads records, fills missing fields from the template, and optionally sorts descending by a string field. Pass empty strings to omit sorting or the legacy field alias. Records without a name are in the app's data folder, and named ones each have a folder inside it.

The declarations live in [std/storage.fl](../std/storage.fl). An `extern fn` declaration is still available when defining new host bindings.

On the server, `import std.sqlite[MyRecord]` opens an embedded SQLite database at `data/app.sqlite3` by default. To keep more than one type of record, name each import: `import std.sqlite[Person] as people` gives those records a table called `people` and functions such as `people_save` and `people_find`. All of them share one database, so `sqlite_begin` and `sqlite_commit` can group saves to several tables. `import std.storage[Note] as notes` works the same way and keeps its files in a folder called `notes`. The name decides where the records are, so changing it later starts an empty table and leaves the old one as it was. Adding a name to an import that already has records does the same, so name the one you're adding instead.

Without a name, Flint creates the `records` table with an `id` text primary key and a `record` JSON text column. The first startup imports legacy JSON records from the same directory in one transaction and keeps the original files. If there are also records with names, or an earlier version of the app had some, Flint can't tell whose those files are. It then stops at startup, changes no records, and says where to move them. Files moved to a folder called `records` become the records without a name.

- `sqlite_exists(key: String) -> Bool` checks the key. `sqlite_save(key: String, record: MyRecord) -> Bool` inserts or updates a record. Both bind the key as a parameter.
- `sqlite_find(key: String) -> MyRecord?` reads a record by key and returns `none` when the key is absent. `sqlite_get(key: String) -> Array[MyRecord]` does the same with a list.
- `sqlite_update(key: String, version_field: String, expected: String, record: MyRecord) -> Bool` updates an existing record atomically if its version field matches the expected string. The replacement record must carry a new version string. A stale or missing record returns `false`.
- `sqlite_delete(key: String) -> Bool` removes a record. It returns `false` when there is none.
- `sqlite_begin()`, `sqlite_commit()`, and `sqlite_rollback()` keep several saves together. See [Save several records together](#save-several-records-together).
- `sqlite_query(sql: String) -> Array[MyRecord]` runs a read-only SQL statement that returns a single JSON column of records. Use app-defined SQL such as `SELECT record FROM records WHERE json_extract(record, '$.draft.closed') = 0`. Use `sqlite_query_params(sql: String, params: Array[String]) -> Array[MyRecord]` to bind text values separately from the SQL. Use `sqlite_params(value)` for the first value and `sqlite_bind(params, value)` to return a new array with one more value. The array is bound in order to placeholders such as `?1` and `?2`. Keep the SQL fixed in the app and pass user-entered strings as values.
- `new_id()` and `utc_now()` are available with the SQLite import.

To add a field to a record that already has saved rows, make it optional. Old rows read as `none`. `flint check` can't see saved data, so a new required field passes the check and then every old row fails to load.

See [std/sqlite.fl](../std/sqlite.fl) and [the issue tracker’s server](../issues/server.fl).

### Save several records together

```flint
server fn move_money(from: Account, to: Account) -> Bool {
  sqlite_begin()
  sqlite_update(from.id, "version", from.version, Account(from.id, new_id(), from.cents - 500))
  sqlite_update(to.id, "version", to.version, Account(to.id, new_id(), to.cents + 500))
  sqlite_commit()
}
```

Everything saved or deleted between `sqlite_begin()` and `sqlite_commit()` is kept together or not at all. If any `sqlite_save` or `sqlite_update` in between returned `false`, the saves after it do nothing, and `sqlite_commit()` keeps nothing and returns `false`. Reads in between see the new records. `sqlite_rollback()` drops the changes.

If the function ends, fails, or runs out of time before `sqlite_commit()`, nothing is kept. Ending without either one is an error, so an early `return` can't lose saves silently. Other saves wait for the group, so it can't call a service or `wait_ms`.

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

`import std.json[Forecast]` adds `forecast_from_json(text: String) -> Forecast?` and `forecast_to_json(value: Forecast) -> String`. A record named `DayPlan` gets `day_plan_from_json`. Import it once for each record you need. Reading returns `none` when the text isn't JSON, is over 1 MB, or doesn't fit the type. Extra fields are ignored. A field the service may leave out or send as null needs an optional type, such as `high: Float?`. An `Int` holds up to 2,147,483,647, so use a `Long` field for a service's larger numbers.

`import std.time` adds `wait_ms(ms: Int) -> Bool`, which waits without using the processor.

These limits apply:

- **Time:** a request stops after 3 seconds, or sooner if the call's own five seconds are nearly up. Redirects count toward it.
- **Size:** a reply over 1 MB is `too large`.
- **Connections:** at most 1,024 requests to one service, and 16,384 to all of them, run at once. The rest wait within their 3 seconds.
- **Private addresses:** requests to this computer or a private network are refused, so an address typed by a user can't reach them. This includes the computer's own public addresses and its neighbors on the same IPv6 network. It can't recognize a public address that a cloud provider or router forwards to this computer. The check uses the address the name really leads to, on every connection, including redirects. To let an app call its own internal service, list it in `FLINT_HTTP_ALLOW`, such as `FLINT_HTTP_ALLOW=localhost:9000,billing.internal`. A name without a port allows every port. Proxy settings are ignored.
- **Redirects:** `http_get` follows up to five. Headers you set are dropped when a redirect leads to another service. A redirect after sending a body isn't followed, and arrives as the reply.

To make several requests at the same time, put them in a [`together` block](language.md#call-several-server-functions-with-together). [Compare packages](../examples/packages/server.fl) does this.

A server function can return any hosted Flint value. A record with an integer `status` field can select the HTTP status for its JSON response.
