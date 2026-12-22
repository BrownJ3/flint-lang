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
}, { browser: read('std/browser.fl'), form: read('std/form.fl') },
seed, hosted, require('../runtime/typecheck'), require('../runtime/codegen'));

const program = read('tests/fixtures/optionals.fl');

// optionals_test.go runs the same calls on the server runtime.
for (const memory of [false, true]) {
  const app = hosted.load(program, compiler, {}, { memory });
  const place = memory ? 'inside' : 'outside';

  test('optional values give the expected results ' + place + ' memory', () => {
    for (const [name, args, expected] of JSON.parse(read('tests/fixtures/optionals.json'))) {
      assert.deepEqual(app.run(name, ...args), expected, name + JSON.stringify(args));
    }
  });

  test('a record from outside may leave out only optional fields, ' + place + ' memory', () => {
    for (const person of [{}, { nickname: 'A' }, { name: null }, { name: 'Ada', nickname: 4 }, { name: 'Ada', other: 1 },
      { name: 'Ada', nickname: undefined }]) {
      assert.throws(() => app.run('display', person), hosted.TypeErrorAtBoundary, JSON.stringify(person));
    }
  });

  test('host functions send and receive optional values, ' + place + ' memory', () => {
    const seen = [];
    const source = `type Row { size: Int? }
extern fn swap(size: Int?, name: String?, row: Row?) -> Array[Int]?
fn run(give: Bool) -> Int {
  let result = if give { swap(some(0), some(""), some(Row(none))) } else { swap(none, none, none) }
  match result { some(items) { array_count(items) } none { -1 } }
}`;
    const swapped = hosted.load(source, compiler, { swap: (...args) => { seen.push(args); return args[0] === null ? null : []; } }, { memory });
    assert.equal(swapped.run('run', true), 0);
    assert.equal(swapped.run('run', false), -1);
    assert.deepEqual(seen, [[0, '', { size: null }], [null, null, null]]);
  });
}

test('mistakes with optional values point at the right source', () => {
  const cases = [
    ['size + maybe', /Line 3, column 10: This Int\? value may be missing/],
    ['if maybe == none { 1 } else { 2 }', /Line 3, column 6: This Int\? value may be missing/],
    ['if none == maybe { 1 } else { 2 }', /column 6: This none needs a type.*use match/s],
    ['maybe', /Line 3, column 3: Expected Int, got Int\?.*value_or/s],
    ['let x: Int? = 4\n  1', /column 17: Expected Int\?, got Int.*some\(value\)/s],
    ['let x: Int? = some("a")\n  1', /column 22: Expected Int, got String/],
    ['let x = none\n  1', /column 11: This none needs a type/],
    ['let none = 1\n  1', /none is the missing optional value/],
    ['let x: Int = none\n  1', /column 16: Expected Int, got none/],
    ['let x: Int?? = none\n  1', /can't hold another optional/],
    ['let x = some(maybe)\n  1', /column 16: This value is already optional/],
    ['let x: Missing? = none\n  1', /Unknown or unavailable type Missing/],
    ['some()', /Wrong argument count for some/],
    ['value_or(maybe)', /Wrong argument count for value_or/],
    ['value_or(size, 1)', /column 12: value_or needs an optional value, got Int/],
    ['value_or(maybe, "a")', /column 19: Expected Int, got String/],
    ['value_or(maybe, maybe)', /column 19: Expected Int, got Int\?/],
    ['let x = array_get([maybe], 0)\n  1', /array_get can't read a list of optional values/],
    ['for x in some([1]) { }\n  1', /This Array\[Int\]\? value may be missing/],
    ['array_count(some([1]))', /This Array\[Int\]\? value may be missing/],
    ['let x = array_get(3, 0)\n  1', /Expected an Array as the first argument/],
    ['let x = array_get([3], "a")\n  1', /Expected Int, got String/],
    ['match maybe { some(x) { x } }', /Missing cases for Int\?: none/],
    ['match maybe { none { 1 } }', /Missing cases for Int\?: some/],
    ['match maybe { }', /Missing cases for Int\?: some, none/],
    ['match maybe { some(x) { x } none { 1 } none { 2 } }', /Duplicate case none/],
    ['match maybe { some(x) { x } none(y) { 1 } }', /none has no value to name/],
    ['match maybe { some(x) { x } other(y) { 1 } }', /Unknown case other for Int\?.*some\(value\) and none/s],
    ['match maybe { some { 1 } none { 1 } }', /Expected \(/],
    ['match maybe { some(x) { x } none { "a" } }', /Expected Int, got String/],
    ['match size { some(x) { x } none { 1 } }', /Match needs a choice/],
    ['person.name\n  1', /column 3: This Person\? value may be missing/],
    ['maybe?', /\? needs a choice/]
  ];
  for (const [body, message] of cases) {
    const source = 'type Person { name: String }\nfn bad(size: Int, maybe: Int?, person: Person?) -> Int {\n  ' + body + '\n}';
    assert.throws(() => compiler.compileGame(source, { host: true }), error => {
      const text = error.message + '\n' + (error.diagnostic?.hint ?? '');
      return error instanceof SyntaxError && message.test(text) || assert.fail(body + ' -> ' + text);
    });
  }
  for (const name of ['some', 'value_or', 'array_get']) {
    assert.throws(() => compiler.compileGame('fn ' + name + '(a: Int) -> Int { a }', { host: true }), new RegExp('constructor ' + name));
  }
  assert.throws(() => compiler.compileGame('fn bad(size: Int?) -> Int { 1 }'), /Unknown or unavailable type Int\?/);
});

test('sprite code can use the list and optional names for its own functions', () => {
  for (const name of ['some', 'value_or', 'array_get', 'array_count', 'array_at', 'array_append']) {
    const source = `fn ${name}(a: Int, b: Int) -> Int { a + b }\nfn go(x: Int) -> Int { ${name}(x, 2) }`;
    const app = new WebAssembly.Instance(new WebAssembly.Module(compiler.compileGame(source).bytes));
    assert.equal(app.exports.go(3), 5, name);
  }
});

test('a choice can still have a case named none', () => {
  const source = `choice Pick { one: Int
  none: String }
fn run(pick: Pick) -> String { match pick { one(n) { "one" } none(why) { why } } }`;
  const app = hosted.load(source, compiler);
  assert.equal(app.run('run', { case: 'none', value: 'why' }), 'why');
  assert.throws(() => compiler.compileGame(source.replace('none(why) { why }', 'none { "a" }'), { host: true }), /Name the value of this case/);
});

test('bound forms accept optional text and numbers, and explain why not Bool?', () => {
  const form = type => `import std.form[Draft]
type Draft { value: ${type} }
fn submit_form(input: Draft) -> Bool { true }`;
  for (const type of ['String?', 'Int?', 'Float?']) {
    const compiled = compiler.compileGame(form(type), { host: true, target: 'browser' });
    assert.equal(compiled.recordTypes.get('DraftLabels')[0].type, 'String');
  }
  assert.throws(() => compiler.compileGame(form('Bool?'), { host: true, target: 'browser' }), /can't be Bool\?/);
  assert.throws(() => compiler.compileGame(form('Array[Int]?'), { host: true, target: 'browser' }), /A bound form field needs type/);
});
