<h1><img src="docs/header.png" alt="Flint. One typed language for the browser and the server. A browser function validates a Submission and calls submit, a server function that receives the same Submission type."></h1>

<p align="center">
  <a href="#quickstart"><b>Quickstart</b></a> &nbsp;·&nbsp;
  <a href="#examples"><b>Examples</b></a> &nbsp;·&nbsp;
  <a href="docs/language.md"><b>Language</b></a> &nbsp;·&nbsp;
  <a href="docs/runtime.md"><b>Runtime</b></a> &nbsp;·&nbsp;
  <a href="docs/compiler.md"><b>Compiler</b></a>
</p>

Flint is an experimental language for small full-stack web apps. Define your data once, bind a form to it, and call the server like any other function. Both sides compile to WebAssembly.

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

- **Forms from records.** `bind_form` builds the inputs and hands you a typed value.
- **Server calls without plumbing.** Call a `server fn` from the browser. Flint checks the types on both sides and keeps the function body on the server.
- **Typed outcomes.** A `match` must cover every outcome, and `?` returns a typed error early.
- **Storage built in.** Save records to JSON files, or use SQLite for bound query parameters and edit-conflict detection.
- **No surprise missing values.** Mark a type `String?` when a value may be missing, and the compiler makes you handle it.
- **Calls to other services.** `http_get` returns a typed result you must handle, with time and size limits built in. A `together` block runs several at once.
- **Ready for coding agents.** Every new app includes an `AGENTS.md` language reference, and `flint check --json` reports errors by line and column.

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

Flint is an early prototype. Automatic tests run on macOS, Linux, and Windows. Pages have been tried by hand only in Chrome on a Mac. It has no login or session support, so don't put an app on the public internet yet.

The compiler's lexer, parser, type checker, and WebAssembly backend are written in Flint. A JavaScript compiler bootstraps them.

There is also [syntax highlighting for VS Code](editors/vscode/README.md).

## License

[Apache License 2.0](LICENSE). Copyright 2026 Josh Brown and Flint contributors.
