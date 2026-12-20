# Flint language notes

Use `fn` and braces for new code. Statements end at a line break, and the final expression supplies the result. The compiler still accepts the older `def` / `end` syntax used in older Flint code.

## Boolean conditions

`and` and `or` take Bool operands. `and` evaluates the right side only when the left side is true. `or` evaluates it only when the left side is false. Comparisons bind more tightly than both, and `and` binds more tightly than `or`. Use parentheses to change the grouping.

## Early returns

Use `return value` to leave a value-returning function early. The value must match the function's result type. A branch that returns early does not have to supply a value to its surrounding `if` or `match`. The final expression still supplies the result on paths that reach it.

## Propagate a typed error with `?`

```flint
let clean = validate(input)?
```

For now, `?` works on a two-case choice. The first case contains the success value, which becomes the value of the expression. The second contains the error. Flint returns that error payload from the enclosing function using the unique case with the same payload type among its return choice's non-success cases. A missing or ambiguous match is a compile error.

## Typed outcomes

Use `choice` when a value can take one of several forms. Each case has its own payload. A constructor named after the case creates the value, and a `match` must cover every case. The [feedback app guide](../feedback/README.md) shows how this works for saved submissions and validation errors.
