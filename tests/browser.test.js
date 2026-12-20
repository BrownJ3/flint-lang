'use strict';

const { test } = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const vm = require('node:vm');

test('URL attributes refuse script URLs and keep ordinary ones', () => {
  const attributes = new Map();
  const target = {
    setAttribute: (name, value) => attributes.set(name, value),
    removeAttribute: name => attributes.delete(name)
  };
  const context = vm.createContext({
    URL, URLSearchParams, console: { warn() {}, error() {} },
    document: { baseURI: 'http://127.0.0.1:8787/', querySelector: () => ({}), getElementById: id => id === 'a' ? target : null }
  });
  vm.runInContext(readFileSync(join(__dirname, '..', 'runtime', 'browser.js'), 'utf8'), context);
  const attribute = vm.runInContext('dom.attribute', context);

  for (const url of ['/', '?edit=1&q=javascript:x', '#top', 'https://example.com/', 'mailto:a@example.com', 'http://[']) {
    assert.equal(attribute('a', 'href', url), true, url);
    assert.equal(attributes.get('href'), url);
  }
  for (const name of ['href', 'HREF', 'src', 'action', 'formaction']) {
    for (const url of ['javascript:alert(1)', ' JaVaScRiPt:alert(1)', 'java\nscript:alert(1)', '\u0001javascript:alert(1)']) {
      attributes.set(name, '/old');
      assert.equal(attribute('a', name, url), false, name + ' ' + JSON.stringify(url));
      assert.equal(attributes.has(name), false);
    }
  }
  assert.equal(attribute('a', 'title', 'javascript:alert(1)'), true);
  assert.equal(attribute('missing', 'href', '/'), false);
});
