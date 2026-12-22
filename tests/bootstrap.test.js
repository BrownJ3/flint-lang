'use strict';

const { test } = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const seed = require('../compiler');
const hosted = require('../hosted');
const { bootstrapLexer, bootstrapExpressionParser } = require('../runtime/bootstrap');

const root = join(__dirname, '..');
const read = path => readFileSync(join(root, path), 'utf8');
const source = read('compiler/lexer.fl');
const tokenize = bootstrapLexer(source, seed, hosted);
const library = { browser: read('std/browser.fl'), storage: read('std/storage.fl'), form: read('std/form.fl'), collection: read('std/collection.fl') };
const stageOne = seed.withStandardLibrary(library, tokenize);

test('Flint lexer matches the seed lexer on real source files and language boundaries', () => {
  for (const input of [
    source, read('feedback/server.fl'), read('feedback/browser.fl'), ...Object.values(library),
    '', '# note\r\n\tfn name_123() -> Float { 1.5 / 2.0 } // note\r',
    'import fn def if else end true false type game each_frame do extern server while and or let var anderson order',
    '-> == != <= >= { } ( ) : , + * / = < > . [ ] | -',
    '0 10.02 5. .4 2e8 12_name',
    String.raw`"a\u00e9f" "quote: \" \\ \/ \b \f \n \r \t" "🙂" "// #"`
  ]) assert.deepEqual(tokenize(input), seed.tokenize(input));

  for (const bad of ['\r\n   @', '  !', '"bad \\f', '"\\q"', '"\\u12"', '"\t"', '"\0"', '🙂', ';']) {
    let expected;
    assert.throws(() => seed.tokenize(bad), error => { expected = error.message; return true; });
    assert.throws(() => tokenize(bad), error => error instanceof SyntaxError && error.message === expected);
  }
});

test('the bootstrapped lexer scans its own source and produces identical WASM on a second build', () => {
  const first = seed.compileGame(source, { host: true });
  const second = stageOne.compileGame(source, { host: true });
  assert.deepEqual(second.bytes, first.bytes);
  assert.deepEqual(second.literals, first.literals);
});

test('feedback server and page compile to the same modules through the Flint lexer', () => {
  const server = read('feedback/server.fl');
  const browser = read('feedback/browser.fl');
  const reference = seed.withStandardLibrary(library);
  const shared = stageOne.browserInterface(server);
  assert.equal(shared, reference.browserInterface(server));
  for (const [target, input] of [['server', server], ['browser', shared + '\n' + browser]]) {
    const options = { host: true, target, wraps: true };
    assert.deepEqual(stageOne.compileGame(input, options).bytes, reference.compileGame(input, options).bytes);
  }
});

const expressionSource = read('compiler/expressions.fl');
const standaloneExpressions = expressionSource + '\nextern fn parse_name_or_if(cursor: Int) -> ParsedExpression\n';
const makeExpressionParser = bootstrapExpressionParser(expressionSource, stageOne, hosted);
const stageTwo = seed.withStandardLibrary(library, tokenize, makeExpressionParser);

test('the Flint expression parser agrees with the seed on grouping, precedence, and calls', () => {
  const program = `fn identity(value: Int) -> Int { value }
fn arithmetic() -> Int { identity(-(2 + 3) * 4 + 24 / 3 - 2 - 1) }
fn logic() -> Bool { false or (3 >= 2 and 4 > 3 and 2 <= 3 and 2 < 3) and 2 != 3 }
fn conditional() -> Int { identity(if 1 == 1 { identity(7) } else { 0 }) }`;
  const first = seed.compileGame(program);
  const next = stageTwo.compileGame(program);
  assert.deepEqual(next.bytes, first.bytes);
  const exports = new WebAssembly.Instance(new WebAssembly.Module(next.bytes)).exports;
  assert.equal(exports.arithmetic(), -15);
  assert.equal(exports.logic(), 1);
  assert.equal(exports.conditional(), 7);

  for (const expression of ['(1 + 2', '1 +', 'identity(1,)', '-)', 'if 1 == { 2 }']) {
    const bad = 'fn main() -> Int { ' + expression + ' }';
    let expected;
    assert.throws(() => seed.compileGame(bad), error => { expected = error.message; return true; });
    assert.throws(() => stageTwo.compileGame(bad), error => error instanceof SyntaxError && error.message === expected);
  }
});

test('the Flint expression parser rebuilds itself and the feedback modules identically', () => {
  const reference = seed.withStandardLibrary(library);
  const server = read('feedback/server.fl');
  const browser = read('feedback/browser.fl');
  const shared = stageTwo.browserInterface(server);
  assert.equal(shared, reference.browserInterface(server));
  for (const [target, source] of [
    ['server', standaloneExpressions], ['server', server], ['browser', shared + '\n' + browser]
  ]) {
    const options = { host: true, target, wraps: true };
    const actual = stageTwo.compileGame(source, options);
    const expected = reference.compileGame(source, options);
    assert.deepEqual(actual.bytes, expected.bytes);
    assert.deepEqual(actual.literals, expected.literals);
  }
});

const programSource = read('compiler/program.fl');
const { bootstrapCompiler } = require('../runtime/bootstrap');
const stageThree = bootstrapCompiler({ lexer: source, expressions: expressionSource, program: programSource },
  library, seed, hosted);

test('the full Flint parser rebuilds the compiler frontend and feedback modules', () => {
  const server = read('feedback/server.fl');
  const shared = stageThree.browserInterface(server);
  assert.equal(shared, stageTwo.browserInterface(server));
  for (const [target, input] of [
    ['server', expressionSource + '\n' + programSource],
    ['server', server],
    ['browser', shared + '\n' + read('feedback/browser.fl')],
    ['browser', read('std/browser.fl')]
  ]) {
    const options = { host: true, target, wraps: true };
    const result = stageThree.compileGame(input, options);
    const expected = stageTwo.compileGame(input, options);
    assert.deepEqual(result.bytes, expected.bytes);
    assert.deepEqual(result.literals, expected.literals);
  }
});

test('the Flint parser preserves legacy lists, loops, assignments, and diagnostics', () => {
  const program = `type Counter
  value: Int
end
counters = game List[Counter](1)

def init() -> Bool
  counters.push(0)
end

each_frame do |dt|
  let temporary = List[Counter](1)
  temporary.push(2)
  temporary.each do |item|
    counters.each do |counter|
      counter.value = counter.value + item.value
    end
  end
end

def total() -> Int
  var value = 0
  counters.each do |counter|
    value = counter.value
  end
  if value > 0
    value
  else
    0
  end
end`;
  const module = stageThree.compileGame(program);
  assert.deepEqual(module.bytes, seed.compileGame(program).bytes);
  const wasm = new WebAssembly.Instance(new WebAssembly.Module(module.bytes)).exports;
  assert.equal(wasm.init(), 1);
  wasm.frame(1);
  wasm.frame(1);
  assert.equal(wasm.total(), 4);

  for (const invalid of [
    'import other.browser',
    'type Missing { value Int }',
    'fn f(x Int) -> Int { 1 }',
    'fn f() -> Int { (1 + 2 }',
    'fn f() -> Int {\n  while true {\n    1\n',
    'fn f() -> Int { match 1 { yes(value { value } } }'
  ]) {
    let expected;
    assert.throws(() => stageTwo.compileGame(invalid), error => { expected = error.message; return true; });
    assert.throws(() => stageThree.compileGame(invalid), error => error instanceof SyntaxError && error.message === expected);
  }
});

const typeSource = read('compiler/types.fl');
const bootstrapTypeChecker = require('../runtime/typecheck');
const stageFour = bootstrapCompiler({
  lexer: source, expressions: expressionSource, program: programSource, types: typeSource
}, library, seed, hosted, bootstrapTypeChecker);

test('the Flint checker rebuilds itself and agrees on the compiled feedback modules', () => {
  const server = read('feedback/server.fl');
  const browser = stageFour.browserInterface(server) + '\n' + read('feedback/browser.fl');
  for (const [target, input] of [['server', typeSource], ['server', server], ['browser', browser]]) {
    const options = { host: true, target, wraps: true };
    assert.deepEqual(stageFour.compileGame(input, options).bytes, stageThree.compileGame(input, options).bytes);
  }
});

test('the Flint checker rejects program type errors before the emitter', () => {
  function fromFlintChecker(error) {
    return /runtime[/\\]typecheck\.js/.test(error.stack);
  }
  const invalid = [
    ['fn bad(input: Missing) -> Bool { true }', /Unknown or unavailable type Missing/],
    ['fn bad() -> Int { true }', /Expected Int, got Bool/],
    ['fn bad() -> Bool { false and 1 }', /Expected Bool, got Int/],
    ['fn bad() -> Int {\n  var x = 1\n  x = false\n  x\n}', /Expected Int, got Bool/],
    ['type Entry { count: Int }\nfn bad() -> Entry { Entry("two") }', /Expected Int, got String/, true],
    ['fn bad(entries: Array[Int]) -> Int { array_at(entries, false) }', /Expected Int, got Bool/, true],
    ['choice Answer {\n  yes: Int\n  no: String\n}\nfn bad(answer: Answer) -> Int { match answer { yes(n) { n } } }', /Missing cases for Answer: no/, true]
  ];
  for (const [input, expected, hostedTypes = false] of invalid) {
    assert.throws(() => stageFour.compileGame(input, { host: hostedTypes }),
      error => error instanceof SyntaxError && expected.test(error.message) && fromFlintChecker(error));
  }
});

test('the Flint checker preserves legacy fixed-capacity list typing', () => {
  const input = `type Counter { value: Int }
counters = game List[Counter](1)
fn init() -> Bool { counters.push(0) }
each_frame { |dt|
  counters.each { |item|
    item.value = item.value + 1
  }
}`;
  assert.deepEqual(stageFour.compileGame(input).bytes, stageThree.compileGame(input).bytes);
  assert.throws(() => stageFour.compileGame(input.replace('item.value + 1', 'dt')),
    error => /Expected Int, got Float/.test(error.message) && /runtime[/\\]typecheck\.js/.test(error.stack));
});

const wasmSource = read('compiler/wasm.fl');
const bootstrapCodegen = require('../runtime/codegen');
const stageFive = bootstrapCompiler({
  lexer: source, expressions: expressionSource, program: programSource, types: typeSource, wasm: wasmSource
}, library, seed, hosted, bootstrapTypeChecker, bootstrapCodegen);

test('Flint emits byte-identical feedback modules and rebuilds its WebAssembly backend', () => {
  const server = read('feedback/server.fl');
  const browser = stageFive.browserInterface(server) + '\n' + read('feedback/browser.fl');
  for (const [target, input] of [['server', server], ['browser', browser], ['server', wasmSource]]) {
    const options = { host: true, target, wraps: true };
    const result = stageFive.compileGame(input, options);
    const expected = stageFour.compileGame(input, options);
    assert(WebAssembly.validate(result.bytes));
    assert.deepEqual(result.bytes, expected.bytes);
    assert.deepEqual(result.literals, expected.literals);
  }
});

test('Flint encodes signed integer limits, wide indices, and Float constants', () => {
  const filler = Array.from({ length: 130 }, (_, i) => 'fn fill_' + i + '() -> Int { ' + i + ' }').join('\n');
  const input = filler + `
fn large_index() -> Int { fill_129() }
fn int_min() -> Int { -2147483648 }
fn int_max() -> Int { 2147483647 }
fn negative_zero() -> Float { -0.0 }
`;
  const result = stageFive.compileGame(input);
  assert.deepEqual(result.bytes, stageFour.compileGame(input).bytes);
  const wasm = new WebAssembly.Instance(new WebAssembly.Module(result.bytes)).exports;
  assert.equal(wasm.large_index(), 129);
  assert.equal(wasm.int_min(), -2147483648);
  assert.equal(wasm.int_max(), 2147483647);
  assert(Object.is(wasm.negative_zero(), -0));
});

test('the Flint backend preserves game-list memory, Float stores, and frame-list reset', () => {
  const program = `type Point { value: Float }
points = game List[Point](10000)
fn init() -> Bool { points.push(1.25) }
each_frame { |dt|
  let scratch = List[Point](1)
  scratch.push(dt)
  scratch.each { |step|
    points.each { |point| point.value = point.value + step.value }
  }
}
fn total() -> Float {
  var value = 0.0
  points.each { |point| value = point.value }
  value
}
`;
  const result = stageFive.compileGame(program);
  assert.deepEqual(result.bytes, stageFour.compileGame(program).bytes);
  const wasm = new WebAssembly.Instance(new WebAssembly.Module(result.bytes)).exports;
  assert.equal(wasm.init(), 1);
  wasm.frame(0.5);
  wasm.frame(0.5);
  assert.equal(wasm.total(), 2.25);
});

test('early returns leave only the current function and preserve continuing branch values', () => {
  const input = `choice Entry {
  ready: Int
  missing: String
}

fn select(entry: Entry) -> Int {
  let value = match entry {
    ready(number) { number }
    missing(reason) { return -1 }
  }
  value + 1
}

fn guard(flag: Bool) -> Int {
  if flag { return 7 }
  1 / 0
}

fn choose(flag: Bool) -> Int {
  if flag { return 2 } else { return 3 }
}

fn choose_entry(flag: Bool) -> Int {
  if flag { return select(ready(4)) }
  return select(missing("not found"))
}

fn loop_return() -> Int {
  while true { return 8 }
  0
}
`;
  const options = { host: true, wraps: true };
  const result = stageFive.compileGame(input, options);
  const expected = stageFour.compileGame(input, options);
  assert.deepEqual(result.bytes, expected.bytes);
  assert(WebAssembly.validate(result.bytes));
  const app = hosted.load(input, stageFive);
  assert.equal(app.run('guard', true), 7);
  assert.throws(() => app.run('guard', false), WebAssembly.RuntimeError);
  assert.equal(app.run('choose', true), 2);
  assert.equal(app.run('choose', false), 3);
  assert.equal(app.run('choose_entry', true), 5);
  assert.equal(app.run('choose_entry', false), -1);
  assert.equal(app.run('loop_return'), 8);
});

test('early return errors agree in the seed compiler and the Flint compiler', () => {
  for (const [input, message] of [
    ['fn bad(flag: Bool) -> Int {\n  if flag { return "wrong" }\n  1\n}', /Expected Int, got String/],
    ['fn bad() -> Int {\n  return 1\n  2\n}', /Statement is unreachable after a return/],
    ['each_frame { |dt| return 1 }', /Return needs a function with a result type/],
    ['fn bad() -> Int { return }', /Expected an expression/]
  ]) {
    for (const compiler of [seed, stageFive]) {
      assert.throws(() => compiler.compileGame(input, { host: true }), message);
    }
  }
});

test('question mark evaluates its operand once, unwraps success, and skips work on a typed error', () => {
  const input = `type Problem { message: String }

choice Checked {
  accepted: Int
  invalid: Problem
}

choice Outcome {
  finished: Int
  rejected: Problem
  unavailable: String
}

extern fn read_number(ok: Bool) -> Checked
extern fn store_number(value: Int) -> Int

fn run(ok: Bool) -> Outcome {
  let number = -read_number(ok)? + 2
  finished(store_number(number))
}
`;
  const options = { host: true, wraps: true };
  const result = stageFive.compileGame(input, options);
  assert.deepEqual(result.bytes, stageFour.compileGame(input, options).bytes);
  assert(WebAssembly.validate(result.bytes));
  const events = [];
  const app = hosted.load(input, stageFive, {
    read_number(ok) {
      events.push('read');
      return ok ? { case: 'accepted', value: 5 } : { case: 'invalid', value: { message: 'invalid number' } };
    },
    store_number(value) { events.push('store'); return value; }
  });
  assert.deepEqual(app.run('run', true), { case: 'finished', value: -3 });
  assert.deepEqual(events.splice(0), ['read', 'store']);
  assert.deepEqual(app.run('run', false), { case: 'rejected', value: { message: 'invalid number' } });
  assert.deepEqual(events, ['read']);
});

test('question mark rejects non-choices, missing error types, and ambiguous error cases', () => {
  const common = `choice Checked {
  accepted: Int
  invalid: String
}

choice NoMatch {
  done: Int
  numeric_error: Int
}

choice Ambiguous {
  complete: Int
  error_a: String
  error_b: String
}
`;
  for (const [body, message] of [
    ['fn bad() -> Int { 1? }', /\? needs a choice with a success case and one error case/],
    ['fn bad() -> Int { accepted(1)? }', /\? needs a function that returns a choice/],
    ['fn bad() -> NoMatch { done(accepted(1)?) }', /Cannot propagate String into NoMatch/],
    ['fn bad() -> Ambiguous { complete(accepted(1)?) }', /\? has more than one matching error case in Ambiguous/]
  ]) {
    for (const compiler of [seed, stageFive]) {
      assert.throws(() => compiler.compileGame(common + body, { host: true }), message);
    }
  }
});

test('the issue collection requires a matching typed draft and row renderer', () => {
  const server = stageFive.browserInterface(read('issues/server.fl'));
  const browser = read('issues/browser.fl');
  const options = { host: true, target: 'browser' };
  assert(WebAssembly.validate(stageFive.compileGame(server + '\n' + browser, options).bytes));
  assert.throws(() => stageFive.compileGame(server.replace('draft: IssueDraft', 'draft: String') + '\n' + browser, options),
    /A collection record needs id: String and draft: IssueDraft/);
  const wrongRenderer = browser.replace(/fn collection_row[\s\S]*?(?=fn submit_form)/,
    'fn collection_row(parent: String, issue: IssueDraft) -> Bool { true }\n\n');
  assert.throws(() => stageFive.compileGame(server + '\n' + wrongRenderer, options), /Expected IssueDraft, got Issue/);
});

test('seed and self-hosted compilers enforce explicit lexical bindings', () => {
  const good = [
    'fn total(input: Int) -> Int {',
    '  let limit = input + 2',
    '  var count = input',
    '  while count < limit {',
    '    let step = 1',
    '    count = count + step',
    '  }',
    '  if true { let next = count } else { let next = input }',
    '  count',
    '}'
  ].join('\n');
  for (const compiler of [seed, stageFive]) {
    const module = new WebAssembly.Module(compiler.compileGame(good).bytes);
    assert.equal(new WebAssembly.Instance(module).exports.total(5), 7);
    for (const [body, diagnostic] of [
      ['total = 1', /Declare it with let or var/],
      ['let total = 1\ntotal = 2', /immutable binding total/],
      ['input = 2', /immutable binding input/],
      ['let input = 2', /Duplicate name input/],
      ['let total = 1\nvar total = 2', /Duplicate name total/],
      ['let total = 1\nif true { var total = 2 }\ntotal', /Duplicate name total/],
      ['if true { let only_here = 1 }\nonly_here', /Unknown variable only_here/],
      ['var total = later\nlet later = 1\ntotal', /Unknown variable later/],
      ['var total = 1\nwhile false { let step = 1 }\nstep', /Unknown variable step/],
      ['var total = 1\ntotal = false', /Expected Int, got Bool/]
    ]) {
      assert.throws(() => compiler.compileGame('fn bad(input: Int) -> Int {\n' + body + '\n}'), diagnostic);
    }
  }
});
