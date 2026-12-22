'use strict';

const { test } = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const seed = require('../compiler');
const hosted = require('../hosted');
const { bootstrapCompiler } = require('../runtime/bootstrap');
const generateProgram = require('./generate');

const read = path => readFileSync(join(__dirname, '..', path), 'utf8');
const stage = name => read('compiler/' + name + '.fl');
const compiler = bootstrapCompiler({
  lexer: stage('lexer'), expressions: stage('expressions'), program: stage('program'), types: stage('types'), wasm: stage('wasm')
}, { browser: read('std/browser.fl'), form: read('std/form.fl'), collection: read('std/collection.fl'), sqlite: read('std/sqlite.fl') },
seed, hosted, require('../runtime/typecheck'), require('../runtime/codegen'));
const inMemory = (source, bindings = {}) => hosted.load(source, compiler, bindings, { memory: true });

test('records, choices, and lists in memory need no host calls', () => {
  const source = `type Point { x: Int
  y: Float }
choice Shape { dot: Point
  size: Float
  name: Bool }
fn run() -> Float {
  var shapes: Array[Shape] = []
  shapes = array_append(shapes, size(0.0))
  for point in [Point(1, 0.0), Point(3, 1.5)] { shapes = array_append(shapes, dot(point)) }
  let shape = array_at(shapes, array_count(shapes) - 1)
  match shape {
    dot(point) { point.y }
    size(value) { value }
    name(value) { 0.0 }
  }
}`;
  const program = compiler.compileGame(source, { host: true, memory: true });
  assert.equal(program.imports.filter(entry => /^(new|get|tag|case|payload|count|at|append)/.test(entry.name)).length, 0);
  assert.equal(hosted.instantiate(program, {}).run('run'), 1.5);
});

test('the list fixtures give the same results in memory', () => {
  const app = inMemory(read('tests/fixtures/lists.fl'));
  for (const [name, args, expected] of JSON.parse(read('tests/fixtures/lists.json'))) {
    assert.deepEqual(app.run(name, ...args), expected, name);
  }
});

test('generated programs give the same results with values outside and inside memory', () => {
  const programs = Number(process.env.FLINT_PROGRAMS ?? 60);
  let calls = 0, overflows = 0;
  for (let index = 0; index < programs; index++) {
    const program = generateProgram(index);
    const before = hosted.load(program.source, compiler);
    // Start up to 800 bytes before the end of a page, so memory grows partway through the work.
    const after = hosted.load(program.source, compiler, {}, { memory: { start: 65536 - 8 * (index % 100 + 1) } });
    // Many of these programs make numbers that don't fit, and both ways must stop at the same one.
    const outcome = (app, name, args) => {
      try {
        return app.run(name, ...args);
      } catch (error) {
        if (!/whole number/.test(error.message)) throw error;
        overflows++;
        return 'overflow';
      }
    };
    for (const [name, args] of program.calls) {
      assert.deepEqual(outcome(after, name, args), outcome(before, name, args), 'program ' + index + ' ' + name + JSON.stringify(args));
      calls++;
    }
  }
  assert(calls > 0 && calls === programs * 15);
  assert(overflows < calls, 'most calls finish');
});

const growth = `type Link { value: Int
  next: Chain }
choice Chain { link: Link
  done: Float }
type Row { number: Int
  ratio: Float }
fn chain(size: Int) -> Int {
  var head = done(0.5)
  var index = 0
  while index < size {
    head = link(Link(index, head))
    index = index + 1
  }
  var total = 0
  var walking = true
  while walking {
    match head {
      link(entry) {
        if entry.value + 1 != size - total { return -1 }
        total = total + 1
        head = entry.next
      }
      done(value) { walking = value != 0.5 }
    }
  }
  total
}
fn next(row: Row, index: Int) -> Row { Row(index, row.ratio) }
fn fill(rows: Int) -> Int {
  var index = 0
  var row = Row(0, 0.0)
  while index < rows {
    row = next(row, index)
    index = index + 1
  }
  row.number
}`;

test('memory grows during a call without disturbing earlier values', () => {
  const app = inMemory(growth);
  for (const size of [0, 1, 2047, 2048, 2049, 100000, 1000000]) assert.equal(app.run('chain', size), size);
});

const shared = `type Two { left: Tree
  right: Tree }
choice Tree { node: Two
  tip: Int }
fn build(depth: Int) -> Int {
  var tree = tip(1)
  var index = 0
  while index < depth {
    tree = node(Two(tree, tree))
    index = index + 1
  }
  let trees = array_append([tree], tree)
  array_count(trees)
}
fn visit(rounds: Int) -> Int {
  let trees = [tip(1), tip(2)]
  var total = 0
  var index = 0
  while index < rounds {
    for tree in trees { match tree { node(two) { total = -1 } tip(value) { total = total + value } } }
    index = index + 1
  }
  total
}`;

test('putting a deep or shared record in a list does not copy it', () => {
  const app = inMemory(shared.replace('} tip(value)', '}\n tip(value)'));
  assert.equal(app.run('build', 200000), 2);
  assert.equal(app.run('visit', 1000000), 3000000);
});

const listWork = `type Row { values: Array[Int]
  ratios: Array[Float] }
fn numbers(size: Int) -> Int {
  var items: Array[Int] = []
  var index = 0
  while index < size {
    items = array_append(items, index)
    index = index + 1
  }
  index = 0
  for value in items {
    if value != index or array_at(items, index) != value { return -1 }
    index = index + 1
  }
  if index == array_count(items) { index } else { -1 }
}
fn decimals(size: Int) -> Float {
  var items: Array[Float] = [0.5]
  while array_count(items) < size { items = array_append(items, 0.5) }
  var total = 0.0
  for value in items { total = total + value }
  total
}
fn branches(size: Int) -> Array[Array[Int]] {
  var base: Array[Int] = []
  while array_count(base) < size { base = array_append(base, array_count(base)) }
  let left = array_append(base, 100)
  let right = array_append(base, 200)
  let longer = array_append(left, 300)
  [base, left, right, longer, array_append(left, 400)]
}
fn pass(items: Array[Float]) -> Row { Row([array_count(items)], array_append(items, 9.5)) }
fn echo(items: Array[Array[String]]) -> Array[Array[String]] { items }
fn pick(items: Array[Int], index: Int) -> Int { array_at(items, index) }
fn pick_decimal(items: Array[Float], index: Int) -> Float { array_at(items, index) }`;

test('lists in memory grow and share items without changing older lists', () => {
  for (const start of [8, 65536 - 24, 65536 - 8, 65536]) {
    const app = hosted.load(listWork, compiler, {}, { memory: { start } });
    for (const size of [0, 1, 3, 4, 5, 12, 13, 28, 29, 1000, 100000]) assert.equal(app.run('numbers', size), size);
    for (const size of [1, 4, 5, 13, 50000]) assert.equal(app.run('decimals', size), size / 2);
    for (const size of [0, 1, 3, 4, 5, 11, 12, 13]) {
      const base = Array.from({ length: size }, (_, index) => index);
      assert.deepEqual(app.run('branches', size), [base, [...base, 100], [...base, 200], [...base, 100, 300], [...base, 100, 400]]);
    }
    for (const items of [[], [1.5], [1.5, -2.25, 1e100]]) {
      assert.deepEqual(app.run('pass', items), { values: [items.length], ratios: [...items, 9.5] });
    }
    for (const items of [[], [[]], [[], ['a', '🙂', ''], []]]) assert.deepEqual(app.run('echo', items), items);
  }
});

test('a bad list position stops the call with the same error on both paths', () => {
  for (const memory of [false, true]) {
    const app = hosted.load(listWork, compiler, {}, { memory });
    for (const [items, index] of [[[], 0], [[], -1], [[7], 1], [[7], -1], [[7], -2147483648], [[7], 2147483647]]) {
      for (const name of ['pick', 'pick_decimal']) {
        assert.throws(() => app.run(name, items, index), { name: 'RangeError', message: 'Flint array index is out of bounds.' });
      }
    }
    assert.equal(app.run('pick', [7], 0), 7);
  }
});

test('a list past the limit fails clearly, and the next call works', () => {
  const app = inMemory(listWork);
  assert.equal(app.run('numbers', 1500000), 1500000);
  assert.throws(() => app.run('numbers', 20000000), /needs more memory than the 256 MB limit/);
  assert.equal(app.run('numbers', 3), 3);
});

test('a call that needs more than the limit fails clearly, and the next call works', () => {
  const app = inMemory(growth);
  assert.equal(app.run('fill', 15000000), 14999999);
  assert.throws(() => app.run('fill', 20000000), /needs more memory than the 256 MB limit/);
  assert.equal(app.run('chain', 10), 10);
});

test('sprite lists and the heap do not overlap', () => {
  const source = `type Dot { x: Int }
type Note { text: String
  weight: Float }
dots = game List[Dot](3)
fn init() -> Float {
  dots.push(5)
  var index = 0
  var note = Note("a", 1.5)
  while index < 10000 {
    note = Note("b", note.weight + 1.0)
    index = index + 1
  }
  let empty: Array[Int] = []
  var total = 0
  dots.each { |dot| total = total + dot.x + array_count(empty) }
  for item in empty { total = -1 }
  if array_at(array_append(empty, total), 0) == 5 { note.weight } else { -1.0 }
}`;
  assert.equal(inMemory(source).run('init'), 10001.5);
});

test('host functions receive and return plain values', () => {
  const source = `type Box { tag: String
  rows: Array[Int]
  part: Part }
type Part { on: Bool
  ratio: Float }
extern fn swap(box: Box) -> Box
fn run(box: Box) -> Float {
  let next = swap(box)
  let part = next.part
  if part.on { part.ratio } else { 0.0 }
}`;
  const seen = [];
  const app = inMemory(source, { swap(box) { seen.push(box); return { ...box, part: { on: true, ratio: 2.5 } }; } });
  const box = { tag: 'x', rows: [1, 2], part: { on: false, ratio: 1 } };
  assert.equal(app.run('run', box), 2.5);
  assert.deepEqual(seen, [box]);
  assert(Object.isFrozen(seen[0]) && Object.isFrozen(seen[0].part));
  assert.throws(() => app.run('run', { ...box, part: { on: 1, ratio: 1 } }), error => error.input && error.field === 'on');
  const broken = inMemory(source, { swap: () => ({ tag: 'x' }) });
  assert.throws(() => broken.run('run', box), /Expected Box at swap result/);
});

test('paused server calls keep their own memory', async t => {
  if (typeof WebAssembly.Suspending !== 'function') return t.skip('needs WebAssembly promise integration');
  const source = `type Pair { left: Int
  right: Float }
server fn fetch(pair: Pair) -> Pair { pair }
fn run(value: Int) -> Pair {
  let before = Pair(value, 0.5)
  let reply = fetch(before)
  Pair(before.left + reply.left, reply.right)
}`;
  const program = compiler.compileGame(source, { host: true, target: 'browser', memory: true });
  const waiting = [];
  const app = hosted.instantiate(program, {}, (name, [pair]) => new Promise(resolve => waiting.push(() => resolve({ left: pair.left * 10, right: 4 }))));
  const results = [app.runAsync('run', 1), app.runAsync('run', 2)];
  while (waiting.length < 2) await new Promise(setImmediate);
  waiting[1]();
  waiting[0]();
  assert.deepEqual(await Promise.all(results), [{ left: 11, right: 4 }, { left: 22, right: 4 }]);
});

const textWork = `type Pair { a: String
  b: String }
fn same(left: String, right: String) -> Bool { left == right }
fn differ(left: String, right: String) -> Bool { left != right }
fn join(left: String, right: String) -> String { left + right }
fn number(value: Int) -> String { int_text(value) }
fn tidy(value: String) -> String { trim(value) }
fn size(value: String) -> Int { length(value) }
fn literals() -> Array[String] { ["", "plain", "Zoë 🙂", "line\\nbreak", "plain"] }
fn grow(rounds: Int, piece: String) -> String {
  var text = ""
  var i = 0
  while i < rounds {
    text = text + piece
    i = i + 1
  }
  text
}
fn shared(start: String) -> Array[String] {
  let base = start + start
  let first = base + "1"
  let second = base + "2"
  let longer = first + "3"
  [base, first, second, longer, first + "4", base]
}`;

test('text in memory gives the same results as text outside it', () => {
  const texts = ['', 'a', '1234567', '12345678', '123456789', '12345678901234567', 'Zoë 🙂', '\ufeffmark', 'a\u0000b', '\u00a0 \u2003 wide \u3000\ufeff', '\u0085x', 'x'.repeat(255), 'x'.repeat(256), 'é'.repeat(5000)];
  const outside = hosted.load(textWork, compiler);
  for (const start of [8, 65536 - 40, 65536 - 16]) {
    const app = hosted.load(textWork, compiler, {}, { memory: { start } });
    for (const left of texts) {
      for (const name of ['tidy', 'size']) assert.equal(app.run(name, left), outside.run(name, left), name);
      for (const right of texts) {
        assert.equal(app.run('same', left, right), left === right);
        assert.equal(app.run('differ', left, right), left !== right);
        assert.equal(app.run('join', left, right), left + right);
      }
    }
    // Change one byte at each place, so every step of the comparison has to notice.
    const long = 'abcdefghijklmnopqrstuvwxyz';
    for (let i = 0; i < long.length; i++) assert.equal(app.run('same', long, long.slice(0, i) + '!' + long.slice(i + 1)), false);
    for (const value of [0, 1, -1, 9, 10, -10, 1234567890, 2147483647, -2147483648]) assert.equal(app.run('number', value), String(value));
    assert.deepEqual(app.run('literals'), ['', 'plain', 'Zoë 🙂', 'line\nbreak', 'plain']);
  }
});

test('adding to a long text never changes an older one', () => {
  const app = inMemory(textWork);
  for (const start of ['', 'x', 'y'.repeat(127), 'y'.repeat(128), 'é'.repeat(4000)]) {
    const base = start + start;
    assert.deepEqual(app.run('shared', start), [base, base + '1', base + '2', base + '13', base + '14', base]);
  }
  assert.equal(app.run('grow', 100000, 'piece '), 'piece '.repeat(100000));
});

test('many string literals fill more than a page', () => {
  const words = Array.from({ length: 700 }, (_, i) => 'word ' + i + ' ' + 'z'.repeat(100));
  const app = inMemory('fn all() -> Array[String] { [' + words.map(word => JSON.stringify(word)).join(', ') + '] }');
  assert.deepEqual(app.run('all'), words);
});

const reuse = `type Point { x: Int
  y: Int }
choice Found { hit: Point
  miss: String }
fn small(rounds: Int) -> Int {
  var total = 0
  var i = 0
  while i < rounds {
    let point = Point(i, 1)
    let words = "round " + int_text(point.x)
    if words == "round 7" { total = total + point.y }
    i = i + 1
  }
  total
}
fn keep_last(rounds: Int) -> Array[Point] {
  var last = [Point(0, 0)]
  var i = 0
  while i < rounds {
    for step in [1, 2, 3] {
      let next = Point(i, step)
      if step == 2 { last = [next] }
    }
    i = i + 1
  }
  last
}
fn leave(stop: Int) -> Found {
  var i = 0
  while i < 100 {
    let point = Point(i, i * 2)
    for other in [Point(1, 1), Point(2, 2)] {
      if point.x + other.x == stop { return hit(Point(point.x, other.y)) }
    }
    i = i + 1
  }
  miss("none")
}
fn discard(size: Int) -> Array[Point] {
  var items: Array[Point] = []
  var i = 0
  while i < size {
    items = array_append(items, Point(i, i))
    i = i + 1
  }
  for turn in [1, 2, 3] {
    let longer = array_append(items, Point(-1, -1))
    if array_count(longer) != size + 1 { return [] }
  }
  items = array_append(items, Point(7, 7))
  for turn in [1, 2, 3] { let other = [Point(9, 9), Point(9, 9), Point(9, 9)] }
  items
}
fn text_discard(start: String) -> String {
  var text = start + "a"
  text = text + "b"
  for turn in [1, 2, 3] { let longer = text + "lost" }
  text = text + "c"
  for turn in [1, 2, 3] { let other = "over " + int_text(turn) }
  text
}
fn optional_last(rounds: Int) -> Point? {
  var last: Point? = none
  var i = 0
  while i < rounds {
    let made = Point(i, 0)
    match last { some(point) { last = some(Point(point.x + made.x, 1)) } none { last = some(made) } }
    i = i + 1
  }
  last
}`;

test('a loop reuses space without losing anything it keeps', () => {
  const outside = hosted.load(reuse, compiler);
  for (const start of [8, 65536 - 72, 65536 - 24]) {
    const app = hosted.load(reuse, compiler, {}, { memory: { start } });
    for (const [name, ...args] of [['small', 20], ['keep_last', 1], ['keep_last', 50], ['leave', 3], ['leave', 60], ['leave', 500], ['discard', 0],
      ['discard', 3], ['discard', 4], ['discard', 5], ['discard', 100], ['text_discard', 'q'], ['text_discard', 'q'.repeat(300)], ['optional_last', 0], ['optional_last', 9]]) {
      assert.deepEqual(app.run(name, ...args), outside.run(name, ...args), name + '(' + args + ')');
    }
  }
  // Without reuse this needs more than the limit.
  assert.equal(inMemory(reuse).run('small', 10000000), 1);
});

test('a function that builds thousands of records still loads', () => {
  const rows = Array.from({ length: 11000 }, (_, i) => `  total = total + first(Row(${i}, 1, 2, 3, Cell(${i}, some(Cell(1, none)))))`).join('\n');
  const program = inMemory(`type Cell { value: Int
  next: Cell? }
type Row { a: Int
  b: Int
  c: Int
  d: Int
  cell: Cell }
fn first(row: Row) -> Int { row.a }
fn build() -> Int {
  var total = 0
${rows}
  total
}
`);
  assert.equal(program.run('build'), 11000 * 10999 / 2);
});

test('sums share their temporary slots, however many a function has', () => {
  const size = (sums, line) => compiler.compileGame('fn f(a: Int, b: Int) -> Int {\n  var total = 0\n' + line.repeat(sums) + '  total\n}', { host: true, memory: true }).bytes.length;
  // Higher slot numbers take more bytes, so each sum costs the same only while they use the same slots.
  // The lengths written before the code can grow by a few bytes.
  for (const line of ['  total = a + b\n', '  total = a + 1\n', '  total = -a\n', '  total = (a + 1) * b * a * b\n']) {
    const late = size(320, line) - size(300, line), early = size(30, line) - size(10, line);
    assert(late - early < 10, line + late + ' ' + early);
  }
});

const parts = `type Point { x: Int
  y: Int }
type Named { name: String
  at: Point
  size: Float }
choice Move { to: Point
  by: Int
  named: Named }
fn swap(turns: Int) -> Int {
  var p = Point(1, 2)
  var i = 0
  while i < turns {
    p = Point(p.y, p.x + p.y)
    i = i + 1
  }
  p.x * 1000 + p.y
}
fn grow(turns: Int) -> String {
  var n = Named("", Point(0, 0), 0.5)
  var i = 0
  while i < turns {
    n = Named(n.name + int_text(i), Point(i, 3), n.size + 1.0)
    let spare = "spare " + int_text(i)
    i = i + 1
  }
  let at = n.at
  n.name + ":" + int_text(at.x)
}
fn chosen(x: Int) -> Int {
  let point = Point(x, 7)
  match to(Point(point.y, point.x)) {
    by(n) { 0 - n }
    to(place) { place.x * 100 + place.y }
    named(n) { array_count([n]) }
  }
}
fn kept(x: Int) -> Point {
  match to(Point(x, 1)) {
    to(point) { point }
    by(n) { Point(n, n) }
    named(n) { n.at }
  }
}
fn early(x: Int) -> Int {
  match by(x + 1) {
    by(n) { return n }
    to(point) { return point.x }
    named(n) { return 0 }
  }
}
fn last(flag: Bool) -> Point {
  var p = Point(1, 2)
  if flag { p = Point(p.y, p.x) } else { p = Point(8, 9) }
}
type Tag { text: String
  number: Int
  extra: Float }
fn reused(x: Int, y: Int) -> Int {
  let p = Point(if x > 0 { let p = Tag("abc", 42, 0.5)
    p.number } else { y }, 7)
  p.x * 10 + p.y
}
fn reused_text(x: Int) -> String {
  let p = Named(if x > 0 { let p = Tag("right", 42, 0.5)
    p.text } else { "no" }, Point(1, 2), 0.5)
  p.name
}
fn count(x: Int) -> Int { x + 1 }
fn once(x: Int) -> Int {
  let p = Point(count(x), 5)
  p.x + p.x
}`;

test('a record that never leaves its function gives the same answers without being made', () => {
  const calls = [['swap', 0], ['swap', 9], ['grow', 0], ['grow', 40], ['chosen', 3], ['kept', 4], ['early', 5], ['last', true], ['last', false], ['reused', 1, 77], ['reused', 0, 77], ['reused_text', 1], ['once', 6]];
  const outside = hosted.load(parts, compiler, {}, {});
  const app = inMemory(parts);
  for (const [name, ...args] of calls) assert.deepEqual(app.run(name, ...args), outside.run(name, ...args), name);
  assert.equal(app.run('swap', 9), 89144);
  assert.equal(app.run('chosen', 3), 703);
});

test('a loop that only reads the fields of its records needs no memory', () => {
  const app = inMemory(`type Point { x: Int
  y: Int }
fn far(turns: Int) -> Int {
  var p = Point(0, 0)
  var i = 0
  while i < turns {
    p = Point(p.x + 1, i)
    i = i + 1
  }
  p.x
}`);
  assert.equal(app.run('far', 100000000), 100000000);
});

const rows = `type Point { x: Int
  y: Int }
type Four { a: Int
  b: String
  c: Array[Point]
  d: Bool }
type Five { a: Int
  b: Int
  c: Int
  d: Int
  e: Int }
fn points(size: Int) -> Array[Point] {
  var all: Array[Point] = []
  var i = 0
  while i < size {
    all = array_append(all, Point(i, i * 2))
    i = i + 1
  }
  all
}
fn held(size: Int) -> Array[Point] {
  let all = points(size)
  let first = array_at(all, 0)
  var last = first
  for point in all { last = point }
  let more = array_append(array_append(points(3), last), first)
  let other = array_append(all, Point(-1, -2))
  let another = array_append(all, Point(-3, -4))
  [first, last, array_at(more, 3), array_at(more, 4), array_at(other, size), array_at(another, size)]
}
fn nested(size: Int) -> Array[Four] {
  [Four(size, "one", points(size), true), Four(array_count([Point(1, 2), Point(3, 4)]), int_text(size), array_append(points(1), Point(array_count(points(2)), 9)), false)]
}
fn wide(size: Int) -> Array[Five] {
  let five = Five(1, 2, 3, 4, size)
  [five, five, Five(size, 0, 0, 0, 0)]
}
fn given(all: Array[Four], more: Array[Point]) -> Int {
  var total = 0
  for four in all {
    for point in four.c { total = total + point.x * point.y }
    if four.d { total = total + length(four.b) }
  }
  for point in array_append(more, Point(5, 5)) { total = total * 3 + point.x - point.y }
  total
}
fn maybe(all: Array[Point], at: Int) -> Point? { array_get(all, at) }`;

test('records held side by side in a list match records held by address', () => {
  const given = [{ a: 1, b: 'é🙂', c: [{ x: 2, y: 3 }, { x: -4, y: 5 }], d: true }, { a: 0, b: '', c: [], d: false }];
  const calls = [['points', 0], ['points', 9], ['held', 1], ['held', 4], ['held', 5], ['held', 3000], ['nested', 3], ['wide', 7],
    ['given', given, [{ x: 8, y: 1 }]], ['given', [], []], ['maybe', given[0].c, 1], ['maybe', given[0].c, 2], ['maybe', given[0].c, -1]];
  const outside = hosted.load(rows, compiler, {}, {});
  for (const start of [8, 65400, 65520]) {
    const app = hosted.load(rows, compiler, {}, { memory: { start } });
    for (const [name, ...args] of calls) assert.deepEqual(app.run(name, ...args), outside.run(name, ...args), name + ' from ' + start);
  }
});

test('a whole number that does not fit stops the call instead of changing its sign', () => {
  const source = `fn add(a: Int, b: Int) -> Int { a + b }
fn take(a: Int, b: Int) -> Int { a - b }
fn times(a: Int, b: Int) -> Int { a * b }
fn next(a: Int) -> Int { a + 1 }
fn previous(a: Int) -> Int { a - 1 }
fn flip(a: Int) -> Int { -a }
fn share(a: Int, b: Int) -> Int { a / b }`;
  const most = 2147483647, least = -2147483648;
  const numbers = [0, 1, -1, 2, -2, 46340, 46341, -46341, 65536, 1073741824, -1073741824, most, least, most - 1, least + 1];
  const right = { add: (a, b) => a + b, take: (a, b) => a - b, times: (a, b) => a * b };
  for (const app of [hosted.load(source, compiler), inMemory(source)]) {
    const check = (name, args, value) => {
      if (value >= least && value <= most) assert.equal(app.run(name, ...args), value + 0, name + args);
      else assert.throws(() => app.run(name, ...args), /A whole number went past/, name + args);
    };
    for (const a of numbers) {
      for (const b of numbers) for (const [name, work] of Object.entries(right)) check(name, [a, b], work(a, b));
      check('next', [a], a + 1);
      check('previous', [a], a - 1);
      check('flip', [a], 0 - a);
    }
    check('share', [least, -1], 2147483648);
  }
});

test('a sum may pass the limit partway, and is right at the end or stops', () => {
  const forms = ['a + b - c', 'a - b - c', 'a * b + c', 'a * b - c * a', 'a * b + b * c', 'a * b * c', 'a * b * c - a', 'a - (b - c * 3) * 2',
    '-(a + b) + c', 'a * a + b * b + c * c', '(a + b) * (b + c)', '(a * b + c) / 7 + a', '-(a * b)', 'a + 2147483647 - b', 'a * 65536 * 65536 + b'];
  const source = forms.map((form, index) => 'fn f' + index + '(a: Int, b: Int, c: Int) -> Int { ' + form + ' }').join('\n');
  const most = 2147483647n, least = -2147483648n;
  const numbers = [0, 1, -1, 3, -46341, 65536, 1073741824, 2147483647, -2147483648];
  // The right answer when every part fits, and otherwise the parts that might be checked on the way.
  const exact = forms.map(form => new Function('a', 'b', 'c', 'return ' + form.replace(/\d+/g, '$&n')));
  let finished = 0;
  for (const app of [hosted.load(source, compiler), inMemory(source)]) {
    for (const a of numbers) for (const b of numbers) for (const c of numbers) forms.forEach((form, index) => {
      const right = exact[index](BigInt(a), BigInt(b), BigInt(c));
      let result;
      try {
        result = app.run('f' + index, a, b, c);
      } catch (error) {
        assert.match(error.message, /A whole number went past/);
        // Only these forms have parts that are checked before the end.
        if (![5, 6, 7, 8, 9, 10, 11, 14].includes(index)) assert(right > most || right < least, form + ' ' + [a, b, c]);
        return;
      }
      assert.equal(BigInt(result), right, form + ' ' + [a, b, c]);
      finished++;
    });
  }
  assert(finished > 2000);
});

test('loop counters stop at the limit unless the loop itself keeps them below it', () => {
  const source = `fn bounded(from: Int, limit: Int) -> Int {
  var i = from
  while i < limit { i = i + 1 }
  i
}
fn down(from: Int, limit: Int) -> Int {
  var i = from
  while i > limit { i = i - 1 }
  i
}
fn twice(from: Int) -> Int {
  var i = from
  while i < 2147483647 {
    i = i + 1
    i = i + 1
  }
  i
}
fn inner(from: Int) -> Int {
  var i = from
  while i < 2147483647 {
    var j = 0
    while j < 3 {
      i = i + 1
      j = j + 1
    }
  }
  i
}
fn upTo(from: Int) -> Int {
  var i = from
  while i <= 2147483647 { i = i + 1 }
  i
}
fn wrongWay(from: Int) -> Int {
  var i = from
  while i < 0 { i = i - 1 }
  i
}
fn eitherWay(from: Int) -> Int {
  var i = from
  while i < 2147483647 or i > 5 { i = i + 1 }
  i
}`.replaceAll('upTo', 'up_to').replaceAll('wrongWay', 'wrong_way').replaceAll('eitherWay', 'either_way');
  const most = 2147483647, least = -2147483648;
  for (const app of [hosted.load(source, compiler), inMemory(source)]) {
    assert.equal(app.run('bounded', most - 5, most), most);
    assert.equal(app.run('down', least + 5, least), least);
    assert.throws(() => app.run('twice', most - 5), /whole number/);
    assert.throws(() => app.run('inner', most - 5), /whole number/);
    assert.throws(() => app.run('up_to', most - 5), /whole number/);
    assert.throws(() => app.run('wrong_way', least + 5), /whole number/);
    assert.throws(() => app.run('either_way', most - 5), /whole number/);
  }
});
