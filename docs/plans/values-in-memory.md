# Plan: keep Flint's data in WebAssembly memory

Status: steps 1 to 4 are built, with strings and loops that reuse space on `feature/faster-values`. The server uses the new path by default, and all its targets are met. The browser stays on the old path until its empty call and page loading are faster. The two sides only exchange JSON, so they can differ.

- `FLINT_VALUES=memory` also uses the new path in the browser.
- `FLINT_VALUES=outside` uses the old path everywhere.

## Strings and loops, 2026-12-22

From `bench/run` on an Apple M2 Pro, in milliseconds. Before is optional values on `feature/optionals`.

| Work, values in memory | Browser before | Browser now | Server before | Server now |
| --- | --- | --- | --- | --- |
| Make and read 100,000 records | 0.55 | 0.09 | 0.60 | 0.08 |
| Walk 100,000 records in a list | 0.10 | 0.07 | 0.23 | 0.14 |
| Join and compare 100,000 strings | 66 | 1.8 | 52 | 2.4 |
| Load 500 issues, without drawing | 3.3 | 4.9 | | |

**Loading the issues page got about 45% slower** on this path, because the page now copies text into WebAssembly memory and back out to draw it. That misses the target, so this path stays off in browsers. The path browsers use by default is unchanged, at about 3.4 ms.

**Strings.** A string is its length in bytes, the address of its UTF-8 text, and the buffer it can grow in, if any. Literals are placed before the heap when the app is compiled, so each call starts with its own copy of them. Past the first 64 KB, that copy counts toward the server's memory limit. Joining, comparing, and turning a number into text are written by `compiler/wasm.fl`. `trim` and `length` still ask the host, which reads the text from memory.

**Loops reuse space.** Values never change, so what one turn of a loop makes can outlive the turn only through a variable from outside the loop. When the body assigns no such variable, apart from Ints, Floats, and Bools, each turn moves the end of the heap back to where it started. This needs no garbage collector. A call's memory goes to another call later, so the module also records the furthest it ever reached, and the server clears up to there.

**Records that never leave are never made.** When a name only ever holds a record made right there, and the code only reads its fields, nothing can tell whether the record exists. Its fields then live in local slots. A `match` on a case made right there runs that case directly, with no choice made. A record that is returned, stored, or passed to a function is made as before, and so is everything in a function that would need more than 1,000 such slots.

**Lists hold small records side by side.** A record of up to 16 bytes is copied into the list, and reading it gives its address inside the list. That is safe because values never change and a list never moves items it has handed out. Larger records are held by address, so putting one in many lists stays cheap. A small record made only to be added to a list waits in one fixed place, and takes no space of its own. A `for` loop steps from one item's address to the next.

**Loops count turns in a slot.** Each function counts its loop turns locally and takes 64 steps at a time from the deadline countdown, so most turns never touch the shared count. The slot lasts for the whole function, so short loops inside other loops still add up. A function with loops pays for its first 64 turns when it starts.

**Copying counts as work.** Reused space means a loop can copy a large value forever without running out of memory, so every 256 bytes of text copied or compared, and every 256 list items copied, counts as one step toward the deadline check.

**The limit is now 256 MB for each call,** up from 64 MB, because text used to have its own 256 MB outside.

## Results for steps 1 to 3

From `bench/run` on an Apple M2 Pro, in milliseconds. Each figure is the middle of three runs. Records, choices, and lists are in memory. Strings are not yet.

| Work | Browser before | Browser now | Server before | Server now |
| --- | --- | --- | --- | --- |
| Make and read 100,000 records | 83.1 | 0.7 | 55.5 | 3.0 |
| Walk 100,000 records in a list | 27.4 | 0.1 | 15.9 | 2.3 |
| Join and compare 100,000 strings | 63.4 | 58.7 | 44.1 | 43.2 |
| Return 50,000 records | 30.7 | 20.3 | 28.9 | 22.6 |
| Load 500 issues, without drawing | 3.3 | 2.9 | | |
| Empty call | 0.009 | 0.025 | 0.021 | 0.022 |

With 100 clients, the server handles about 96,000 calls a second in memory, against 90,000 before. It turns away 45% of attempts as busy, against 46%.

The target for walking records is met on both sides, and the issues page is no longer slower.

**Server requests:** these were 40% slower until each call stopped making a fresh 64 KB of memory. A CPU profile showed the cost: zeroing and collecting a new buffer for every call. The server now reuses buffers from a pool, `memory_pool.go`. A call gives its buffer back only when it ends by itself, and everything it could have written is cleared first. Memory freed any other way is never cleared or reused, and the garbage collector takes it. That covers closing the whole server, which can free a call's memory while it is still running. Buffers over 4 MB are not kept. Tests check that a reused buffer is all zeros, and that many calls at once only ever see their own data.

**Must be fixed before switching:** an empty call in the browser takes about three times as long, 0.025 ms against 0.009. Each browser call makes a fresh WebAssembly instance with its own memory. It is still far below what a page notices, but it misses the 10% target.

Comparing the two paths also found a wrong answer in the old one. A server function with a `Float` first parameter could return `true` when the answer was `false`. That is fixed on both paths. So is a crash: returning an extremely deep value used to stop the whole server. It now fails only that call, past 10,000 levels. A value too large to send now fails the same way. The limit counts 64 bytes for every field and item plus the text, up to 64 MB. Many tiny values can reach it with about 12 MB of JSON, which used to be allowed. The check makes returning 50,000 records about 10 to 15% slower.

## Goal

Records, choices, lists, and strings should live and run inside WebAssembly. Today Flint code holds a number, and Go or JavaScript holds the value behind it. Every field read, list item, and string join is a call out.

This does not change the language. The same programs should give the same results, only faster.

## What it costs today

Measured on an Apple M2 Pro. Each figure is the typical median from three runs of nine calls.

| Work | Browser engine (Node 24) | Server (Go) |
| --- | --- | --- |
| Read two fields from 100,000 records, values held outside | 24 ms | 16 ms |
| The same loop over a sprite list, already in WebAssembly memory | 0.08 ms | 2 ms |
| 100,000 number-to-text, join, and compare | 60 ms | 46 ms |
| A request that does nothing | under 0.01 ms | 0.02 ms |

The sprite list is the best case: flat, fixed-size, and never copied. Ordinary records will land somewhere in between. The last row shows that a fresh instance per request is already cheap, so that stays.

Most requests touch little data and wait on storage. They will not feel much faster. The gains are in pages and handlers that walk lots of data, and in writing each data feature once.

## Why this approach

There are two ways to hold data inside WebAssembly:

- **Manage plain memory yourself.** Rust and C++ do this.
- **Let the engine's garbage collector do it.** Kotlin does this in the browser.

The second is not available to us: wazero 1.10.1, which runs Flint on the server, has no support for it. Plain memory works in both places.

Flint also has an easier job than most languages. Values never change, and none outlives the call that made it. So each call can take memory from one end, never free anything, and drop it all when the call finishes. No garbage collector is needed.

## Design

**Values**

| Type | In memory |
| --- | --- |
| Int, Bool, Float | Held directly, as today |
| Record | One slot per field: 4 bytes, or 8 for Float |
| Choice | Case number, then the payload |
| List | Length and a pointer to its items. The items start with how many are used and how many fit, so lists built by appending can share them |
| String | Byte length, the address of its UTF-8 text, and the buffer it can grow in or 0 |

Address 0 means the empty list now and `none` later. The 8 bytes there always stay zero, so counting an empty list needs no special case. Optionals then need no extra machinery.

**Allocation.** A counter moves forward, and memory grows when needed. Every call gets a fresh instance, so one request can never see another's data. That includes browser calls paused on a server response.

**A memory limit.** Each call gets a fixed maximum, 256 MB since strings moved in, and fails with a clear message beyond it. There is no such limit today.

**Written in Flint.** The list functions are written out by the Flint compiler stage, `compiler/wasm.fl`. So are joining, comparing, and number to text.

**What stays outside.** The page, network, storage, clock, and random IDs. Go and JavaScript keep one job: check a value and copy it in or out. Requests are still fully checked before Flint code runs.

**String comparison changes.** Equal strings share one number today, so `==` compares numbers. It must compare text instead. Missing one spot would be a silent bug, so it gets its own tests.

**The compiler stays on the old path for now.** It is written in Flint and is started by the JavaScript seed, which only knows the old way. Apps move first. The old code cannot be deleted until the compiler moves too.

## Steps

Build the new path beside the old one, behind a compiler option, and switch once. Types that have not moved yet are still held outside. Records in memory keep the number that stands for them, and the copying code that requests need anyway covers the rest. So every app runs on the new path from step 2, even though it is not faster until the later steps.

1. **Benchmarks.** (Built.) Add the programs above to the repo, plus loading the issues page with 500 issues and calls per second with 100 clients. `bench/run` prints the table. The page figure leaves out drawing, and the client figure leaves out HTTP.
2. **Memory and records.** (Built.) Allocation, the limit, records, and choices. Done when programs that use only numbers, records, and choices match the old path.
3. **Lists.** (Built.) Literals, `for`, append, count, and index. Done when `tests/fixtures/lists.json` passes on both sides.
4. **Strings.** (Built.) Literals, join, compare, trim, length, and number to text. Done when results match for emoji, accents, every kind of whitespace, and empty text.
5. **In and out.** Requests, storage, page calls, and async server calls. Done when every app and test passes on the new path.
6. **Switch.** Make it the default and keep the old path as an option for one release. Done when the targets below are met.
7. **Move the compiler, then delete the old path.** Done when the compiler still rebuilds itself to identical output.

Optionals come after step 6. Building them earlier would mean writing them twice, then replacing both.

## Targets for switching

- Walking records: at least 20 times faster in the browser and 4 times on the server.
- Joining and comparing strings: at least 3 times faster on both.
- Loading the issues page and an empty request: no more than 10% slower.

If the targets are missed, the old path stays the default and we look at why.

## Tests that matter most

- Run the same generated programs through the old and new paths, in a JavaScript engine and on the server, and compare all four results. Set `FLINT_PROGRAMS=400` to run more of them than usual.
- Start generated programs near the end of a memory page, so growth happens partway through many different operations.
- A handler that allocates forever fails cleanly, and the next request works.
- Deep and shared values are never copied inside a call, and fail cleanly if they are too deep to send.
- Malformed requests still return 422 and never reach Flint code.

## Risks

- **Page code could get slower.** It makes many small calls with text, and each now needs converting. The issues page benchmark is there to catch this.
- **A wrong address corrupts data quietly.** The old path catches bad values by type. Comparing both paths is the main protection.
- **Some calls still keep all their temporary values.** A loop that builds a list or a text can't reuse space. The limit makes it fail safely.
- **Broken text.** JavaScript allows half of an emoji; UTF-8 does not. It becomes the standard replacement character.

## Left out

- Live objects that last between calls. They will need to copy their current state into fresh memory now and then.
- Sharing memory between threads.
- Compiling on the server instead of on each page load. It is worth doing and does not depend on this.
