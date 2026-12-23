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
}, { sqlite: read('std/sqlite.fl'), storage: read('std/storage.fl'), json: read('std/json.fl') },
seed, hosted, require('../runtime/typecheck'), require('../runtime/codegen'));

const build = source => compiler.compileGame(source + '\ntype A { x: Int }\ntype B { y: Int }\n', { host: true });
const kept = source => build(source).imports.filter(entry => entry.table).map(entry => [entry.name, entry.operation, entry.table]);

test('a named import gets its own functions, and shares the rest', () => {
  assert.deepEqual(kept('import std.storage[A] as notes'), [
    ['notes_write', 'storage_write', 'notes'], ['notes_list', 'storage_list', 'notes'],
    ['notes_exists', 'storage_exists', 'notes'], ['notes_delete', 'storage_delete', 'notes']]);
  const names = build('import std.sqlite[A]\nimport std.sqlite[B] as people\nimport std.storage[B] as notes').imports.map(entry => entry.name);
  assert.equal(names.filter(name => name === 'new_id').length, 1);
  assert.ok(names.includes('sqlite_save') && names.includes('people_save') && !names.includes('people_begin') && !names.includes('people_get'));
  assert.deepEqual(kept('import std.sqlite[A]'), []);
});

test('names that cannot be kept apart are refused', () => {
  for (const [source, message, hint] of [
    ['import std.sqlite[A]\nimport std.sqlite[B]', /Duplicate import/, /import std\.sqlite\[B\] as/],
    ['import std.sqlite[A]\nimport std.storage[B]', /name to use both/, null],
    ['import std.sqlite[A] as people\nimport std.storage[B] as people', /already uses the name/, null],
    ['import std.sqlite[A] as order', /means something in SQL/, null],
    ['import std.sqlite[A] as records', /reserved/, null],
    ['import std.sqlite[A] as sqlite', /reserved/, null],
    ['import std.sqlite[A] as flint_migrations', /reserved/, null],
    ['import std.storage[A] as con', /reserved/, null],
    ['import std.sqlite[A] as People', /can't be kept/, /small letters/],
    ['import std.json[A] as people', /Only std\.sqlite and std\.storage/, null],
    ['import std.sqlite[A] as', /a name for these records/, null],
    ['import std.sqlite[A] as people\nfn people_save() -> Int { 1 }', /people_save/, null]
  ]) {
    assert.throws(() => build(source), error => {
      assert.match(error.message, message, source);
      if (hint) assert.match(error.diagnostic.hint, hint, source);
      return true;
    }, source);
  }
});
