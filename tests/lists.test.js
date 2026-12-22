'use strict';

const { test } = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const seed = require('../compiler');
const hosted = require('../hosted');
const { bootstrapCompiler } = require('../runtime/bootstrap');

const read = path => readFileSync(join(__dirname, '..', path), 'utf8');
const stage = name => read('compiler/' + name + '.fl');
const compiler = bootstrapCompiler({
  lexer: stage('lexer'), expressions: stage('expressions'), program: stage('program'), types: stage('types'), wasm: stage('wasm')
}, { browser: read('std/browser.fl') }, seed, hosted, require('../runtime/typecheck'), require('../runtime/codegen'));

const program = read('tests/fixtures/lists.fl');
const app = hosted.load(program, compiler);

// lists_test.go runs the same calls on the server runtime.
test('list literals, for loops, and append give the expected results in the browser runtime', () => {
  for (const [name, args, expected] of JSON.parse(read('tests/fixtures/lists.json'))) {
    assert.deepEqual(app.run(name, ...args), expected, name + JSON.stringify(args));
  }
  assert.throws(() => app.run('out_of_range'), /out of bounds/);
  assert.throws(() => app.run('empty_index'), /out of bounds/);
});

test('appending does not change a list owned by the host', () => {
  const input = [1, 2];
  app.run('keeps_input', input);
  assert.deepEqual(input, [1, 2]);

  const held = [1];
  const source = 'extern fn held() -> Array[Int]\nfn run() -> Array[Int] { array_append(held(), 2) }';
  assert.deepEqual(hosted.load(source, compiler, { held: () => held }).run('run'), [1, 2]);
  assert.deepEqual(held, [1]);
});

test('values handed to the host are plain frozen data, at every depth', () => {
  const seen = [];
  const source = `type Box { rows: Array[Array[Int]] }
extern fn show(box: Box) -> Bool
fn run() -> Box {
  let box = Box(array_append([[1]], []))
  show(box)
  box
}`;
  const result = hosted.load(source, compiler, { show: box => { seen.push(box); return true; } }).run('run');
  for (const box of [seen[0], result]) {
    assert.deepEqual(box, { rows: [[1], []] });
    assert(Object.isFrozen(box) && Object.isFrozen(box.rows) && Object.isFrozen(box.rows[0]));
  }
});

test('building a list inside a record stays fast', () => {
  const started = performance.now();
  assert.equal(app.run('build_in_record', 10000), 10000);
  assert(performance.now() - started < 1000);
});

test('list types seen only inside a function body still compile', () => {
  const source = 'fn run() -> Int { array_count([[1.5]]) + array_count([true]) }';
  assert.equal(hosted.load(source, compiler).run('run'), 2);
});

test('typed locals work without the hosted runtime, and list values explain that they need it', () => {
  assert.throws(() => compiler.compileGame('fn bad() -> Int { [1]\n 1 }'), /List values need the hosted Flint runtime/);
  const typed = compiler.compileGame('fn ok() -> Int {\n  let x: Int = 4\n  x\n}');
  assert.equal(new WebAssembly.Instance(new WebAssembly.Module(typed.bytes)).exports.ok(), 4);
});

test('list and annotation mistakes point at the right source', () => {
  const cases = [
    ['let x = []\n  1', /Line 2, column 11: This empty list needs a type/],
    ['array_count([])', /Line 2, column 15: This empty list needs a type/],
    ['array_count([1, "two"])', /Line 2, column 19: Expected Int, got String/],
    ['array_count([1, 2.0])', /Line 2, column 19: Expected Int, got Float/],
    ['let x: Int = "one"\n  x', /Line 2, column 16: Expected Int, got String/],
    ['let x: Array[Int] = ["one"]\n  1', /Line 2, column 24: Expected Int, got String/],
    ['let x: Int = []\n  x', /Line 2, column 16: This empty list needs a type/],
    ['let x: Missing = 1\n  1', /Unknown or unavailable type Missing/],
    ['let x: Array[Missing] = []\n  1', /Unknown or unavailable type Missing/],
    ['var x: Array[Int] = []\n  x = ["no"]\n  1', /Line 3, column 8: Expected Int, got String/],
    ['for x in 3 { }\n  1', /Line 2, column 12: for needs a list, got Int/],
    ['for x of [1] { }\n  1', /Line 2, column 9: Expected in after the loop variable/],
    ['for x in [1] { x = 2 }\n  1', /immutable binding x/],
    ['for x in [1] { }\n  x', /Unknown variable x/],
    ['for size in [1] { }\n  1', /Duplicate name size/],
    ['for x in [1] { }', /A for loop does not return a value/],
    ['for x in if true { return 1 } else { return 2 } { }\n  1', /A for loop needs a list to visit/],
    ['array_append([1], "two")', /Expected Int, got String/],
    ['array_append(1, 2)', /Expected an Array as the first argument/],
    ['array_append([1])', /Wrong argument count for array_append/],
    ['[1, 2', /Expected \]/],
    ['[1, , 2]', /Expected an expression/],
    ['[,]', /Expected an expression/],
    ['array_count([1],)', /Expected an expression/]
  ];
  for (const [body, message] of cases) {
    assert.throws(() => compiler.compileGame('fn bad(size: Int) -> Int {\n  ' + body + '\n}', { host: true }),
      error => error instanceof SyntaxError && message.test(error.message) || assert.fail(body + ' -> ' + error.message));
  }
  assert.throws(() => compiler.compileGame('fn array_append(a: Int) -> Int { a }', { host: true }), /array_append/);
});

test('a return inside a for loop leaves the function, and nested returns keep the module valid', () => {
  const source = `fn find(rows: Array[Array[Int]], wanted: Int) -> Int {
  for row in rows {
    for value in row {
      if value == wanted { return value } else { if value == 0 { return -1 } }
    }
  }
  for row in rows { return 100 }
  200
}`;
  const loaded = hosted.load(source, compiler);
  assert.equal(loaded.run('find', [[1], [2, 0]], 2), 2);
  assert.equal(loaded.run('find', [[1], [2, 0]], 5), -1);
  assert.equal(loaded.run('find', [[1]], 5), 100);
  assert.equal(loaded.run('find', [], 5), 200);
});
