<h1><img src="docs/header.png" alt="Flint. One easy-to-read language for the page, the server, and the calls between. Page code lists tasks with a Done button, server code deletes a finished task, and beside them is the running Tasks app they make."></h1>

<p align="center">
  <a href="#quickstart"><b>Quickstart</b></a> &nbsp;·&nbsp;
  <a href="#examples"><b>Examples</b></a> &nbsp;·&nbsp;
  <a href="docs/language.md"><b>Language</b></a> &nbsp;·&nbsp;
  <a href="docs/runtime.md"><b>Runtime</b></a> &nbsp;·&nbsp;
  <a href="docs/compiler.md"><b>Compiler</b></a>
</p>

Flint is an easy-to-read, typed language for whole web apps: the page, the server, and the calls between them. It answers many calls at once without `async` or `await`, and an app builds into one file. It's still a prototype.

The page shows tasks and handles the button:

```flint
fn show_tasks() -> Bool {
  set_text("list", "")
  for task in open_tasks() {
    let row = element("list", "p", "", "#{task.title}, due #{task.due}")
    button(row, "Done", "finish_task", task.id, "")
  }
  true
}

fn finish_task(id: String) -> Bool {
  finish(id)
  show_tasks()
}
```

The server keeps them in SQLite:

```flint
import std.sqlite[Task] as tasks

type Task {
  id: String
  title: String
  due: String
}

server fn open_tasks() -> Array[Task] {
  tasks_query("SELECT record FROM tasks ORDER BY json_extract(record, '$.due')")
}

server fn finish(id: String) -> Bool {
  tasks_delete(id)
}
```

`open_tasks()` and `finish(id)` are ordinary calls. Flint sends them to the server, checks the types on both sides, and keeps the function bodies private.

## Change the type. Flint finds the rest.

Add a required field to a record:

```diff
 type Submission {
   name: String
   build: String
+  device: String
   rating: Int
```

Flint stops at each constructor you haven't updated, first on the server and then in the browser. Your last working page stays up while you fix it.

![The Feedback app still running behind a Flint error. It points to browser.fl line 5, column 16, where SubmissionLabels expected 6 arguments including device and got 5.](docs/compile-error.png)

Save the fix and the page reloads with your saved records intact. [Try it yourself](feedback/README.md#add-a-required-field) in a scratch copy.

## What you get

**Pages**
- **Forms from records.** `bind_form` builds the inputs, including dates, dropdowns, and long text, and hands you a typed value.
- **Buttons that call functions.** Name the function to run. The compiler checks that it exists and fits.
- **Your own look.** Put a `style.css` beside the page.

**Data**
- **Storage built in.** Use SQLite or JSON files, and give each type of record its own named table.
- **Exact numbers.** `Decimal` for money and `Long` for large counts. A result that doesn't fit stops the call instead of wrapping around.
- **No surprise missing values.** Mark a type `String?` when a value may be missing, and the compiler makes you handle it.
- **Typed outcomes.** A `match` must cover every outcome, and `?` returns a typed error early.

**Server**
- **Calls to other services.** `http_get` returns a typed result you must handle. A `together` block runs several at once.
- **Limits from the start.** Each call has a deadline and a memory limit, and one visitor can't use up the whole server.
- **Backups while it runs.** `flint backup` copies an app's data and checks the copy.

**Tools**
- **Errors that point at the mistake.** Many suggest a fix, and `flint check --json` reports them by line and column.
- **Ready for coding agents.** Every new app includes an `AGENTS.md` language reference.

## Speed

Calls that wait for a database or another service don't hold up the rest. Flint and Elixir on the same Apple M2 Pro, each with 6 cores:

| | Flint | Elixir |
| --- | --- | --- |
| Quick calls a second, 100 clients | 139,000 | 142,000 |
| Reading a 1,000-item list 100 times, calls a second | 26,300 | 9,500 |
| 10,000 calls each waiting 1 second | All answered in about 1 s | All answered in about 1 s |
| Memory during those 10,000 calls | 965 MB | 550 MB |

These are the middle of three runs on 2026-12-22. Go and Node were faster on some tests. [See every result and run them yourself](bench/compare/README.md).

## Quickstart

You need [Go 1.26 or newer](https://go.dev/dl/) and Chrome, on macOS, Linux, or Windows. The commands here are for macOS and Linux. On Windows, [start Flint this way](docs/runtime.md#windows).

```sh
git clone https://github.com/BrownJ3/flint-lang.git
cd flint-lang
./flint dev feedback
```

Open [localhost:8787](http://127.0.0.1:8787/) and save a session. Then change the **Record a session** heading in [feedback/browser.fl](feedback/browser.fl) and save the file. The page reloads with the new heading, and your session is still there.

If port 8787 is busy, run `FLINT_PORT=8790 ./flint dev feedback` and open [localhost:8790](http://127.0.0.1:8790/).

### Start your own app

```sh
./flint new my-app
./flint dev my-app
```

| File | What goes in it |
| --- | --- |
| `browser.fl` | The page and its form events |
| `server.fl` | Shared types, validation, and server functions |
| `AGENTS.md` | The language reference |

Run `./flint check my-app` to check it without starting the preview, and `./flint run my-app` to serve a fixed build.

### Put it in one file

```sh
./flint build my-app -o my-server
./my-server
```

The file holds the whole app and needs nothing else installed. [Build for another system](docs/runtime.md#build-one-file) with `--target linux/amd64`.

## Examples

| App | What it shows | Run it |
| --- | --- | --- |
| [Hello](examples/hello) | A page calling a typed server function | `./flint dev examples/hello` |
| [Feedback](feedback) | Typed forms, shared validation, live reload | `./flint dev feedback` |
| [Compare Packages](examples/packages) | Two calls to npm at the same time | `./flint dev examples/packages` |
| [Issue Tracker](issues) | SQLite, search, filtering, edit conflicts | `./flint dev issues` |

## Project status

Flint is an early prototype. Automatic tests run on macOS, Linux, and Windows. Pages have been tried by hand only in Chrome on a Mac. It has no login or session support, so don't put an app on the public internet yet. [The plan](docs/plans/production.md) lists what's done and what comes next.

The compiler's lexer, parser, type checker, and WebAssembly backend are written in Flint. A JavaScript compiler bootstraps them.

There is also [syntax highlighting for VS Code](editors/vscode/README.md).

## License

[Apache License 2.0](LICENSE). Copyright 2026 Josh Brown and Flint contributors.
