'use strict';

const { test } = require('node:test');
const assert = require('node:assert/strict');
const { compile } = require('./compiler');

function instantiate(source) {
  return new WebAssembly.Instance(new WebAssembly.Module(compile(source))).exports;
}

test('executes both branches, local mutation, and a call to a later function', () => {
  const wasm = instantiate(`def bounce(x: Float, speed: Float) -> Float
  var next = x + speed
  if next > 1.0
    next = reflect(next)
  end
  next
end
def reflect(x: Float) -> Float
  2.0 - x
end`);
  assert.equal(wasm.bounce(.75, .5), .75);
  assert.equal(wasm.bounce(.25, .5), .75);
  assert.equal(wasm.bounce(.25, .25), .5);
});

test('returns a typed conditional and respects integer precedence', () => {
  const wasm = instantiate(`def choose(x: Int) -> Int
  if x >= 0
    x + 2 * 3
  else
    -2147483648
  end
end`);
  assert.equal(wasm.choose(2), 8);
  assert.equal(wasm.choose(-1), -2147483648);
});

test('rejects invalid source with a location and a reason', () => {
  for (const [body, reason] of [
    ['1 + 0.5', /Expected Int, got Float/],
    ['missing', /Unknown variable/],
    ['if 1\n  2\nelse\n  3\nend', /Expected Bool/],
    ['if true\n  2\nend', /Add an else/],
    ['if true\n  let local = 2\nend\nlocal', /Unknown variable/],
    ['var x = 1\nx = false\nx', /Expected Int, got Bool/],
    ['main(1)', /Expected 0 arguments/],
    ['true', /Expected Int, got Bool/],
    ['2147483648', /outside the range/],
    ['1 @ 2', /Unexpected character/]
  ]) {
    assert.throws(() => compile('def main() -> Int\n' + body + '\nend'), error =>
      error instanceof SyntaxError && /^Line \d+, column \d+:/.test(error.message) && reason.test(error.message));
  }
});

test('keeps game records across frames and starts each frame list empty', () => {
  const wasm = instantiate(`type Counter
  value: Int
end
persistent = game List[Counter](1)
def init() -> Bool
  persistent.push(0)
end
each_frame do |dt|
  let scratch = List[Counter](1)
  if scratch.push(2)
    scratch.each do |item|
      persistent.each do |counter|
        counter.value = counter.value + item.value
      end
    end
  end
end
def total() -> Int
  var result = 0
  persistent.each do |counter|
    result = counter.value
  end
  result
end`);
  assert.equal(wasm.init(), 1);
  assert.equal(wasm.init(), 0);
  wasm.frame(0.016);
  assert.equal(wasm.total(), 2);
  wasm.frame(0.016);
  assert.equal(wasm.total(), 4);
});

test('rejects item escape, scalar type mismatches, and push during iteration', () => {
  const prefix = `type Record
  value: Int
end
rows = game List[Record](3)
each_frame do |dt|
  rows.each do |row|
`;
  for (const [line, reason] of [
    ['let escaped = row', /Copy a scalar field/],
    ['row.value = dt', /Expected Int, got Float/],
    ['rows.push(1)', /Cannot push/]
  ]) assert.throws(() => compile(prefix + line + '\nend\nend'), reason);
});

test('Flint positions match both JavaScript baselines for 600 frames', () => {
  const simulation = require('./experiments/sprites/simulation');
  const flint = require('./experiments/sprites/sprite-flint').create({ compileGame: require('./compiler').compileGame }, simulation);
  const objects = simulation.create('objects');
  const arrays = simulation.create('arrays');
  const actual = new Float32Array(simulation.count * 2);
  const expected = actual.slice();
  for (let frame = 0; frame <= 600; frame++) {
    flint.positions(actual);
    for (const baseline of [objects, arrays]) {
      baseline.positions(expected);
      assert.deepEqual(actual, expected, 'frame ' + frame);
      baseline.step();
    }
    flint.step();
  }
});

test('fn and brace blocks preserve types, branching, and record iteration', () => {
  const wasm = instantiate(`type Counter {
  value: Int
}
counters = game List[Counter](1)

fn init() -> Bool { counters.push(0) }

each_frame { |dt|
  counters.each { |item|
    item.value = item.value + 1
  }
}

fn total() -> Int {
  var sum = 0
  counters.each { |item|
    sum = item.value
  }
  while sum < 2 { sum = sum + 1 }
  if sum > 2 { sum } else if sum == 2 { 2 } else { 0 } // final expression
}`);
  assert.equal(wasm.init(), 1);
  assert.equal(wasm.total(), 2);
  for (let i = 0; i < 3; i++) wasm.frame(0);
  assert.equal(wasm.total(), 3);
});

test('a braced function reports its missing closing brace', () => {
  assert.throws(() => compile('fn main() -> Int {\n  1'), /Expected a closing brace/);
});

test('and and or short-circuit and use Boolean precedence', () => {
  const wasm = instantiate(`fn unsafe(divisor: Int) -> Bool { 1 / divisor == 1 }

fn both(left: Bool, divisor: Int) -> Bool { left and unsafe(divisor) }

fn either(left: Bool, divisor: Int) -> Bool { left or unsafe(divisor) }

fn precedence() -> Bool {
  2 + 2 == 4 or false and unsafe(0)
}

fn grouped(divisor: Int) -> Bool {
  (true or false) and unsafe(divisor)
}

fn unary() -> Bool { -2 * 3 == -6 and 4 + 4 != 7 }`);
  assert.equal(wasm.both(0, 0), 0);
  assert.equal(wasm.either(1, 0), 1);
  assert.equal(wasm.both(1, 1), 1);
  assert.equal(wasm.either(0, 2), 0);
  assert.throws(() => wasm.both(1, 0), WebAssembly.RuntimeError);
  assert.throws(() => wasm.either(0, 0), WebAssembly.RuntimeError);
  assert.equal(wasm.precedence(), 1);
  assert.throws(() => wasm.grouped(0), WebAssembly.RuntimeError);
  assert.equal(wasm.unary(), 1);
});

test('and and or require Bool on both sides, even for an unreachable operand', () => {
  for (const body of ['1 and true', 'false and 1', '1 or false', 'true or 1']) {
    assert.throws(() => compile('fn main() -> Bool { ' + body + ' }'), /Expected Bool, got Int/);
  }
});
