# Plan: lists and optionals

Status: steps 1 to 3 (lists) are built on the `feature/lists` branch. Steps 4 to 6 (optionals) are built on `feature/optionals`, with the docs and editor part of step 7. The rest of step 7, replacing index loops in `std/collection.fl`, `feedback`, and `issues`, is not done.

Changed while building:

- An optional record, choice, or string is stored as itself, with 0 for `none`. A number, `Bool`, or list can be 0 already, so an optional one goes in an 8-byte box.
- `none` and `[]` take their type from the code around them, so the checker still compares types exactly.
- `Record?` is what `std.json` returns, instead of a list with one record or none.
- `array_get` refuses a list of optional values, because the result would be an optional of an optional.

## Goal

Make it possible to write an ordinary app without workarounds: build a list, walk it, and say that a value might be missing.

```flint
type Person {
  name: String
  nickname: String?
}

fn display(person: Person) -> String {
  let nickname = person.nickname
  match nickname {
    some(short) { short }
    none { person.name }
  }
}

fn names(people: Array[Person]) -> Array[String] {
  var result: Array[String] = []
  for person in people {
    result = array_append(result, display(person))
  }
  result
}
```

## Where Flint is today

Checked on `main` at `5c9b8f2`:

| Try this | Result |
| --- | --- |
| `[1, 2]` | Expected an expression |
| `nick: String?` | Expected a line break |
| `let x: Int = 1` | Expected = |
| `for x in xs { }` | Expected a line break |
| Add a field to a SQLite record that has saved rows | `flint check` passes, then every read of an old row returns HTTP 500 |

The last one matters most. Flint promises to find what a type change breaks, and today it misses saved data.

## What to add

### Lists

- **Literals:** `[a, b]`. All items have the same type.
- **Empty list:** `[]`, where the type is known from a parameter, a result, a field, or a `let`.
- **Typed locals:** `let name: Type = value` and `var name: Type = value`. The type is optional, except when the value is only `[]` or `none`.
- **Loops:** `for item in items { ... }`. `item` is immutable. `return` works inside.
- **`array_append(items, item)`** returns a new list. The original does not change.
- **`array_get(items, index)`** returns `T?`. `array_at` keeps its current behavior and still fails when out of range.

### Optionals

- **Type:** `T?` for any type except another optional.
- **Values:** `some(value)` and `none`. A plain `T` never turns into `T?` silently.
- **Reading:** `match` with `some(x)` and `none`. Both cases are required, as with any choice.
- **Shortcut:** `value_or(optional, fallback)`.
- **No direct use:** comparing, adding, or reading a field of a `T?` is a compile error with a hint to use `match`.

### Saved data and server calls

- `none` is `null` in JSON. `some(x)` is the plain value.
- A missing optional field reads as `none`. A missing required field is still an error.
- So adding an optional field keeps old rows readable. Adding a **required** field to a SQLite record still fails at run time. Checked data changes are the next project, not this one.

### Standard library

- `sqlite_find(key) -> Record?` joins `sqlite_get`, which stays as it is.
- In `std.form`, a blank input for `String?`, `Int?`, or `Float?` becomes `none`. `Bool?` fields are rejected with a clear message.

## How it fits the compiler

**Type-check before numbering imports.** `compileGame` gives every host function its number before the type checker runs, and only creates list operations for types that appear in a declaration. A list type first used inside a function body would have none. Check first, record the types used, then number. This comes first because everything else needs it.

**Use handle 0 for "nothing".** Lists, strings, and records are handles that start at 1. Handle 0 can mean `none` for an optional and empty for a list, so neither needs its type known when the code is emitted.

**Use one type rule.** The checker compares type names for exact equality in `expect_type`. Add one function that also lets `none` fit any `T?` and `[]` fit any `Array[T]`, and use it for arguments, returns, fields, assignments, and the branches of `if` and `match`.

**Keep appends cheap.** Copying the whole list on every append makes a 10,000-item loop do about 50 million copies. Let new lists share storage, and copy only when an older version of the list is appended to again.

**Stop growing the JavaScript compiler.** New features go only in the Flint-written stages. The JavaScript compiler stays as it is, apart from the `for` keyword in its lexer, because the compiler's own source won't use the new syntax. Parity tests still cover the old language, and new features get behavior tests instead. The cost is that the seed can no longer compile every app. Several current tests build the Feedback app with the seed, so they move to the full compiler before step 7, with the same checks.

**Files involved**

| Area | Files |
| --- | --- |
| Grammar | `compiler/lexer.fl`, `expressions.fl`, `program.fl`, `runtime/bootstrap.js` |
| Types | `compiler/types.fl`, `runtime/typecheck.js` |
| Code generation | `compiler/wasm.fl`, `runtime/codegen.js`, `compiler.js` |
| Values at run time | `hosted.js` (browser), `server_calls.go` (server) |
| Library | `std/sqlite.fl`, `runtime/browser.js` |
| Docs | `docs/language.md`, `docs/runtime.md`, `docs/llms.txt`, VS Code syntax |

## Steps

Each step leaves `main` working and can be reverted alone.

1. **Number imports after type checking.** No new syntax. Done when every current test passes and all example apps behave the same.
2. **Typed locals and list literals.** Done when `[1, 2]`, `[]`, and lists of lists work on both sides, and `let x = []` gives a helpful error.
3. **`for` and `array_append`.** Done when 10,000 appends finish in well under a second on both sides, and appending never changes an older list.
4. **Optionals.** `T?`, `some`, `none`, `match`, `value_or`, `array_get`. Done when a missing case, a nested optional, and direct use each give a clear error.
5. **Saved data and calls.** `null` in JSON, missing optional fields, `sqlite_find`. Done when a SQLite app gains an optional field and its old rows still load.
6. **Optional form fields.** Done when a blank field saves as `none` and reopens blank.
7. **Use it.** Replace the index loops in `std/collection.fl`, `feedback`, and `issues`. Update the docs, agent reference, and editor syntax.

Steps 1 to 3 and 4 to 6 are two separate releases.

## Tests that matter most

- The browser (JavaScript) and server (Go) must agree. Run one shared set of programs through both and compare results, including empty lists, `none` inside records and lists, and emoji text.
- Malformed calls: `null` for a required field, an unknown field, and a wrong type inside `T?` all return 422.
- Every new error points to the right file, line, and column.
- The compiler still rebuilds itself to identical output.

## Left out on purpose

- `map` and `filter`: they need functions as values, which is its own project.
- `?` on optionals, `let ... else`, and `items.count` style calls: add them once real code shows the need.
- Changing an item in place, sorting, and maps or dictionaries.
- `a.b.c`, `not`, and `%`: small and useful, but independent. They can land any time.

## Decisions to confirm

1. **`some(x)` is always written out.** It's a little more typing, but a reader can always see what might be missing. It can be relaxed later without breaking code. The reverse is not true.
2. **Names start with `array_`.** This matches `array_count`. Shorter names like `append` would break any app that already defines one.
3. **`for` becomes a reserved word, and `some`, `none`, `value_or`, `array_append`, and `array_get` become built-in names.** No bundled Flint file uses them. An app that does would need a rename.
