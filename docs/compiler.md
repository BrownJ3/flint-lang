# Compiler and experiments

The seed compiler builds the Flint-written [lexer](../compiler/lexer.fl), [expression parser](../compiler/expressions.fl), [statement and declaration parser](../compiler/program.fl), [type checker](../compiler/types.fl), and [WebAssembly backend](../compiler/wasm.fl) in stages. The standalone server and browser use those WebAssembly modules to compile the app and standard library.

The backend selects instructions, lowers branches and loops, encodes integers, and assembles the WebAssembly sections. JavaScript provides syntax trees, symbol tables, import and memory layout metadata, byte buffers, and primitive UTF-8 and Float encoding. The original JavaScript emitter is used to bootstrap the Flint backend and to compare output in tests.

## Sprite benchmark

Open the [Sprite Lab](../experiments/sprites/sprite-lab.html) in a WebGL2 browser to compare the same 10,000-sprite simulation in Flint, JavaScript objects, and JavaScript typed arrays. The benchmark uses the same renderer for all three. The compiler tests also compare sprite positions across 600 frames.

## Check the repository

Run `go test ./...` for native runtime tests. For compiler and browser binding tests, use Node.js 24 with WebAssembly JavaScript Promise Integration:

```sh
node --test compiler.test.js tests/*.test.js
```

The feedback tests call across the WebAssembly boundary. Check that `node -p 'typeof WebAssembly.Suspending'` prints `function`.
