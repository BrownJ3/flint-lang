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
}, {}, seed, hosted, require('../runtime/typecheck'), require('../runtime/codegen'));

// text_test.go runs the same calls on the server runtime.
for (const memory of [false, true]) {
  test('text, conversions, and copies give the expected results with memory ' + memory, () => {
    const app = hosted.load(read('tests/fixtures/text.fl'), compiler, {}, { memory });
    for (const [name, args, expected] of JSON.parse(read('tests/fixtures/text.json'))) {
      assert.deepEqual(app.run(name, ...args), expected, name + JSON.stringify(args));
    }
    for (const value of [3e9, -3e9]) assert.throws(() => app.run('whole', value), /went past the largest or smallest Int/);
  });
}

// numbers_test.go runs the same calls on the server runtime.
for (const memory of [false, true]) {
  test('Long, Decimal, and dates give the expected results with memory ' + memory, () => {
    const app = hosted.load(read('tests/fixtures/numbers.fl'), compiler, {}, { memory });
    for (const [name, args, expected] of JSON.parse(read('tests/fixtures/numbers.json'))) {
      const result = app.run(name, ...args);
      assert.deepEqual(result, expected, name + JSON.stringify(args));
    }
    for (const [name, args, message] of [
      ['long_plus', [Number.MAX_SAFE_INTEGER, 1], /largest or smallest Long/], ['long_times', [3e9, -4e9], /largest or smallest Long/],
      ['plus', [5e11, 0.0001], /largest or smallest Decimal/], ['times', [1e6, 1e6], /largest or smallest Decimal/],
      ['times', [5e11, 1.0001], /largest or smallest Decimal/], ['over', [5e11, 0.0001], /largest or smallest Decimal/],
      ['over', [1, 0], /divide by zero/], ['long_math', [1, 0], /divide by zero/], ['narrow', [3e9], /largest or smallest Int/],
      ['from_float', [1e15], /largest or smallest Decimal/], ['from_long', [6e11], /largest or smallest Decimal/],
      ['plus', [0.00001, 0], /Expected Decimal/], ['long_plus', [1.5, 0], /Expected Long/], ['long_plus', [2 ** 53, 0], /Expected Long/]
    ]) assert.throws(() => app.run(name, ...args), message, name + JSON.stringify(args));
  });
}

test('both lexers read values inside text the same way', () => {
  const tokenize = compiler.tokenize;
  for (const input of ['"a#{b}c"', '"#{a}#{b}"', '"x#{f("y#{z}")}"', '"#{match a { b(c) { "}" } }}" }', String.raw`"\#{a} # #a \\#{b}"`, 'a += 1 % 2', '"a" // #{']) {
    assert.deepEqual(tokenize(input), seed.tokenize(input), input);
  }
  for (const bad of ['"a #{b', '"a #{b}', '"a #{b} c', '"#{"a}"', '"#{a // b}"', '"a', '!a', "'a'"]) {
    let expected;
    assert.throws(() => seed.tokenize(bad), error => { expected = error.diagnostic; return true; });
    assert.throws(() => tokenize(bad), error => { assert.deepEqual(error.diagnostic, expected, bad); return true; });
  }
});

test('an app keeps its own function, record case, or name that matches a new text function', () => {
  const app = hosted.load(`choice Look { find: Int
  round: String }
fn split(a: Int, b: Int) -> Int { a / b }
fn run() -> Int {
  let upper = split(8, 2)
  match find(upper) { find(n) { n }
    round(t) { 0 } }
}`, compiler);
  assert.equal(app.run('run'), 4);
});

test('mistakes with the new syntax say what to write', () => {
  const record = 'type P { a: Int\n b: String }\nchoice C { x: Int\n y: String }\n';
  for (const [source, message, hint] of [
    ['fn f() -> Int { break }', /break only works inside a loop/, null],
    ['fn f(a: Int) -> Int { while true { continue\n f(a) }\n 1 }', /unreachable after a continue/, null],
    ['fn f(a: Int) -> String { "a" + a }', /Expected String, got Int/, /#\{value\}/],
    ['fn f(a: Int) -> Float { a + 1.5 }', /Expected Int, got Float/, /to_float/],
    ['fn f(a: Float) -> Float { a % 2.0 }', /% needs whole numbers/, null],
    ['fn f(a: String) -> String { a.trim() }', /aren't called with a dot/, /trim\(a\)/],
    ['fn f(p: P) -> Int { p.c }', /Unknown field c/, /P has a, b/],
    ['fn f(p: P) -> P { p.a = 3\n p }', /fields can't change/, /p = p with \{ a: value \}/],
    ['fn f(p: P) -> P { p with { a: "x" } }', /Expected Int, got String/, null],
    ['fn f(p: P) -> P { p with { a: 1, a: 2 } }', /already changed/, null],
    ['fn f(p: P) -> P { p with {} }', /at least one field/, null],
    ['fn f(p: P?) -> P { p with { a: 1 } }', /may be missing/, null],
    ['fn f(c: C) -> Int { c.x }', /C is a choice/, /match/],
    ['fn f(a: Int) -> Int { a.b }', /Int has no fields/, null],
    ['fn f() -> Int { z.b }', /Unknown variable z/, null],
    ['fn f(a: Bool) -> String { "#{a}" }', /Bool has no text/, /yes/],
    ['fn f(a: P) -> String { "#{a}" }', /this is P/, null],
    ['fn f(a: Int?) -> String { "#{a}" }', /may be missing/, null],
    ['fn f() -> String { "#{}" }', /Expected an expression/, null],
    ['fn f(a: Bool) -> Bool { !a }', /Unexpected character "!"/, /not/],
    ['fn f(a: Int) -> Bool { not a }', /Expected Bool, got Int/, null],
    ['fn f(a: Long) -> Decimal { a + 1 }', /Expected Decimal, got Long/, null],
    ['fn f(a: Long, b: Int) -> Long { a + b }', /Expected Long, got Int/, /to_long/],
    ['fn f(a: Decimal) -> Decimal { a % 2 }', /% needs whole numbers/, null],
    ['fn f(a: Long) -> Long { a + 1.5 }', /only whole numbers/, null],
    ['fn f() -> Decimal { 1.23456 }', /at most four digits/, null],
    ['fn f() -> Int { 3000000000 }', /outside the range of Int/, /Long/],
    ['fn f(a: String) -> Int { round(a) }', /Expected Float, got String/, null],
    ['fn f() -> Int { let a = 1\n a += 1\n a }', /Cannot assign to immutable binding a/, /var/]
  ]) {
    assert.throws(() => compiler.compileGame(record + source, { host: true }), error => {
      assert.match(error.message, message, source);
      if (hint) assert.match(error.diagnostic.hint, hint, source);
      return true;
    }, source);
  }
});

test('common mistakes are reported where they are', () => {
  const at = (source, line, column, message, hint, options = {}) => assert.throws(() => compiler.compileGame(source, { host: true, ...options }), error => {
    assert.match(error.message, message, source);
    assert.deepEqual([error.diagnostic.line, error.diagnostic.column], [line, column], source);
    if (hint) assert.match(error.diagnostic.hint, hint, source);
    return true;
  }, source);
  at('fn f() -> Int {\n  while true {\n    1\n', 2, 14, /brace is never closed/, /Add a \}/);
  at('fn f() -> Int {\n  if true { 1 } else { 2\n}\n\nfn g() -> Int { 1 }', 1, 15, /brace is never closed/);
  at('fn f(a: Int) -> Int { let b = a + 1 }', 1, 27, /final expression/, /To return b/);
  at('fn f(a: Int) -> Int { if a = 1 { 1 } else { 2 } }', 1, 28, /Use == to compare/);
  at('fn f(a: Int) -> Int { while a = 1 { a }\n 1 }', 1, 31, /Use == to compare/);
  at('fn f(a: Int) -> Int { if a == 1 { 1 } else { "b" } }', 1, 46, /Expected Int, got String/);
  at('type P { type: String }', 1, 10, /field name/, /type is a reserved word/);
  at('fn f(for: Int) -> Int { 1 }', 1, 6, /Expected/, /for is a reserved word/);
  at('fn f(a: Int?) -> Int { match a { some(x) { match a { some(x) { x } none { 0 } } } none { 1 } } }', 1, 59, /Duplicate name x/, /another name/);
});

test('break and continue are refused in a loop\'s own condition or list', () => {
  for (const [source, message] of [
    ['fn f() -> Int { var s = 0\n for i in [1, 2] { while (if i == 2 { break } else { false }) { s = s } }\n s }', /break can't be used in a loop's own/],
    ['fn f() -> Int { var j = 0\n for i in [1, 2] { while (if i == 2 { continue } else { j < 2 }) { j += 1 } }\n j }', /continue can't be used in a loop's own/],
    ['fn f(xs: Array[Int]) -> Int { var s = 0\n for i in xs { for j in (if i == 2 { continue } else { xs }) { s += j } }\n s }', /continue can't be used in a loop's own/],
    ['fn f(a: Bool) -> Int { 1 + if a { return 1 } else { return 2 } }', /never gives a value/],
    ['type Long { a: Int }\nfn f() -> Int { 1 }', /Long is already a type/]
  ]) assert.throws(() => compiler.compileGame(source, { host: true }), message, source);
  assert.throws(() => compiler.compileGame('fn f(a: Long, b: Long) -> Long { a + b }'), /Long needs the hosted/);
  const nested = hosted.load('fn f() -> Int { var s = 0\n while (if s < 3 { var t = 0\n while true { t += 1\n if t > 2 { break } }\n t == 3 } else { false }) { s += 1 }\n s }', compiler);
  assert.equal(nested.run('f'), 3);
});
