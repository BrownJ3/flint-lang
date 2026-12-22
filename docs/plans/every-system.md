# Flint on every system

**Goal:** the same Flint on macOS, Linux, and Windows, for writing apps and for running them.

## Why it was tied to the Mac

Flint borrowed two things from macOS: Apple's JavaScript engine, which runs the compiler, and the system's SQLite. Everything else was already Go.

## What changed

| Part | Before | Now |
| --- | --- | --- |
| Compiler's JavaScript | Apple's JavaScriptCore | [goja](https://github.com/dop251/goja), a JavaScript engine written in Go, in `engine.go` |
| Compiler's WebAssembly stages | JavaScriptCore | wazero, which already ran the server |
| SQLite | The Mac's copy | [go-sqlite3](https://github.com/ncruces/go-sqlite3), SQLite translated to Go, in `sqlite.go` |
| Large blocks of memory | `mmap` | `mmap`, or `VirtualAlloc` on Windows |
| C compiler | Needed | Not needed, so any system can build Flint for any other |

V8 was the other choice for JavaScript. It is a large C++ dependency that is hard to build for each system, and it wouldn't speed up requests, because the server doesn't run JavaScript.

**Prebuilt stages:** most of the compiler is written in Flint, so it used to compile itself before every app. That took more than three quarters of the time. Flint now ships those stages already compiled in `runtime/stages.json`. The file records which sources it came from. If they have changed, Flint builds the stages itself, which is slower but always right. A test fails until the file is updated:

```sh
FLINT_UPDATE_STAGES=1 go test -run TestShippedStages .
```

**`flint build`:** makes one file from the flint program and the compiled app. It needs no compiler, sources, or other programs. See the [runtime reference](../runtime.md#build-one-file).

## Measured

Apple M2 Pro, old and new taking turns.

| | Before | Now |
| --- | --- | --- |
| Start the issue tracker | 0.83 s | 0.43 s |
| Quick calls a second | 148,000 | 151,000 |
| SQLite reads a second, one record | 46,500 | 46,600 |
| SQLite reads a second, 100 records | 11,200 | 10,600 |
| SQLite saves a second, 16 clients | 18,300 | 19,300 |
| The `flint` file | 16 MB | 24 MB |

Three example apps compile to exactly the same bytes as before.

## Checked

| System | What ran |
| --- | --- |
| macOS, Apple silicon | All tests, and the example apps in Chrome |
| Linux, ARM | All tests except building an app, which needs Go in the container, and a built app |
| Linux, Intel | All tests |
| Windows, Intel | All tests. Nobody has used it by hand yet |

`.github/workflows/test.yml` runs all tests on the three systems for each pull request and each push to `main`. They first passed on all three on 2026-12-22. On Windows, the test that saves 1,000 files at once allows some saves to run out of time, because the test machine's disk is slow.

## Next

1. **Leave SQLite out of apps that don't use it.** It is part of every build today. It should be an add-on, and the package system should come from the same work.
2. **Move the remaining JavaScript in the compiler into Flint.** Then goja can go too.
3. **Include the licences of the bundled libraries** before publishing any prebuilt program.
