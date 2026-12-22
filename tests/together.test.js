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

const program = read('tests/fixtures/together.fl');
const expected = x => [String(x * 3), x > 0 ? 'found ' + x : 'nothing at ' + x, String(x + 3)].join(' ');

test('a together block on the server gives the same answers as separate calls', () => {
  for (const memory of [false, true]) {
    const app = hosted.load(program, compiler, {}, { memory });
    for (const x of [-2, 0, 1, 7]) {
      assert.equal(app.run('apart', x), '<apart> ' + expected(x));
      assert.equal(app.run('joined', x), '<joined> ' + expected(x));
    }
  }
});

test('a together block in the browser calls each server function and uses the results', async () => {
  const page = program + `
fn page(x: Int) -> String {
  together {
    let p = point(x)
    let found = lookup(x)
    let items = numbers(x + 3)
    let name = label("page")
  }
  describe(p, found, items, name)
}
`;
  const server = hosted.load(program, compiler);
  for (const memory of [false, true]) {
    const calls = [];
    const app = hosted.load(page, compiler, {}, {
      target: 'browser', memory,
      transport: async (name, args) => { calls.push(name); return server.run(name, ...args); }
    });
    assert.equal(await app.runAsync('page', 4), '<page> ' + expected(4));
    // Sorted, because the calls' order isn't promised once they run at the same time.
    assert.deepEqual(calls.sort(), ['label', 'lookup', 'numbers', 'point']);
  }
});

test('together blocks explain each rule they break', () => {
  const head = `type Spot {
  x: Int
}
choice Checked {
  ok: Int
  bad: String
}
server fn twice(x: Int) -> Int { x * 2 }
server fn spot(x: Int) -> Spot { Spot(x) }
server fn check(x: Int) -> Checked { ok(x) }
fn helper(x: Int) -> Int { x }
server fn run(x: Int) -> Int {
`;
  const cases = [
    ['together {\n let a = twice(x)\n let b = twice(a)\n }\n b', /a comes from this together block, so the calls in it can't use it/],
    ['together {\n let a = twice(b)\n let b = twice(x)\n }\n b', /b comes from this together block/],
    ['together {\n let p = spot(x)\n let b = twice(p.x)\n }\n b', /p comes from this together block/],
    ['together {\n let a = twice(x)\n let b = twice(if a > 0 { 1 } else { 2 })\n }\n b', /a comes from this together block/],
    ['together {\n let r = check(x)\n let b = twice(match r { ok(v) { v } bad(m) { 0 } })\n }\n b', /r comes from this together block/],
    ['together {\n let a = twice(x)\n let b = check(x)?\n }\n a', /must call a server function directly/],
    ['together {\n let a = twice(twice(x))\n let b = twice(x)\n }\n b', /twice is called inside an argument in a together block/],
    ['together {\n let a = twice(x)\n let b = twice(if x > 0 { twice(1) } else { 2 })\n }\n b', /twice is called inside an argument/],
    ['together {\n let a = twice(x)\n let b = twice(if x > 0 {\n together {\n let c = twice(x)\n let d = twice(x)\n }\n c + d\n } else { 0 })\n }\n b', /can't go inside another together block/],
    ['together {\n let a = twice(x)\n let b = twice(a + 1)\n }\n b', /a comes from this together block/],
    ['together {\n let a = twice(x)\n }\n a', /A together block needs from 2 to 16 calls/],
    ['together {\n let a = twice(x)\n let b = helper(x)\n }\n b', /helper is not a server function/],
    ['together {\n let a = twice(x)\n var b = twice(x)\n }\n b', /only holds let lines that call server functions/],
    ['together {\n let a = twice(x)\n twice(x)\n }\n a', /only holds let lines/],
    ['together {\n let a = twice(x)\n let b = twice(x) + 1\n }\n b', /must call a server function directly/],
    ['together {\n let a = twice(x)\n let a = twice(x)\n }\n a', /Duplicate name a/],
    ['let a = 1\n together {\n let a = twice(x)\n let b = twice(x)\n }\n b', /Duplicate name a/],
    ['together {\n let a = twice(x)\n let b = twice(x)\n }', /Add a final expression after the together block/],
    ['together {\n let a: Bool = twice(x)\n let b = twice(x)\n }\n b', /Expected Bool, got Int/],
    ['together {\n' + ' let a0 = twice(x)\n'.repeat(1) + Array.from({ length: 16 }, (_, i) => ' let a' + (i + 1) + ' = twice(x)\n').join('') + ' }\n a1', /from 2 to 16 calls/]
  ];
  for (const [body, message] of cases) {
    assert.throws(() => hosted.load(head + body + '\n}\n', compiler), message, body);
  }
  // Helpers made only from server calls' results are fine once the block has finished.
  assert.equal(hosted.load(head + 'together {\n let a = twice(x)\n let b = twice(x + 1)\n }\n twice(a + b)\n}\n', compiler).run('run', 1), 12);
  const sixteen = 'together {\n' + Array.from({ length: 16 }, (_, i) => ' let a' + i + ' = twice(x)\n').join('') + ' }\n a15';
  assert.equal(hosted.load(head + sixteen + '\n}\n', compiler).run('run', 3), 6);
});

test('browser code may only put server functions in a together block', () => {
  const page = `server fn twice(x: Int) -> Int { x * 2 }
extern fn stamp() -> Int
fn helper(x: Int) -> Int { x }
fn page(x: Int) -> Int {
  together {
    let a = twice(x)
    let b = CALL
  }
  a + b
}
`;
  const options = { target: 'browser', transport: async () => 0 };
  assert.throws(() => hosted.load(page.replace('CALL', 'stamp()'), compiler, { stamp: () => 1 }, options), /stamp is not a server function/);
  assert.throws(() => hosted.load(page.replace('CALL', 'helper(x)'), compiler, {}, options), /helper is not a server function/);
  assert.throws(() => hosted.load(page.replace('CALL', 'twice(twice(x))'), compiler, {}, options), /twice is called inside an argument/);
});

test('the names from a together block stay in the block\'s own scope', () => {
  const source = `server fn twice(x: Int) -> Int { x * 2 }
server fn run(x: Int) -> Int {
  if x > 0 {
    together {
      let a = twice(x)
      let b = twice(x)
    }
  }
  a
}
`;
  assert.throws(() => hosted.load(source, compiler), /Unknown variable a/);
});
