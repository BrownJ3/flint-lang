'use strict';

const { test } = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const Flint = require('../compiler').withStandardLibrary({
  browser: readFileSync(join(__dirname, '..', 'std', 'browser.fl'), 'utf8'),
  storage: readFileSync(join(__dirname, '..', 'std', 'storage.fl'), 'utf8'),
  form: readFileSync(join(__dirname, '..', 'std', 'form.fl'), 'utf8')
});
const Hosted = require('../hosted');

const source = readFileSync(join(__dirname, '..', 'feedback', 'server.fl'), 'utf8');
const form = { name: '  Ada  ', build: '  v1  ', rating: 5, minutes: 24, would_return: true };

function serverBindings(overrides = {}) {
  return {
    new_id: () => 'entry-1',
    utc_now: () => '2026-12-19T00:00:00Z',
    storage_write: () => true,
    storage_exists: () => false,
    storage_delete: () => false,
    storage_list: () => [],
    ...overrides
  };
}

test('the on-disk Flint handler saves normalized data and returns a typed response', () => {
  const calls = [];
  const app = Hosted.load(source, Flint, serverBindings({
    storage_write(id, record) {
      calls.push({ id, record });
      return true;
    }
  }));
  assert.equal(app.run('validate', form).case, 'valid');
  assert.deepEqual(app.run('submit', { ...form, name: ' ' }), {
    case: 'rejected', value: { field: 'name', message: 'Enter your name.' }
  });
  assert.equal(app.run('submit', { ...form, rating: 6 }).value.field, 'rating');
  assert.throws(() => app.run('submit', { ...form, minutes: '24' }), Hosted.TypeErrorAtBoundary);
  assert.equal(calls.length, 0);
  const result = app.run('submit', form);
  assert.equal(result.case, 'saved');
  assert.equal(result.value.id, 'entry-1');
  assert.deepEqual(result.value.submission, { ...form, name: 'Ada', build: 'v1' });
  assert.deepEqual(calls, [{ id: 'entry-1', record: result.value }]);
});

test('Flint turns a storage failure into a failed response', () => {
  const app = Hosted.load(source, Flint, serverBindings({ storage_write: () => false }));
  assert.deepEqual(app.run('submit', form), { case: 'unavailable', value: 'Could not save the submission.' });
});

test('Flint checks constructors, fields and string operations at compile time', () => {
  const wrap = expression => 'type Request\n  name: String\nend\ndef main(request: Request) -> String\n  ' + expression + '\nend';
  for (const [expression, error] of [
    ['Request(1)', /Expected String, got Int/],
    ['request.missing', /Unknown field missing/],
    ['request.name - "!"', /operator needs numeric/]
  ]) assert.throws(() => Hosted.load(wrap(expression), Flint), error);
});

const interfaceSource = Flint.browserInterface(source);
const browserSource = readFileSync(join(__dirname, '..', 'feedback', 'browser.fl'), 'utf8');
const browserProgram = Flint.compileGame(interfaceSource + '\n' + browserSource, { host: true, target: 'browser' });
const unusedDom = Object.fromEntries(browserProgram.imports.filter(entry => entry.kind === 'external').map(entry =>
  [entry.name, () => { throw new Error('Unexpected DOM call ' + entry.name); }]));


test('the browser sends only valid input and handles a typed reply', async () => {
  const server = Hosted.load(source, Flint, serverBindings());
  const calls = [];
  const readout = {};
  const inputs = { ...form, name: 'Ada', build: '' };
  const dom = {
    ...unusedDom,
    form_message(id, value) { readout.status = value; return true; },
    form_error(id, field, value) { readout.status = value; readout.field = field; return true; },
    attribute: () => true,
    remove: () => true,
    element: () => 'row',
    local_date: value => value,
    move_first: () => true,
    clear_form: () => true
  };
  const program = interfaceSource + '\n' + browserSource;
  let reply;
  const browser = Hosted.load(program, Flint, dom, {
    target: 'browser',
    async transport(name, args) {
      calls.push({ name, args });
      reply = server.run(name, ...args);
      return reply;
    }
  });
  await browser.runAsync('submit_form', inputs);
  assert.equal(readout.status, 'Enter the build you tested.');
  assert.equal(readout.field, 'build');
  assert.equal(calls.length, 0);

  inputs.build = ' v1 ';
  await browser.runAsync('submit_form', inputs);
  assert.equal(readout.status, 'Feedback saved.');
  assert.equal(reply.value.submission.build, 'v1');
  assert.deepEqual(calls, [{ name: 'submit', args: [{ ...form, name: 'Ada', build: 'v1' }] }]);

  const stale = Hosted.load(program, Flint, dom, {
    target: 'browser',
    transport: async () => ({ case: 'saved', value: { ...reply.value, submission: {
      name: 'Ada', rating: 5, minutes: 24, would_return: true
    } } })
  });
  await assert.rejects(stale.runAsync('submit_form', inputs), /Expected Submission at submit response.value.submission/);
  const unknown = Hosted.load(program, Flint, dom, {
    target: 'browser', transport: async () => ({ case: 'ignored', value: null })
  });
  await assert.rejects(unknown.runAsync('submit_form', inputs), /Expected a case of SubmitResult/);
});

test('missing form bindings and stale server constructors fail compilation', () => {
  const missingLabel = browserSource.replace('    "Build tested (required)",\n', '');
  const missingServerField = source.replace('valid(Submission(name, build,', 'valid(Submission(name,');
  assert.notEqual(missingLabel, browserSource);
  assert.notEqual(missingServerField, source);
  assert.throws(() => Flint.compileGame(interfaceSource + '\n' + missingLabel, { host: true, target: 'browser' }),
    /Expected 5 arguments for SubmissionLabels \(name: String, build: String, .+got 4/);
  assert.throws(() => Flint.compileGame(missingServerField, { host: true }),
    /Expected 5 arguments for Submission \(name: String, build: String, .+got 4/);

  const staleSignature = browserSource.replace('fn submit_form(input: Submission)', 'fn submit_form(input: String)');
  assert.throws(() => Flint.compileGame(interfaceSource + '\n' + staleSignature, { host: true, target: 'browser' }),
    /A bound form needs fn submit_form\(input: Submission\) -> Bool/);

  assert.equal(browserProgram.formRecord, 'Submission');
  assert.deepEqual(browserProgram.signatures.get('submit_form').params.map(param => param.type), ['Submission']);
});

test('saved sessions cross the typed array boundary and Flint renders them in order', async () => {
  const rendered = [];
  const rows = [
    { id: '2', saved_at: '2026-12-19T12:30:00Z', submission: { ...form, name: 'Ada', build: 'v2' } },
    { id: '1', saved_at: '2026-12-19T10:00:00Z', submission: { ...form, name: '', build: '' } }
  ];
  const server = Hosted.load(source, Flint, serverBindings({
    storage_list: () => rows,
    storage_delete: () => false,
    storage_write() { throw new Error('Unexpected write.'); }
  }));
  const browser = Hosted.load(interfaceSource + '\n' + browserSource, Flint, {
    ...unusedDom,
    set_text: () => true,
    attribute: () => true,
    form_ready: () => true,
    local_date: value => value,
    element(parent, tag, id, text) {
      if (parent === 'submissions' && tag === 'p') rendered.push(text);
      return id || 'node';
    }
  }, { target: 'browser', transport: async (name, args) => server.run(name, ...args) });
  assert.equal(await browser.runAsync('load_sessions'), true);
  assert.deepEqual(rendered, [
    'Ada · v2 · 5/5 · 24 min · Would play again',
    '5/5 · 24 min · Would play again'
  ]);

  assert.throws(() => Flint.compileGame(interfaceSource + '\n\ndef unsafe() -> Array[SavedSubmission]\n  storage_list()\nend',
    { host: true, target: 'browser' }), /Unknown function storage_list/);
});

test('the browser interface keeps RPC signatures and omits server bodies and storage imports', () => {
  assert.match(interfaceSource, /server fn submit\(input: Submission\) -> SubmitResult/);
  assert.doesNotMatch(interfaceSource, /storage_write|new_id|storage_list|extern/);
  assert.equal(interfaceSource.split('\n').length, source.split('\n').length);
  const browser = Flint.compileGame(interfaceSource + '\n' + browserSource, { host: true, target: 'browser' });
  assert(browser.imports.some(entry => entry.kind === 'remote' && entry.name === 'submit'));
});

test('a same-line braced server implementation is omitted from the browser interface', () => {
  const server = 'server fn secret() -> String { "server-only implementation" }';
  const shared = Flint.browserInterface(server);
  assert.match(shared, /server fn secret\(\) -> String \{\}/);
  assert.doesNotMatch(shared, /server-only/);
  assert(WebAssembly.validate(Flint.compileGame(shared, { host: true, target: 'browser' }).bytes));
});

test('only helpers the browser calls reach the browser, without comments', () => {
  const server = `# private note
type Item { name: String } // type note
fn secret_key() -> String { "SECRET" }
fn unused_chain() -> String {
  secret_key()
}
fn clean(value: String) -> String { // helper note
  shorten(value + " // kept")
}
def shorten(value: String) -> String
  trim(value)
end
server fn save(item: Item) -> String {
  clean(item.name) + unused_chain()
}`;
  const browser = 'fn mount() -> Bool { clean("secret_key") == save(Item("x")) } # secret_key()';
  const shared = Flint.browserInterface(server, Flint.tokenize(browser));
  assert.doesNotMatch(shared, /SECRET|secret_key|unused_chain|note/);
  assert.match(shared, /shorten\(value \+ " \/\/ kept"\)/);
  assert.match(shared, /def shorten/);
  assert.equal(shared.split('\n').length, server.split('\n').length);
  const handlers = 'fn on_save() -> Bool { true }\nfn password() -> String { "SECRET" }';
  const named = Flint.browserInterface(handlers, Flint.tokenize('"on_save" "password"'));
  assert.match(named, /on_save/);
  assert.doesNotMatch(named, /SECRET/);
  const indirect = 'fn on_save() -> Bool { true }\nfn handler() -> String { "on_save" }';
  assert.match(Flint.browserInterface(indirect, Flint.tokenize('handler()')), /fn on_save/);
  assert(WebAssembly.validate(Flint.compileGame(shared + '\n' + browser, { host: true, target: 'browser' }).bytes));
});

test('standard storage imports specialize record types and stay on the server', () => {
  const server = `import std.storage[Entry]
type Entry { label: String }

server fn save() -> Bool {
  storage_write("example", Entry("first"))
}`;
  const compiled = Flint.compileGame(server, { host: true });
  assert.equal(compiled.signatures.get('storage_write').params[1].type, 'Entry');
  assert.equal(compiled.signatures.get('storage_list').result, 'Array[Entry]');
  assert.throws(() => Flint.compileGame(server.replace('Entry("first")', '"first"'), { host: true }),
    /Expected Entry, got String/);
  assert.throws(() => Flint.compileGame(server, { host: true, target: 'browser' }),
    /std.storage can only be imported on the server/);
  assert.doesNotMatch(Flint.browserInterface(server), /std\.storage|storage_write/);
  assert.throws(() => Flint.compileGame('import std.unknown', { host: true }), /Unknown module std\.unknown/);
});

test('choice matches are exhaustive and each case binds its own payload type', () => {
  const define = 'choice Example {\n  number: Int\n  word: String\n}\n';
  for (const [body, expected] of [
    ['number(n) { n }', /Missing cases for Example: word/],
    ['number(n) { n }\nnumber(m) { m }', /Duplicate case number/],
    ['number(n) { n }\nword(text) { text }', /Expected Int, got String/]
  ]) {
    assert.throws(() => Flint.compileGame(define + 'fn test(value: Example) -> Int { match value {\n' + body + '\n} }',
      { host: true }), expected);
  }
});
