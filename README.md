# Flint

**A typed language for building the browser and server together.**

Write a page, bind a form to a record, and call a server function in Flint. Both sides compile to WebAssembly. Change the record and the compiler checks the browser and server against it. Save a fix and the preview reloads with your saved data intact.

## What it feels like

Here is the browser-side call from the [Feedback example](feedback/browser.fl). The form supplies a typed `Submission`. The `?` returns a typed validation error early, and `submit` calls the [server function](feedback/server.fl).

```flint
fn send_feedback(input: Submission) -> SubmitResult {
  let clean = validate(input)?
  submit(clean)
}
```

- **One record across the boundary.** The browser form, shared validation, and server function use the same field names and types.
- **Short feedback loop.** Save a source edit to refresh the preview. A compile error points to the file, line, and column while the last working preview stays visible.
- **Local persistence.** Feedback saves to disk. The issue tracker uses SQLite and detects conflicting edits.

## Run it locally

On macOS with Go 1.26 or newer and the macOS command line tools:

```sh
git clone https://github.com/BrownJ3/flint.git
cd flint
./flint dev feedback
```

Open [localhost:8787](http://127.0.0.1:8787/) in Chrome. Save a session, change the heading in [feedback/browser.fl](feedback/browser.fl), and save the file. The heading updates and the session stays in the list.

![Flint's feedback preview showing the new Device field alongside older and newer saved sessions](docs/feedback-preview.png)

Try the [required-field walkthrough](feedback/README.md#add-a-required-field) to see Flint catch an incomplete edit across the browser and server, then recover automatically when you fix it.

## Explore the examples

| App | Run | What it shows |
| --- | --- | --- |
| [Hello](examples/hello) | `./flint dev examples/hello` | A Flint page calling a typed server function |
| [Feedback](feedback) | `./flint dev feedback` | Typed forms, shared validation, and live reload |
| [Issue Tracker](issues) | `FLINT_PORT=8789 ./flint dev issues` | SQLite, filtering, and edit conflicts |

Start from a template with `./flint new my-app`, then run `./flint dev my-app`. Each app starts with `browser.fl` and `server.fl`.

## Project status

Flint is an early prototype. The standalone runtime has been tested on Apple silicon with Chrome and serves apps on localhost. The current compiler includes Flint-written lexer, parser, type checker, and WebAssembly backend stages.

[Language](docs/language.md) · [Runtime](docs/runtime.md) · [Compiler and tests](docs/compiler.md) · [VS Code syntax highlighting](editors/vscode/README.md)

## License

Flint is licensed under [Apache License 2.0](LICENSE). Copyright 2026 Josh Brown and Flint contributors.
