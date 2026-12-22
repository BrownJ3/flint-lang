# Flint language notes

Use `fn` and braces for new code. Statements end at a line break, and the final expression supplies the result. The compiler still accepts the older `def` / `end` syntax used in older Flint code.

## Locals and types

`let` declares a local that cannot change and `var` declares one that can. Flint works out the type from the value. Write the type yourself when the value does not show it, or when it helps the reader:

```flint
let limit: Int = 20
var names: Array[String] = []
```

## Lists

`Array[T]` is a list whose items all have type `T`.

```flint
fn initials(people: Array[Person]) -> Array[String] {
  var result: Array[String] = []
  for person in people {
    if person.initial != "" {
      result = array_append(result, person.initial)
    }
  }
  result
}
```

- `[a, b]` makes a list. A trailing comma is allowed. `[]` needs a known type, from a typed local, a parameter, a field, or a function result.
- `for item in items { ... }` visits each item in order. `item` cannot be reassigned, and `return` leaves the whole function. The loop uses the list as it was when the loop began. A `for` loop has no value, so it cannot be the last expression of a function.
- `array_append(items, item)` returns a new list. The original list does not change. Building a list this way in a loop is fast.
- `array_count(items)` returns the length. `array_at(items, index)` returns one item, counting from zero, and stops the call with an error when the index is out of range.
- `array_get(items, index)` returns an optional item, which is `none` when the index is out of range. It can't read a list of optional values.

List values need the app runtime. Sprite code uses the fixed-size `List[Type](capacity)` instead. `for` is a reserved word, and `array_append` cannot be used as a function name.

## Whole numbers

An `Int` holds whole numbers from -2,147,483,648 to 2,147,483,647. A result outside that range stops the call with an error, and so does dividing by zero. In a sum such as `a + b - c`, only the final result has to fit. Sprite games are the exception: their numbers wrap around.

A `Float` can become infinite, such as after dividing by zero, but it can't be saved or sent.

## Optional values

Add `?` to a type when a value might be missing.

```flint
type Person {
  name: String
  nickname: String?
}

fn display(person: Person) -> String {
  match person.nickname {
    some(short) { short }
    none { person.name }
  }
}

let ada = Person("Ada", some("Countess"))
let bob = Person("Bob", none)
```

- `some(value)` holds a value and `none` is a missing one. `none` needs a known type, from a typed local, a parameter, a field, or a function result.
- `match` reads an optional value and must cover both `some` and `none`.
- `value_or(optional, fallback)` returns the value, or the fallback when it is missing. Like any function call, it works out both arguments first.
- An optional value can't be compared, added to, or passed where a plain value is needed. The compiler stops the build and says so. A plain value doesn't become optional by itself either: write `some(value)`.
- Any type can be optional except another optional. `Array[Int?]` and `Array[Int]?` are both allowed.

In JSON, `none` is `null` and `some(x)` is just `x`. A missing optional field reads as `none`, so you can add an optional field to a saved record and its old rows still load. A missing required field is still an error.

`some`, `value_or`, and `array_get` cannot be used as function names, and `none` cannot be used as a local name. Optional values need the app runtime.

## Boolean conditions

`and` and `or` take Bool operands. `and` evaluates the right side only when the left side is true. `or` evaluates it only when the left side is false. Comparisons bind more tightly than both, and `and` binds more tightly than `or`. Use parentheses to change the grouping.

## Early returns

Use `return value` to leave a value-returning function early. The value must match the function's result type. A branch that returns early does not have to supply a value to its surrounding `if` or `match`. The final expression still supplies the result on paths that reach it.

## Propagate a typed error with `?`

```flint
let clean = validate(input)?
```

For now, `?` works on a two-case choice. The first case contains the success value, which becomes the value of the expression. The second contains the error. Flint returns that error payload from the enclosing function using the unique case with the same payload type among its return choice's non-success cases. A missing or ambiguous match is a compile error.

## Call several server functions with `together`

```flint
together {
  let issues = search_issues(open_only(), query_text("q"))
  let editing = get_issue(query_text("edit"))
}
```

A `together` block holds 2 to 16 `let` lines, and each one calls a server function directly. The calls don't depend on each other: a call can't use a name from the same block, and an argument can't call another server function. The names are usable after the block. Handle typed errors after the block with `match` or `?`. The block isn't a transaction, so keep writes that must happen together in one server function.

In server code, the requests from `http_get`, `http_post`, and `http_send` run at the same time, and so does `wait_ms`. Two requests of 200 ms take about 200 ms. Your own server functions still run one after another for now, on the server and from the browser. A later step sends them from the browser in one request, so they run at the same time ([plan](plans/together.md)).

## Typed outcomes

Use `choice` when a value can take one of several forms. Each case has its own payload. A constructor named after the case creates the value, and a `match` must cover every case. The [feedback app guide](../feedback/README.md) shows how this works for saved submissions and validation errors.
