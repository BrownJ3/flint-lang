# Plan: from prototype to production

Status: proposed, 2026-12-22. Based on three independent reviews of commit `192c7d7`: one of safety and reliability, one of the language by someone new to it, and one of tools, docs, and releases.

## Verdict

Flint is not ready for a public app. The core is strong: calls are kept apart, endless code is stopped, killing the server lost none of 29,920 confirmed saves, and all three reviewers got apps running from the docs. What's missing is around that core: login, safe operations, everyday language features, room for larger programs, and releases people can install.

More raw speed is not on this list. Flint is already level with or ahead of Elixir on every measured test. It now loses more people through missing basics than through speed.

## Stage 1: Safe to run

Built on 2026-12-22. [The runtime reference](../runtime.md#run-an-app-on-a-server) describes each part.

| Work | What it does now |
| --- | --- |
| Slow database queries | Stop at the call's deadline |
| Restarts | Running calls get up to ten seconds to finish |
| Failures | One line each, with the function, its line, and a request number that the visitor also sees |
| Health check, `HEAD`, and security headers | Added. Pages can only run Flint's own scripts |
| `Host` and `Origin` | Checked before any app code runs. `FLINT_SITE` names the app |
| Endless calls | Take turns with everyone else's after 10 ms |
| One visitor | At most 1,024 calls, half the memory, and half the database connections |
| Memory | Large reads count against the limit, and `FLINT_MEMORY` sets it |
| Records | `sqlite_delete`, `storage_delete`, `sqlite_begin` with `sqlite_commit`, and `flint backup` |
| Whole numbers | A result that doesn't fit stops the call |

**What it cost.** Checking whole numbers makes tight loops of arithmetic about 25% slower. Under load, making records and reading lists went from about 44,000 and 25,600 calls a second to 32,000 and 19,800, measured in turn on a busy machine. Quick calls didn't change. Checking every step cost 40% to 90%, so a whole sum is worked out in 64 bits and checked once, and counters in loops such as `while i < n` need no check. The new check also found that Flint's own speed test had been overflowing.

**Still open.** After a power cut, the last few confirmed SQLite saves can be lost, because SQLite writes them to disk a little later. Waiting for the disk each time is safer and slower, so measure it before choosing.

## Stage 2: Pleasant to write

**Done on the `feature/language-basics` branch.** A newcomer hit these within the first hour. The [language notes](../language.md) and [runtime notes](../runtime.md) describe what was added.

**When updating an older app:** `not`, `break`, and `continue` are now reserved, and `Long` and `Decimal` are now Flint's own types, so rename anything that used those names. `#{` in text now starts a value, so write `\#{` for the plain characters. A function that returns a value can no longer end with `let` or `var`, and a handler named in a string has to exist.

| Work | Size |
| --- | --- |
| `a.b.c` and `call().field`, `%`, `not`, `+=`, `break`, `continue`, comparing strings with `<` | Small |
| Put values in text: `"Hello #{name}"` | Small |
| Convert between text, `Int`, and `Float` | Small |
| Copy a record with some fields changed | Small |
| Split, replace, find, slice, and change the case of text | Medium |
| More than one record type in storage and SQLite | Medium |
| Larger whole numbers, decimal money, and dates | Medium |
| Buttons, text areas, selects, dates, and custom styles in pages | Medium |
| Clearer errors for the mistakes the review listed | Medium |

## Stage 3: Room to grow

| Work | Why | Size |
| --- | --- | --- |
| Split an app into several files | Only `server.fl` and `browser.fl` exist | Large |
| Faster compiling | 4,000 lines take 10 seconds, and time grows faster than the code | Large |
| Compile page code once, on the server | Each visit downloads the compiler and compiles the app again | Medium |
| Functions as values, with `map`, `filter`, and `sort` | Sorting has to be written by hand | Large |
| Generic types, `Map`, and `Set` | Finding a value by key means searching a list | Large |
| `flint test` and `flint format` | Apps have no way to test themselves | Medium |

## Stage 4: Safe for the public

| Work | Size |
| --- | --- |
| Login, sessions, and permissions, with server functions private unless marked public | Large |
| Check stored records at startup, and change their shape with migrations | Medium |
| A page notices when the server has changed under it | Small |
| Automatic tests in Chrome, Firefox, and Safari | Medium |
| An outside security review | Medium |

## Stage 5: Ready for others

| Work | Size |
| --- | --- |
| Version numbers, a changelog, and a promise about what won't break | Small |
| Signed programs to download, with licence notices | Medium |
| A module path that `go install` accepts, and a launcher that rebuilds after an update | Small |
| Guides for hosting, backups, contributing, and reporting security problems | Small |
| Vulnerability scans and the race detector in the automatic tests | Small |
| Editor support that shows errors and completes names | Large |

## Stage 6: What makes Flint special

[Long-lived tasks](long-lived-tasks.md) and live pages, then packages, other databases, and several machines. Tasks need login, logging, and per-visitor limits to be safe, so they come after stage 4. Their first step, measuring the cost, can happen at any time.

## What the reviews did not cover

Real power loss, long runs, Safari, Firefox, phones, Windows and Linux by hand, containers, and known vulnerabilities in the libraries Flint uses.
