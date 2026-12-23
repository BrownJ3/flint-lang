'use strict';

const { test } = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const vm = require('node:vm');
const read = path => readFileSync(join(__dirname, '..', path), 'utf8');
const seed = require('../compiler');
const hosted = require('../hosted');
const { bootstrapCompiler } = require('../runtime/bootstrap');

const library = Object.fromEntries(['browser', 'form', 'collection'].map(name => [name, read('std/' + name + '.fl')]));
const compiler = bootstrapCompiler({
  lexer: read('compiler/lexer.fl'), expressions: read('compiler/expressions.fl'), program: read('compiler/program.fl'),
  types: read('compiler/types.fl'), wasm: read('compiler/wasm.fl')
}, library, seed, hosted, require('../runtime/typecheck'), require('../runtime/codegen'));

const page = (body, before = '') => compiler.compileGame('import std.browser\n' + before + '\nfn mount() -> Bool {\n' + body + '\n}', { host: true, target: 'browser', library });

test('handlers named in strings have to exist and fit', () => {
  const go = 'fn go(id: String) -> Bool { id == "" }\nfn plain() -> Bool { true }\n';
  page('button("a", "Go", "go", "1", "plain")\nbutton("a", "Go", "go", "1", "")\non_change("a", "plain", "")\non_submit("a", "plain", "plain")', go);
  for (const [body, message] of [
    ['button("a", "Go", "gone", "1", "")\ntrue', /page has no function called gone/],
    ['button("a", "Go", "go", "1", "gone")\ntrue', /page has no function called gone/],
    ['button("a", "Go", "plain", "1", "")\ntrue', /plain can't be called from here/],
    ['on_change("a", "go", "")', /go can't be called from here/],
    ['on_submit("a", "plain", "go")', /go can't be called from here/],
    ['on_click("a", "remove", "1", "")', /remove doesn't run in the page/]
  ]) assert.throws(() => page(body, go + 'server extern fn remove(id: String) -> Bool\n'), message, body);
});

test('an app that already has a function with a newer control name keeps it', () => {
  for (const name of ['date_field', 'text_area', 'select_field', 'button', 'set_value', 'on_click', 'on_change']) {
    page(name + '(3) == 4', 'fn ' + name + '(a: Int) -> Int { a + 1 }');
  }
});

// Just enough of a page for the controls to work on.
function fakePage(run) {
  class Node {
    constructor(tag) { Object.assign(this, { tagName: tag.toUpperCase(), attributes: {}, dataset: {}, listeners: {}, children: [], value: '' }); }
    get options() { return this.children; }
    setAttribute(name, value) { this.attributes[name] = value; }
    removeAttribute(name) { delete this.attributes[name]; }
    addEventListener(name, handler) { this.listeners[name] = handler; }
    append(...items) { this.children.push(...items); }
    replaceWith(other) { this.replacement = other; }
  }
  const nodes = { a: new Node('button'), s: new Node('select') };
  const context = vm.createContext({
    URL, URLSearchParams, Node, FlintHosted: hosted, console: { warn() {}, error() {} },
    document: { baseURI: 'http://127.0.0.1/', querySelector: () => ({}), getElementById: id => nodes[id] ?? null, createElement: tag => new Node(tag) }
  });
  vm.runInContext(read('runtime/browser.js'), context);
  context.fakeProgram = { runAsync: run, hasFunction: () => false };
  vm.runInContext('program = fakeProgram', context);
  return { nodes, context, dom: vm.runInContext('dom', context), Node };
}

test('a second click waits for the first one to finish', async () => {
  const calls = [];
  let finish;
  const { nodes, dom } = fakePage((...args) => { calls.push(args); return new Promise(resolve => { finish = resolve; }); });
  assert.equal(dom.on_click('missing', 'go', '1', ''), false);
  dom.on_click('a', 'go', '7', '');
  const click = () => nodes.a.listeners.click({ preventDefault() {} });
  const first = click();
  await click();
  assert.deepEqual(calls, [['go', '7']]);
  assert.equal(nodes.a.attributes['aria-busy'], 'true');
  finish();
  await first;
  assert.equal(nodes.a.attributes['aria-busy'], undefined);
  const again = click();
  finish();
  await again;
  assert.equal(calls.length, 2);
});

test('a control swapped into a form keeps the value it holds', () => {
  const { context, dom, Node, nodes } = fakePage(async () => {});
  const forms = vm.runInContext('boundForms', context);
  forms.set('f', { status: { id: 'f-status' }, fields: new Map() });
  const fields = forms.get('f').fields;
  const add = (name, type, value) => {
    const input = Object.assign(new Node('input'), { name, value });
    fields.set(name, { type, input });
    return input;
  };
  const field = name => fields.get(name).input;
  const values = input => Array.from(input.children, option => option.value);

  const person = add('person', 'String?', 'Zoe');
  assert.equal(dom.form_choices('f', 'person', ['Ada', 'Grace']), true);
  assert.equal(person.replacement, field('person'));
  // Zoe is no longer a choice, but saving the form again must not change her to someone else.
  assert.deepEqual(values(field('person')), ['', 'Ada', 'Grace', 'Zoe']);
  assert.equal(field('person').value, 'Zoe');

  add('notes', 'String', 'hello');
  dom.form_multiline('f', 'notes');
  assert.deepEqual([field('notes').tagName, field('notes').value], ['TEXTAREA', 'hello']);
  add('due', 'String', '2026-12-24');
  dom.form_date('f', 'due');
  assert.deepEqual([field('due').type, field('due').value], ['date', '2026-12-24']);
  add('count', 'Int', '');
  assert.throws(() => dom.form_date('f', 'count'), /count needs to be a String field/);
  assert.equal(dom.form_date('f', 'missing'), false);

  dom.set_value('s', 'new');
  assert.deepEqual([nodes.s.value, nodes.s.children.length], ['new', 1]);
});

test('a server helper that takes text is never sent because of a string', () => {
  const server = 'fn admin(word: String) -> Bool { word == "hunter2" }\nfn done() -> Bool { true }\nserver fn login(word: String) -> Bool { admin(word) }';
  const shared = body => compiler.browserInterface(server, compiler.tokenize('fn mount() -> Bool {\n' + body + '\n true }'));
  for (const body of ['element("app", "input", "admin", "")', 'button("a", "Go", "admin", "1", "")', 'on_click("a", if can(role, "admin") { "go" } else { "" }, "3", "")']) {
    assert.doesNotMatch(shared(body), /hunter2/, body);
  }
  assert.match(shared('admin("x")'), /hunter2/);
  assert.match(shared('on_submit("a", "done", "")'), /fn done/);
  assert.throws(() => page('button("a", "Go", "admin", "1", "")\ntrue'), error => /page has no function called admin/.test(error.message) && /browser\.fl/.test(error.diagnostic.hint));
});

test('an app that already has a case with a newer control name keeps it', () => {
  for (const name of ['button', 'on_click', 'on_change', 'date_field', 'set_value']) {
    page('match ' + name + '(3) { ' + name + '(n) { n == 3 }\n other(t) { false } }', 'choice Kind { ' + name + ': Int\n other: String }');
  }
});

test('dates in a form need every part, and keep the day of a full time', () => {
  const { dom, Node } = fakePage(async () => {});
  assert.equal(typeof dom.form_date, 'function');
  const input = Object.assign(new Node('input'), { type: 'date' });
  const page = fakePage(async () => {});
  vm.runInContext('showValue', page.context)(input, '2026-12-31T10:00:00.000Z');
  assert.equal(input.value, '2026-12-31');
});
