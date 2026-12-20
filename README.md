# Flint

**One typed web app, from browser form to server function.**

Flint is an experimental language for building small full-stack web apps. Define your data once, bind a browser form to it, and call the server through a typed Flint function. Both sides compile to WebAssembly.

## Why Flint?

Adding a required field usually means keeping the form, validation, request, and server in sync. In Flint, the browser and server share the record and validation. If an edit leaves a form label or constructor behind, the compiler points to the file and line. Save the fix and the preview reloads with your saved records intact.

Here is the browser-side call from the [Feedback app](feedback/browser.fl). The form supplies a typed `Submission`. The `?` returns a validation error early, and `submit(clean)` calls the [Flint server function](feedback/server.fl).

```flint
fn send_feedback(input: Submission) -> SubmitResult {
  let clean = validate(input)?
  submit(clean)
}
```

## Quickstart

You need **macOS**, **Go 1.26 or newer**, the **macOS command line tools**, and **Chrome**. If the command line tools are missing, install them with `xcode-select --install`. The first run builds the standalone Flint executable.

```sh
git clone https://github.com/BrownJ3/flint-lang.git
cd flint-lang
./flint dev feedback
```

1. Open [localhost:8787](http://127.0.0.1:8787/) and save a playtest session. It appears in **Saved sessions**.
2. Change the **Record a session** heading in [feedback/browser.fl](feedback/browser.fl) and save the file. The page reloads with the new heading and your session stays in the list.
3. Try the [required-field walkthrough](feedback/README.md#add-a-required-field) in a scratch copy to see a compile error and fix it in the running preview.

If port 8787 is busy, run `FLINT_PORT=8790 ./flint dev feedback` and open [localhost:8790](http://127.0.0.1:8790/). Feedback is stored under `feedback/data/` by default.

![Flint Feedback after the walkthrough. The new Device input appears alongside a saved session with a device and an older session with a fallback value.](docs/feedback-preview.png)

## Try the compiler on Linux or Windows

The standalone server currently builds for macOS. To explore the compiler and its WebAssembly tests on Linux or Windows, clone this repository and run the JavaScript test suite with Node.js 24:

```sh
node --test compiler.test.js tests/*.test.js
```

The same command works on macOS. The full-stack quickstart above uses Chrome for WebAssembly JavaScript Promise Integration.

## Build your own app

```sh
./flint new my-app
FLINT_PORT=8791 ./flint dev my-app
```

Open [localhost:8791](http://127.0.0.1:8791/). The starter app has two source files. `browser.fl` builds the page and handles form events. `server.fl` defines shared types, validation, and storage-backed server functions. An `AGENTS.md` language reference comes with them. Run `./flint check my-app --json` to validate an edit without starting the preview, and `./flint run my-app` to serve a fixed build.

| Example | What it shows |
| --- | --- |
| [Hello](examples/hello) | A page calling a typed server function |
| [Feedback](feedback) | Typed forms, shared validation, and live reload |
| [Issue Tracker](issues) | SQLite, filtering, and edit conflicts |

## Project status

Flint is an early prototype. The standalone runtime has been tested on Apple silicon with Chrome and serves apps on localhost. The compiler includes Flint-written lexer, parser, type checker, and WebAssembly backend stages.

[Language](docs/language.md) · [Runtime](docs/runtime.md) · [Compiler and tests](docs/compiler.md) · [VS Code syntax highlighting](editors/vscode/README.md)

## License

[Apache License 2.0](LICENSE). Copyright 2026 Josh Brown and Flint contributors.
