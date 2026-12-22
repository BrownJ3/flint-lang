# Plan: `together` blocks

Status: steps 1 and 2 are built. `together` parses, is checked, and runs its calls one after another, in browser and server code. The server accepts a batch at `POST /rpc`, but the browser doesn't send one yet. Steps 3 to 5 are not started.

## Goal

Let a page ask the server for several things at once, in plain code, and get them back in one round trip.

```flint
fn mount() -> Bool {
  together {
    let issues = search_issues(open_only(), query_text("q"))
    let editing = get_issue(query_text("edit"))
  }
  show(issues, editing)
}
```

Both calls go to the server in one request and run there at the same time. The next line runs once both have answered.

## Why

Each server call pauses the page code until its reply arrives, so calls that don't depend on each other still wait in line. On the issue tracker's edit page today:

| | Round trips | On a phone (~80 ms each) |
| --- | --- | --- |
| Today: `search_issues`, then `get_issue` | 2 | ~160 ms |
| With `together` | 1 | ~80 ms |

A page that loads four things saves three round trips. The server also handles fewer HTTP requests per page, and HTTP is where most of its time goes (measured: 70% of CPU in socket reads and writes, 3% in Flint).

This follows structured concurrency, the approach behind Swift's `async let`, Kotlin's `coroutineScope` and Java's structured task scopes: work starts together, the block waits for all of it, and nothing outlives the block. Flint makes it simpler than those languages, because the block only holds independent server calls and the compiler checks that they really are independent.

## Rules

**What goes inside**
- Only `let name = server_call(arguments)` lines, from 2 to 16 of them.
- An argument can't call another server function, because that call would need its own round trip. Call it before the block and pass its result in.
- Arguments are computed before any call starts. They can use anything defined before the block, but not a name defined inside it. That's a compile error: "issues comes from this together block, so the calls in it can't use it." with the hint "Move the call that needs issues after the block."
- The names are usable after the block, with the calls' result types.

**How it finishes**
- The block finishes when every call has answered.
- A typed result, such as a `choice` with an error case, is an ordinary value. It doesn't stop the other calls. Handle it after the block with `match` or `?`.
- If a call fails outright (server error, timeout, busy), the whole block fails the same way a single failed call does today. The other calls are told to stop and their results are dropped.

**What it doesn't promise**
- It is not a transaction. If one call saves data and another fails, the save still happened, just as with two separate calls today. The guide will say to keep writes that must happen together in one server function.
- There's no order among the calls. Two calls that change the same record can land in either order. The guide will advise against putting them in one block (see the open questions).

**Where it works**
- In browser code: one request, parallel on the server.
- In server code: the calls run one after another, with the same results. That keeps code portable between the two sides, and parallel server-side runs can come later if they're needed.

## How it works

**Compiler** (`compiler/program.fl`, `compiler/types.fl`, `compiler.js` seed)
- `together` becomes a keyword. The parser reads a block of `let` lines.
- The type checker enforces the rules above and gives each name its call's result type.
- The browser build emits one host import for the block. It takes every call's arguments and suspends once. Each result is then read back through the same value path a single call uses today, which on the memory path means read from WebAssembly memory.

**Browser host** (`hosted.js`, `runtime/browser.js`)
- The `together` import sends one `POST /rpc` with `[["search_issues", [true, ""]], ["get_issue", ["42"]]]`.
- The reply is a list of the results, in the same order. If a call failed, the reply is that call's failure, exactly as a single call would send it. The host checks each result's type as it does for a single call.

**Server** (`main.go`, `batch.go`, `workers.go`)
- New route: `POST /rpc` (no name). The existing `/rpc/<name>` stays unchanged, so older pages keep working.
- **Admission is all or nothing:** a busy server replies 503 before any call runs. A batch takes one queue ticket for each call it runs at once, which is at most one per execution slot. One ticket per call would shut a 16-call batch out of a two-slot server on the older value path, which has ten tickets. Once the first call has a slot, the rest wait for theirs under the deadline and are never turned away as busy. A batch that runs out of time replies 504, and some of its calls may already have saved data.
- Each call runs in its own isolated instance, in parallel across the execution slots, with the existing input checks and value limits.
- The calls share one 5-second deadline. The first outright failure cancels the rest, using wazero's close-on-cancel that is already turned on.
- **Limits:** 16 calls, 16 KB of arguments per call, as for a single call today, and 64 MB for all the results. Every name must be a real server function, checked before any call runs.

## Steps

Each step ends with all tests passing on both value paths.

1. **Language.** Parse, check and run `together` on the server, one call after another, with compile errors for the rules above. Tests: good blocks, every compile error, and identical results with and without the block.
2. **Server batch route.** Add `POST /rpc` with all-or-nothing admission, parallel calls, cancelling on failure, and the limits. Tests: mixed typed and failed results, busy, timeout, an unknown route, too many calls, too-large arguments, and calls kept apart under the race detector.
3. **Browser.** Emit one suspend per block, send the batch request, and read results on both value paths. Tests: generated programs with `together` blocks match the same programs without them.
4. **Use it and measure.** Move the issue tracker's edit page to `together`. Measure page load with 80 ms of added latency, before and after. Check it in the browser at phone and wide widths.
5. **Docs and editors.** Update `docs/runtime.md`, and add the keyword to VS Code and dev-error highlighting. (`docs/language.md` and `docs/llms.txt` are updated as each step lands.)

## Rolling back

The work goes on its own branch. The old `/rpc/<name>` route and single calls don't change, so removing `together` means dropping the keyword, the import and the `POST /rpc` route. Apps that don't use the block are unaffected at every step.

## Open questions

- **Name.** `together` reads plainly. The alternatives are `all` (short, but vague) and `parallel` (accurate, but technical).
- **Calls that write.** Should the compiler refuse a block with two calls that write storage? Flint doesn't track this today, but the compiler could work it out from the storage functions each server function calls. It would catch the "either order" mistake at compile time.
- **Browser-only work.** Later, the block could also hold other slow browser calls, like reading a file. Not in this version.
