'use strict';

// Measure the browser runtime in Node. Prints JSON for benchmark_test.go.
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const assert = require('node:assert/strict');
const Flint = require('../compiler');
const FlintHosted = require('../hosted');
const { bootstrapCompiler } = require('../runtime/bootstrap');

const read = path => readFileSync(join(__dirname, '..', path), 'utf8');
const stage = name => read('compiler/' + name + '.fl');
const compiler = bootstrapCompiler({
  lexer: stage('lexer'), expressions: stage('expressions'), program: stage('program'), types: stage('types'), wasm: stage('wasm')
}, { browser: read('std/browser.fl'), form: read('std/form.fl'), collection: read('std/collection.fl'), sqlite: read('std/sqlite.fl') },
Flint, FlintHosted, require('../runtime/typecheck'), require('../runtime/codegen'));

const median = times => times.sort((a, b) => a - b)[times.length >> 1];

// The page calls are counted, not drawn, so this shows Flint's own share of the work.
function issuesPage(memory) {
  const shared = compiler.browserInterface(read('issues/server.fl'), compiler.tokenize(read('issues/browser.fl')));
  const program = compiler.compileGame(shared + '\n' + read('issues/browser.fl'), { host: true, target: 'browser', memory });
  const issues = Array.from({ length: 500 }, (_, i) => ({ id: 'id-' + i, updated_at: '2026-01-01T00:00:00Z',
    draft: { title: 'Issue ' + i, details: 'Some details about this issue.', closed: i % 3 === 0 } }));
  let rows = 0;
  let ids = 0;
  const known = {
    element(parent, tag, id) { if (tag === 'article') rows++; return id || 'e' + ids++; },
    query_text: () => '', url_encode: encodeURIComponent
  };
  const results = { Bool: true, String: '', Int: 0, Float: 0 };
  const bindings = Object.fromEntries(program.imports.filter(entry => entry.kind === 'external')
    .map(entry => [entry.name, known[entry.name] ?? (() => results[entry.result])]));
  const app = FlintHosted.instantiate(program, bindings, async () => issues);
  return async () => {
    rows = 0;
    await app.runAsync('mount');
    assert.equal(rows, 500);
  };
}

async function measure(memory) {
  const app = FlintHosted.load(read('bench/values.fl'), compiler, {}, { memory });
  const run = (name, rounds, expected) => () => assert.equal(app.run(name, ...(rounds ? [rounds] : [])), expected);
  const jobs = {
    empty: run('empty', 0, 0), records: run('records', 100000, 704782704), walk: run('walk', 100, 99900000),
    many: () => assert.equal(app.run('many', 50000).length, 50000),
    words: run('words', 100000, 1), page: issuesPage(memory)
  };
  const result = {};
  for (const [name, job] of Object.entries(jobs)) {
    const repeat = name === 'empty' ? 200 : 1;
    const times = [];
    for (let round = 0; round < 15; round++) {
      const started = performance.now();
      for (let i = 0; i < repeat; i++) await job();
      times.push((performance.now() - started) / repeat);
    }
    result[name] = median(times);
  }
  return result;
}

(async () => {
  console.log(JSON.stringify({ outside: await measure(false), memory: await measure(true) }));
})();
