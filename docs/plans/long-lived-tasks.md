# Plan: long-lived tasks

Status: proposed. Nothing here is built.

## Goal

Let server code keep something running between calls: a chat room, a live dashboard, a game match, a job queue. A task holds typed data, handles one message at a time, and updates every page that is watching it.

```flint
type Message {
  author: String
  text: String
}

task Room(name: String) {
  var messages: Array[Message] = []

  fn post(author: String, text: String) -> Bool {
    if trim(text) == "" { return false }
    messages = array_append(messages, Message(author, text))
    true
  }

  live fn recent() -> Array[Message] {
    messages
  }
}

server fn say(room: String, author: String, text: String) -> Bool {
  Room(room).post(author, text)
}

live server fn watch_room(room: String) -> Array[Message] {
  Room(room).recent()
}
```

In the browser:

```flint
fn mount() -> Bool {
  watch watch_room(query_text("room")) with show_messages
}

fn show_messages(messages: Array[Message]) -> Bool {
  // Draw the list. This runs now, and again after every change.
  true
}
```

There are no sockets, message formats, locks, or subscriptions to write. The compiler checks every message and update from end to end.

## Why

Today every call starts with nothing and forgets everything when it ends. A chat page would have to save each message and keep asking for new ones. This is the largest gap between Flint and Elixir, whose long-lived processes are what people use for chat, live pages, and background work.

What others do, and what Flint takes from each:

| | Idea to keep | What Flint does differently |
| --- | --- | --- |
| Erlang and Elixir | Small processes that share nothing and handle one message at a time | Messages are checked when compiling, queues have a limit, and a crash keeps the last good data |
| [Gleam](https://hexdocs.pm/gleam_otp/gleam/otp/actor.html) | Typed messages and replies | A message is an ordinary function call, with no message type to write |
| [Cloudflare Durable Objects](https://developers.cloudflare.com/durable-objects/concepts/what-are-durable-objects/) | One object for each name, which can leave memory when idle | An idle task keeps its data while the server runs |
| Swift actors | Ordinary function syntax | Other messages wait while one is being handled. Swift lets them in at each `await`, so data can change halfway through a function ([discussion](https://forums.swift.org/t/accepted-with-modification-se-0306-actors/47662)) |

## Rules

**Data**
- A task's `var` fields are private. Only its own functions can read or change them.
- The fields can have any Flint type. Each needs a starting value.
- `Room("lobby")` means the one Room with that name on this server. It starts at the first message. The name is one or more String or Int values.

**Messages**
- A task handles one message at a time, in the order they arrive. Different tasks run at the same time.
- The caller waits for the result, as with any function call. The wait counts toward the caller's five seconds.
- Each message has its own limit of five seconds.
- **A message either finishes or changes nothing.** If it fails or runs out of time, the task keeps the data it had before, the caller gets the error, and the next message runs. This covers the task's own fields only. A file already saved stays saved.
- If the caller leaves while its message is waiting, the message is dropped. Once it has started, it finishes.

**Tasks that use other tasks**
- In the first version a task's function can't wait for another task. Two tasks waiting for each other would both stop until time ran out, so the compiler refuses it.
- `send Audit("log").record(text)` passes a message on without waiting. Sends go out only if the message that made them finishes. A send can be lost if the server stops or the other queue is full, and the guide will say so.

**Live values**
- A `live fn` reads the fields and can't change them. The compiler checks this, including the functions it calls.
- After a message changes the data, Flint runs each watched `live fn` once and sends the result to everyone watching, if it differs from the last one.
- A page always gets the newest value, but not every value in between. A slow phone skips ahead, so the server never stores a growing backlog for it.
- A `live server fn` runs again when any task it read has changed. Changes to files or a database don't trigger it.
- After losing its connection, a page reconnects and gets the current value.
- `watch` ends when the page closes.

**Timers**
- `every 30 seconds { ... }` inside a task runs as an ordinary message. A timer that comes due while its last run is unfinished is skipped.
- A timer runs only once its task has started. Starting tasks with the server comes later.

**Ending**
- `stop` ends the task after the current message. Its data is gone, and the next message to that name starts a new one.
- Tasks don't end on their own. Quietly dropping data would surprise people, so at the limit a new task is refused instead.

**What it doesn't promise**
- Data in a task is lost when the server stops. Save what matters with `std.storage` or `std.sqlite`. Saving a task automatically is a later step.
- Tasks live on one server. With two machines, each has its own `Room("lobby")`, so an app that uses tasks must run on one machine for now.

## Who can see a task

This needs care, because a task holds data from many people at once.

- **Browsers can't reach a task.** They call `server fn`, as now, and that code decides which task to use and what to return. Watching works the same way, through a `live server fn`.
- **Flint has no login yet.** Anyone who can reach the server can ask for any room name. Until login exists, tasks are safe only for data that every visitor may see. The guide will say this next to the first example.
- **Other websites.** A page on another site must not be able to open a live connection to a local app. The live route will check the `Origin` and `Host` headers from the start. The existing call routes don't check these today when `FLINT_HOST` is set, and should be fixed in the same step.
- **Permission is checked when watching starts, and again before each update,** because the `live server fn` runs for both. Someone who loses access stops getting updates.

The last rule means two people watching one room may need separate results. Flint runs the function once for each different set of arguments, not once for each page. When login arrives, the person becomes part of those arguments.

## How it works

**A task is saved data, not a running program.** Between messages, a task is one block of bytes holding its fields. To handle a message, Flint:

1. takes an execution slot and a cleared memory, as for any call
2. copies the task's block to the start of the heap
3. runs the function
4. copies the fields it ended with into a new block, leaving everything else behind
5. replaces the old block, then sends replies, passes on `send` messages, and updates pages.

This gives three things without extra machinery:

- **No garbage collector.** Step 4 copies only what the fields still reach, so temporary values disappear after every message.
- **Safe failure.** Until step 5 the old block is untouched.
- **Cheap idle tasks.** An idle task has no WebAssembly instance and no goroutine. A waiting call costs about 100 KB today, so keeping an instance for every task would limit a server to thousands of them.

**The cost** is copying the whole of a task's data for each message. That is fine for a few KB and poor for many MB. Each task's data is limited to 1 MB at first. Step 1 measures this before any syntax is built. If it's too slow, a busy task can keep its instance between messages and copy only when the memory fills, at the price of a harder recovery after a failure.

**Server.** Each task has a queue with a limit, and one worker handles it at a time. A task with an empty queue has no worker. A message takes an ordinary execution slot, and a task goes to the back of the line after each message, so a busy room can't hold up the others. A caller waiting for a task gives up its slot, as it does for storage.

**Pages.** One connection for each page carries all its watches, using server-sent events: ordinary HTTP, one way, with reconnection built into browsers. Calls still use `POST /rpc`. Browsers allow only [six such connections to a site over HTTP/1.1](https://developer.mozilla.org/en-US/docs/Web/API/Server-sent_events/Using_server-sent_events), counted across tabs, so a seventh tab would hang. HTTP/2 removes that limit but needs HTTPS. Step 4 must handle this on localhost: hidden tabs close their connection and reopen it when shown.

**Compiler.** `task`, `live`, `watch`, `send`, `every`, and `stop` need parsing and checking. They count as keywords only where they start one of these forms, because existing code already uses names like `stop`. A task's functions compile as ordinary functions whose fields are globals. The older path that keeps values outside memory won't support tasks, and the compiler will say so.

**Live reload.** When `flint dev` rebuilds an app, tasks whose fields have the same types keep their data. Others start again, and the terminal says which.

## Limits

| | Starting limit | When it's reached |
| --- | --- | --- |
| Tasks on a server | 100,000 | A new task is refused with a busy error |
| Data in one task | 1 MB | The message fails and the old data stays |
| Data in all tasks | 1 GB | Messages that need more fail |
| Messages waiting for one task | 1,000 | The caller gets a busy error |
| Pages watching | 10,000 | A new watch is refused, and the page tries again later |
| Watches on one page | 16 | The watch fails |

Because a visitor can make up names, one person could use all 100,000 tasks. Apps should check a name before using it, and the guide will show how.

## Targets

Measured on the same computer as [the other comparisons](../../bench/compare/README.md), against the same program in Elixir with a `GenServer` for each task. These are goals, not results.

| | Target |
| --- | --- |
| Messages to tasks with 1 KB of data, over HTTP | At least 80% of Elixir's rate |
| Messages to one busy task | At least 50,000 a second |
| Memory for 100,000 idle tasks with 100 bytes of data each | Under 100 MB |
| One change shown on 1,000 pages | Under 100 ms for the last one |
| Ordinary calls in an app without tasks | No slower than today |

An Erlang process [starts at 327 words](https://www.erlang.org/doc/system/eff_guide_processes), about 2.6 KB, so the memory target of 1 KB for each task is ambitious but plausible, because an idle Flint task is only data.

## Steps

Each step ends with all tests passing. Steps 1 to 3 are useful without the rest.

1. **Prove the cost.** Write the copy in and out in Go, with no new syntax. Measure it with 100 bytes, 10 KB, and 1 MB of data, and with 100,000 idle tasks. Stop and rethink if the message or memory targets look out of reach.
2. **Tasks.** `task`, its fields and functions, names, queues, limits, and `stop`. Tests: messages in order, a failure at every point leaves the old data, no task sees another's data, a full queue, callers that leave, and random programs compared with a simple model, under the race detector.
3. **`send` and timers.** Tests: nothing is sent after a failure, and a slow timer doesn't pile up.
4. **Live pages.** `live fn`, `live server fn`, `watch`, the connection, and the `Origin` and `Host` checks. Tests: reconnecting, slow pages, a seventh tab, lost permission, and requests from another site.
5. **Example and comparison.** A small chat room that works on phone and wide screens, the Elixir comparison, and the guide.
6. **Later, each with its own plan:** login, tasks that save themselves, tasks that start with the server, tasks that wait for other tasks, and tasks across machines.

Steps 2 and 4 keep people's data apart, so each gets an independent review when it's finished.

## Rolling back

The work goes on its own branch. Existing calls, routes, and apps don't change. Removing tasks means dropping the new words, the task store, and the live route.

## Questions to settle

- **The word.** `task` is plain, but some people will expect it to mean a job that finishes. `room` is too narrow, `actor` and `process` are technical, and `keeper` is unusual. Recommendation: `task`.
- **Login first?** Live pages without login suit public data only. Recommendation: build steps 1 to 3, then plan login before or alongside step 4.
- **Losing data on restart.** Recommendation: keep the first version in memory only, and say so clearly.
