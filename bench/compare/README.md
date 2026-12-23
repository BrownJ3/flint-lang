# Flint against Go, Elixir and Node

`node bench/compare/run.js [runs] [server name] [test name]` runs the same server calls on each and prints a table. It needs Go, Node 24, and Elixir. The first run downloads the Elixir web server, Bandit, into a temporary folder. A full run of three passes takes about ten minutes.

## Results, 2026-12-22

The middle of three passes on an Apple M2 Pro, plugged in, after strings moved into memory, loops began reusing space, records that never leave a function stopped being made, and lists began holding small records side by side. Each server had 6 cores and the client had 4. Higher is better.

| Calls a second | Flint before | Flint now | Elixir | Go | Node, 6 processes | Node, 1 process |
| --- | --- | --- | --- | --- | --- | --- |
| Quick call, 100 clients | 144,000 | 143,000 | 142,000 | 153,000 | 167,000 | 64,600 |
| Join and compare 10,000 strings, 12 clients | | 20,300 | 13,700 | 17,600 | 49,900 | 11,000 |
| Read a 1,000-item list 100 times, 12 clients | 20,300 | 30,900 | 9,500 | 50,700 | 21,500 | 4,900 |
| Make 100,000 records, 12 clients | 8,760 | 47,600 | 14,200 | 58,900 | 58,900 | 12,500 |

Whole numbers are now checked for overflow, which none of these numbers include. It makes the record and list tests about 25% slower and leaves quick calls the same. Go and Node don't check. Only the list row was measured after the last of the changes above. Making records was measured again and came out the same.

With 10,000 calls waiting 1 s, all of them answer 10,000 calls a second, in one pass each. Memory then was 1,007 MB for Flint, 549 MB for Elixir, 377 MB for Go, and 1,016 MB for Node with 6 processes.

## After text, decimals, and overflow checks, 2026-12-22

The middle of three passes of Flint at `b821a83`, then Elixir, on the same computer. These include the overflow checks.

| Calls a second | Flint | Elixir |
| --- | --- | --- |
| Quick call, 100 clients | 139,000 | 142,000 |
| Read a 1,000-item list 100 times, 12 clients | 26,300 | 9,500 |
| 10,000 clients, each call waits 1 s | 10,000 | 10,000 |
| Memory with 10,000 calls waiting | 965 MB | 550 MB |

## Results, 2026-12-21

The middle of three passes on an Apple M2 Pro, on battery. Each server had 6 cores and the client had 4. Higher is better, except for memory.

| Calls a second | Flint before | Flint now | Elixir | Go | Node, 6 processes |
| --- | --- | --- | --- | --- | --- |
| Quick call, 100 clients | 48,600 | 146,000 | 142,000 | 153,000 | 167,000 |
| 1,000 clients, each call waits 50 ms | 600 | 19,200 | 19,600 | 19,200 | 19,200 |
| 10,000 clients, each call waits 1 s | 30 | 10,000 | 10,000 | 10,000 | 10,000 |
| Read a 1,000-item list 100 times, 12 clients | 269 | 20,600 | 9,500 | 51,200 | 23,800 |
| Make 100,000 records, 12 clients | 54 | 8,840 | 14,300 | 59,300 | 60,200 |
| Memory with 10,000 calls waiting | 352 MB, most refused | 973 MB | 538 MB | 383 MB | 1,030 MB |

The "Flint now" column was measured again after the final fixes, on its own. "Before" is Flint's default server on the same day, before this work. With values in memory, which was optional then, it did 54,000 quick calls, 2,640 list reads, and 1,380 record calls a second.

## Calling another service, 2026-12-22

The middle of three passes on the same computer, plugged in. The other service answers after 50 ms with a small JSON record, which each server reads and checks. The delay sets the most any server can do: 20,000 and 10,000 calls a second.

| Calls a second | Flint | Elixir | Go | Node, 6 processes | Node, 1 process |
| --- | --- | --- | --- | --- | --- |
| 1,000 clients, one request each | 19,100 | 19,000 | 18,900 | 19,300 | 14,500 |
| Memory | 205 MB | 293 MB | 115 MB | 1,778 MB | 491 MB |
| 500 clients, two requests at once | 9,360 | 9,210 | 9,330 | 9,610 | 7,600 |

Go's and Elixir's clients keep few connections open by default, so both are set to keep 1,024, as Flint does.

## Reading the results

- **Waiting calls are level.** The delay sets the most any server can do: 20,000 and 10,000 calls a second.
- **Quick calls are close to the client's limit.** It used 3 of its 4 cores for every server except single-process Node, so small differences here mean little.
- **Node joins text lazily,** and none of these results are kept, so it may skip some of the copying.
- **Go and Node can skip making the records,** because nothing keeps them. Elixir's compiler may skip part of the work too. Flint skips them as well since 2026-12-22, and made them all before that.
- These are small calls on one laptop. They don't cover databases, large requests, or many-core servers.
