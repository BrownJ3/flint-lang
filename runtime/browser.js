'use strict';

const root = document.querySelector('[data-flint-source]');
let program;
let nextId = 0;
const node = id => document.getElementById(id);

const urlAttributes = new Set(['href', 'src', 'action', 'formaction']);

// Parse like the browser does, so whitespace, control characters, and letter case cannot hide a script URL.
function isScriptUrl(value) {
  try {
    return new URL(value, document.baseURI).protocol === 'javascript:';
  } catch {
    return false;
  }
}

function setAttribute(id, name, value) {
  const blocked = urlAttributes.has(name.toLowerCase()) && isScriptUrl(value);
  const changed = change(id, target => blocked ? target.removeAttribute(name) : target.setAttribute(name, value));
  if (blocked) console.warn('Flint blocked a javascript: URL in ' + name + '.');
  return changed && !blocked;
}

function change(id, operation) {
  const target = node(id);
  if (!target) return false;
  operation(target);
  return true;
}

async function dispatch(handler, failure, ...args) {
  try {
    await program.runAsync(handler, ...args);
  } catch (error) {
    console.error(error);
    if (program.hasFunction(failure)) program.run(failure);
    else throw error;
  }
}

const boundForms = new Map();

function boundFieldError(binding, field, message) {
  binding.status.textContent = message;
  const input = binding.fields.get(field)?.input;
  if (input) {
    input.setAttribute('aria-invalid', 'true');
    input.focus();
  }
  return true;
}

function bindForm(parent, id, labels, caption) {
  if (node(id)) throw new Error('The form id is already in use: ' + id);
  const definition = program.recordTypes.get(program.formRecord);
  const form = document.createElement('form');
  form.id = id;
  form.noValidate = true;

  const status = document.createElement('p');
  status.id = id + '-status';
  status.className = 'form-status';
  status.setAttribute('role', 'status');
  const fields = new Map();
  for (const { token, type } of definition) {
    const name = token.value;
    const label = document.createElement('label');
    const input = document.createElement('input');
    input.name = name;
    input.setAttribute('aria-describedby', status.id);
    if (type === 'Bool') {
      label.className = 'controls';
      input.type = 'checkbox';
      label.append(input, labels[name]);
    } else {
      label.className = 'device';
      const kind = type.replace('?', '');
      input.type = kind === 'String' ? 'text' : 'number';
      if (kind === 'Float' || kind === 'Decimal') input.step = 'any';
      label.append(labels[name], input);
    }
    form.append(label);
    fields.set(name, { input, type });
  }

  const button = document.createElement('button');
  button.type = 'submit';
  button.className = 'primary';
  button.textContent = caption;
  button.disabled = true;
  form.append(button, status);
  const binding = { fields, status, button, busy: false };
  boundForms.set(id, binding);
  node(parent).append(form);

  form.addEventListener('submit', async event => {
    event.preventDefault();
    if (binding.busy || button.disabled) return;
    for (const { input } of fields.values()) input.removeAttribute('aria-invalid');

    const values = [];
    for (const [name, { input, type }] of fields) {
      const kind = type.replace('?', '');
      // A number field also reads as blank when it holds something that isn't a number.
      const blank = input.value.trim() === '' && !input.validity.badInput;
      if (kind !== type && blank) values.push([name, null]);
      else if (type === 'Bool') values.push([name, input.checked]);
      else if (kind === 'String') {
        // A date that is only partly filled in also reads as blank.
        if (input.validity.badInput) {
          boundFieldError(binding, name, 'Enter a complete date.');
          return;
        }
        values.push([name, input.value]);
      }
      else {
        const number = input.valueAsNumber;
        if (kind === 'Int' && (!Number.isInteger(number) || number < -2147483648 || number > 2147483647)) {
          boundFieldError(binding, name, 'Enter a whole number.');
          return;
        }
        if (!Number.isFinite(number)) {
          boundFieldError(binding, name, 'Enter a number.');
          return;
        }
        if (kind === 'Long' && !Number.isSafeInteger(number)) {
          boundFieldError(binding, name, Number.isInteger(number) ? 'Enter a smaller whole number.' : 'Enter a whole number.');
          return;
        }
        if (kind === 'Decimal' && !FlintHosted.isDecimal(number)) {
          boundFieldError(binding, name, Math.abs(number) > 500_000_000_000 ? 'Enter a number up to 500 billion.' : 'Enter a number with at most four digits after the point.');
          return;
        }
        values.push([name, number]);
      }
    }

    binding.busy = true;
    button.disabled = true;
    try {
      await dispatch('submit_form', 'submit_failed', Object.fromEntries(values));
    } catch {
      status.textContent = 'Could not submit the form. Check saved entries before retrying.';
    } finally {
      binding.busy = false;
      button.disabled = false;
    }
  });
  return true;
}

// Put another kind of control in place of a text field, and keep what it holds.
function replaceField(id, field, tag, prepare) {
  const binding = boundForms.get(id);
  const entry = binding?.fields.get(field);
  if (!entry) return false;
  if (entry.type.replace('?', '') !== 'String') throw new Error(field + ' needs to be a String field for this control.');
  const input = document.createElement(tag);
  input.name = entry.input.name;
  input.setAttribute('aria-describedby', binding.status.id);
  prepare(input, entry);
  if (entry.input.value) showValue(input, entry.input.value);
  entry.input.replaceWith(input);
  entry.input = input;
  return true;
}

function addOption(select, value, label = value) {
  const option = document.createElement('option');
  option.value = value;
  option.textContent = label;
  select.append(option);
}

// A saved value that is no longer one of the choices is added, so saving the form again keeps it.
function showValue(input, value) {
  if (input.tagName === 'SELECT' && ![...input.options].some(option => option.value === value)) addOption(input, value);
  // A date control shows nothing when it's given a time as well.
  input.value = input.type === 'date' && /^\d{4}-\d\d-\d\dT/.test(value) ? value.slice(0, 10) : value;
}

const dom = {
  form_choices: (id, field, choices) => replaceField(id, field, 'select', (input, { type }) => {
    if (type.endsWith('?')) addOption(input, '', 'None');
    for (const choice of choices) addOption(input, choice);
  }),
  form_multiline: (id, field) => replaceField(id, field, 'textarea', input => { input.rows = 5; }),
  form_date: (id, field) => replaceField(id, field, 'input', input => { input.type = 'date'; }),
  set_value: (id, value) => change(id, target => showValue(target, value)),
  on_click(id, handler, value, failure) {
    return change(id, target => target.addEventListener('click', async event => {
      event.preventDefault();
      // A second click while the first one is still working would do it twice.
      if (target.dataset.busy) return;
      target.dataset.busy = 'true';
      target.setAttribute('aria-busy', 'true');
      try {
        await dispatch(handler, failure, value);
      } finally {
        delete target.dataset.busy;
        target.removeAttribute('aria-busy');
      }
    }));
  },
  on_change(id, handler, failure) {
    return change(id, target => target.addEventListener('change', () => void dispatch(handler, failure)));
  },
  bind_form: bindForm,
  form_ready(id) {
    const binding = boundForms.get(id);
    if (!binding || binding.busy) return false;
    binding.button.disabled = false;
    return true;
  },
  form_message(id, message) {
    const binding = boundForms.get(id);
    if (!binding) return false;
    binding.status.textContent = message;
    return true;
  },
  form_fill(id, record) {
    const binding = boundForms.get(id);
    if (!binding) return false;
    for (const [name, { input, type }] of binding.fields) {
      if (type === 'Bool') input.checked = record[name];
      else showValue(input, String(record[name] ?? ''));
      input.removeAttribute('aria-invalid');
    }
    return true;
  },
  query_text: name => new URLSearchParams(window.location.search).get(name) ?? '',
  url_encode: value => encodeURIComponent(value),
  form_error(id, field, message) {
    const binding = boundForms.get(id);
    return binding ? boundFieldError(binding, field, message) : false;
  },
  document_title(title) { document.title = title; return true; },
  element(parent, tag, id, content) {
    const child = document.createElement(tag);
    child.id = id || 'flint-element-' + ++nextId;
    child.textContent = content;
    node(parent).append(child);
    return child.id;
  },
  attribute: setAttribute,
  remove(id) { return change(id, target => target.remove()); },
  set_text(id, content) { return change(id, target => { target.textContent = content; }); },
  text_value(id) { return node(id).value; },
  int_value(id, fallback) {
    const value = node(id).valueAsNumber;
    return Number.isInteger(value) && value >= -2147483648 && value <= 2147483647 ? value : fallback;
  },
  checked_value(id) { return node(id).checked; },
  focus_field(id) { return change(id, target => target.focus()); },
  clear_form(id) { return change(id, target => HTMLFormElement.prototype.reset.call(target)); },
  disable(id, value) { return change(id, target => { target.disabled = value; }); },
  move_first(parent, child) { return change(parent, target => target.prepend(node(child))); },
  on_submit(id, handler, failure) {
    return change(id, target => target.addEventListener('submit', event => {
      event.preventDefault();
      void dispatch(handler, failure);
    }));
  },
  local_date(iso) { return new Date(iso).toLocaleString(); }
};

async function start() {
  const revision = document.getElementById('flint-dev')?.dataset.revision;
  const previewHeaders = revision ? { 'X-Flint-Revision': revision } : {};
  async function source(path) {
    const response = await fetch(path, { headers: previewHeaders });
    if (!response.ok) throw new Error('Could not load ' + path + '.');
    return response.text();
  }
  const [browserLibrary, formLibrary, collectionLibrary, lexer, expressions, programSource, typeSource, wasmSource, ...units] = await Promise.all([
    '/_flint/std/browser.fl', '/_flint/std/form.fl', '/_flint/std/collection.fl', '/_flint/lexer.fl', '/_flint/expressions.fl', '/_flint/program.fl', '/_flint/types.fl', '/_flint/wasm.fl', ...root.dataset.flintSource.split(/\s+/)
  ].map(source));
  const compiler = bootstrapCompiler({ lexer, expressions, program: programSource, types: typeSource, wasm: wasmSource },
    { browser: browserLibrary, form: formLibrary, collection: collectionLibrary }, Flint, FlintHosted, bootstrapTypeChecker, bootstrapCodegen);
  program = FlintHosted.load(units.join('\n'), compiler, dom, {
    target: 'browser',
    memory: root.dataset.flintValues === 'memory',
    async transport(name, args) {
      const response = await fetch('/rpc/' + encodeURIComponent(name), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...previewHeaders },
        body: JSON.stringify(args)
      });
      const result = await response.json();
      if (response.headers.get('X-Flint-Result') !== '1') throw new Error(result.message || 'The server call failed.');
      return result;
    }
  });
  root.replaceChildren();
  await dispatch('mount', 'mount_failed');
}

start().catch(error => { root.textContent = error.message; });
