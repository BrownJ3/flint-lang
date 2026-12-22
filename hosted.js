'use strict';

const FlintHosted = (() => {
  class TypeErrorAtBoundary extends TypeError {
    constructor(path, expected) {
      super('Expected ' + expected + ' at ' + path + '.');
      this.field = path.split('.').at(-1);
    }
  }

  let encoder, decoder;
  // Most strings are short and plain, and then a loop costs less than the browser's own converters.
  function encodeText(value) {
    if (value.length > 64) return (encoder ??= new TextEncoder()).encode(value);
    for (let i = 0; i < value.length; i++) {
      const code = value.charCodeAt(i);
      if (code > 127) return (encoder ??= new TextEncoder()).encode(value);
      scratch[i] = code;
    }
    return scratch.subarray(0, value.length);
  }
  const scratch = new Uint8Array(64);
  function decodeText(bytes) {
    // Keep a byte order mark, because it is part of the text.
    decoder ??= new TextDecoder('utf-8', { ignoreBOM: true });
    if (bytes.length > 64) return decoder.decode(bytes);
    let text = '';
    for (let i = 0; i < bytes.length; i++) {
      if (bytes[i] > 127) return decoder.decode(bytes);
      text += String.fromCharCode(bytes[i]);
    }
    return text;
  }

  function load(source, compiler, bindings = {}, { target = 'server', transport, memory = false } = {}) {
    return instantiate(compiler.compileGame(source, { host: true, target, memory }), bindings, transport);
  }

  function instantiate(program, bindings, transport) {
    const module = new WebAssembly.Module(program.bytes);
    const external = program.imports.filter(entry => entry.kind === 'external');
    const literals = program.literals;
    for (const entry of external) {
      if (!Object.hasOwn(bindings, entry.name) || typeof bindings[entry.name] !== 'function') {
        throw new Error('Missing host binding ' + entry.name + '.');
      }
    }

    function invoke(name, args, asynchronous) {
      const signature = program.signatures.get(name);
      if (!signature?.body || !signature.result) throw new Error('Unknown hosted Flint function ' + name + '.');
      if (args.length !== signature.params.length) {
        const error = new TypeErrorAtBoundary(name + ' arguments', String(signature.params.length) + ' arguments');
        error.input = true;
        throw error;
      }

      // Handles are scoped to this call. Intern strings so WASM equality compares values.
      const handles = [];
      const strings = new Map();
      let instance;
      let view;
      // Growing memory replaces its buffer, so look it up again for each access.
      function memory() {
        const { buffer } = instance.exports['flint:memory'];
        if (view?.buffer !== buffer) view = new DataView(buffer);
        return view;
      }
      // Inside a call, a record, choice, or list in memory is just its address. These two run only when a
      // value enters or leaves the call.
      function place(type, value) {
        if (!program.layouts) return store(type, value);
        if (type.endsWith('?')) {
          const present = type.slice(0, -1);
          if (value === null) return 0;
          const stored = place(present, value);
          if (!boxed(present)) return stored;
          const address = instance.exports['flint:allocate'](8);
          if (present === 'Float') memory().setFloat64(address, stored, true);
          else memory().setInt32(address, stored, true);
          return address;
        }
        const element = program.arrays.get(type);
        if (element) {
          if (!value.length) return 0;
          const row = program.layouts.get(element)?.row;
          const stored = value.items.map(item => row ? placeFields(element, item) : place(element, item));
          const size = itemSize(element);
          const address = instance.exports['flint:allocate'](16 + Math.ceil(stored.length * size / 8) * 8);
          const data = memory();
          [stored.length, address + 8, stored.length, stored.length].forEach((part, index) => data.setInt32(address + 4 * index, part, true));
          stored.forEach((item, index) => {
            if (row) fill(element, address + 16 + size * index, item);
            else if (size === 8) data.setFloat64(address + 16 + 8 * index, item, true);
            else data.setInt32(address + 16 + 4 * index, item, true);
          });
          return address;
        }
        const layout = program.layouts.get(type);
        if (!layout) return store(type, value);
        const stored = placeFields(type, value);
        const address = instance.exports['flint:allocate'](layout.size);
        fill(type, address, stored, value.case);
        return address;
      }
      const itemSize = element => program.layouts.get(element)?.row || (element === 'Float' ? 8 : 4);
      const fieldsOf = (layout, name) => layout.choice ? layout.fields.filter(field => field.name === name) : layout.fields;
      function placeFields(type, value) {
        const layout = program.layouts.get(type);
        return fieldsOf(layout, value.case).map(field => place(field.type, layout.choice ? value.value : value[field.name]));
      }
      function fill(type, address, stored, name) {
        const layout = program.layouts.get(type);
        const fields = fieldsOf(layout, name);
        const data = memory();
        if (layout.choice) data.setInt32(address, layout.fields.indexOf(fields[0]), true);
        fields.forEach((field, index) => {
          if (field.type === 'Float') data.setFloat64(address + field.offset, stored[index], true);
          else data.setInt32(address + field.offset, stored[index], true);
        });
      }
      const readAt = (type, address) => reveal(type, decode(type, type === 'Float'
        ? memory().getFloat64(address, true) : memory().getInt32(address, true)));
      function readValue(layout, address) {
        const read = field => readAt(field.type, address + field.offset);
        if (!layout.choice) return Object.freeze(Object.fromEntries(layout.fields.map(field => [field.name, read(field)])));
        const field = layout.fields[memory().getInt32(address, true)];
        return Object.freeze({ case: field.name, value: read(field) });
      }
      // Inside a call a missing optional is 0. Numbers, Bools, and lists can also be 0, so an optional one
      // is held in a box.
      const boxed = type => ['Int', 'Float', 'Bool'].includes(type) || type.startsWith('Array[');
      // A string in memory is its length in bytes, the address of its text, and a buffer it can grow in, or 0.
      function writeText(value) {
        const text = encodeText(value);
        const address = instance.exports['flint:allocate'](16 + Math.ceil(text.length / 8) * 8);
        const data = memory();
        [text.length, address + 16, 0].forEach((part, index) => data.setInt32(address + 4 * index, part, true));
        new Uint8Array(data.buffer).set(text, address + 16);
        return address;
      }
      const readText = address => decodeText(
        new Uint8Array(memory().buffer, memory().getInt32(address + 4, true), memory().getInt32(address, true)));
      function put(type, value) {
        if (type === 'String' && program.layouts) return writeText(value);
        if (type === 'String' && strings.has(value)) return strings.get(value);
        const handle = handles.push({ type, value });
        if (type === 'String') strings.set(value, handle);
        return handle;
      }
      function decode(type, value) {
        if (type === 'Int' || type === 'Float') return value;
        if (type === 'Bool') return value !== 0;
        if (type.endsWith('?')) {
          if (value === 0) return null;
          const present = type.slice(0, -1);
          if (!boxed(present)) return decode(present, value);
        }
        if (program.layouts) return type === 'String' ? readText(value) : value;
        if (value === 0 && program.arrays.has(type)) return { items: [], length: 0 };
        const entry = handles[value - 1];
        if (!entry || entry.type !== type) throw new Error('Invalid Flint handle for ' + type + '.');
        return entry.value;
      }
      // Values already inside a call are checked and never change, so they are stored without another check.
      function store(type, value) {
        if (type === 'Int' || type === 'Float') return value;
        if (type === 'Bool') return Number(value);
        if (type.endsWith('?')) {
          if (value === null) return 0;
          const present = type.slice(0, -1);
          if (!boxed(present)) return store(present, value);
        }
        return put(type, value);
      }
      // Inside a call a list is { items, length }. Lists built by appending share items, and each sees
      // only its own length. Only a list that reaches the end of items may grow it in place.
      function appendItem(type, list, item) {
        const items = list.items.length === list.length ? list.items : list.items.slice(0, list.length);
        items.push(item);
        return put(type, { items, length: items.length });
      }
      // Copy a value out of the call as plain frozen data.
      function reveal(type, value) {
        if (type.endsWith('?')) {
          const present = type.slice(0, -1);
          if (value === null) return null;
          return program.layouts && boxed(present) ? readAt(present, value) : reveal(present, value);
        }
        const element = program.arrays.get(type);
        if (element && program.layouts) {
          const size = itemSize(element);
          const row = program.layouts.get(element)?.row && program.layouts.get(element);
          const start = value && memory().getInt32(value + 4, true) + 8;
          return Object.freeze(Array.from({ length: value && memory().getInt32(value, true) },
            (_, index) => row ? readValue(row, start + size * index) : readAt(element, start + size * index)));
        }
        if (element) return Object.freeze(value.items.slice(0, value.length).map(item => reveal(element, item)));
        const layout = program.layouts?.get(type);
        if (layout) return readValue(layout, value);
        const choice = program.choiceTypes.get(type);
        if (choice) return Object.freeze({ case: value.case, value: reveal(choice.get(value.case).type, value.value) });
        const fields = program.recordTypes.get(type);
        if (!fields) return value;
        return Object.freeze(Object.fromEntries(fields.map(field => {
          const key = field.token.value;
          return [key, reveal(field.type, value[key])];
        })));
      }
      // Check a value from outside the call and return it in the form used inside.
      function check(type, value, path) {
        if (type.endsWith('?')) return value === null ? null : check(type.slice(0, -1), value, path);
        if (type === 'Int' && Number.isInteger(value) && value >= -2147483648 && value <= 2147483647) return value;
        if (type === 'Float' && typeof value === 'number' && Number.isFinite(value)) return value;
        if (type === 'Bool' && typeof value === 'boolean') return value;
        if (type === 'String' && typeof value === 'string') return value;
        const element = program.arrays.get(type);
        if (element && Array.isArray(value)) {
          const items = Array.from(value, (entry, i) => check(element, entry, path + '[' + i + ']'));
          return { items, length: items.length };
        }
        const choice = program.choiceTypes.get(type);
        if (choice && value && typeof value === 'object' && !Array.isArray(value) &&
            Object.keys(value).length === 2 && Object.hasOwn(value, 'case') && Object.hasOwn(value, 'value')) {
          const variant = choice.get(value.case);
          if (!variant) throw new TypeErrorAtBoundary(path + '.case', 'a case of ' + type);
          return Object.freeze({ case: value.case, value: check(variant.type, value.value, path + '.value') });
        }
        const fields = program.recordTypes.get(type);
        // An optional field may be left out, so adding one keeps older data readable.
        const absent = field => field.type.endsWith('?') && !Object.hasOwn(value, field.token.value);
        if (fields && value && typeof value === 'object' && !Array.isArray(value) &&
            Object.keys(value).length + fields.filter(absent).length === fields.length) {
          return Object.freeze(Object.fromEntries(fields.map(field => {
            const key = field.token.value;
            if (absent(field)) return [key, null];
            if (!Object.hasOwn(value, key)) throw new TypeErrorAtBoundary(path + '.' + key, field.type);
            return [key, check(field.type, value[key], path + '.' + key)];
          })));
        }
        throw new TypeErrorAtBoundary(path, type);
      }
      const encode = (type, value, path) => place(type, check(type, value, path));
      // Code in the module leaves its reason in a global before it stops the call.
      function explain(error) {
        const failure = instance.exports['flint:failure']?.value;
        if (failure === 1) return new RangeError('This call needs more memory than the 256 MB limit.');
        if (failure === 2) return new RangeError('Flint array index is out of bounds.');
        // With values outside memory there is no such global, and only a number that doesn't fit stops here.
        const trap = error?.name === 'RuntimeError' || /^wasm error: /.test(error?.message) ? error.message : '';
        return failure === 3 || (failure === undefined && /unreachable/i.test(trap)) || /integer overflow|unrepresentable/i.test(trap)
          ? new RangeError('A whole number went past the largest or smallest Int, 2,147,483,647 or -2,147,483,648.') : error;
      }

      const imports = { flint: Object.create(null), host: Object.create(null), remote: Object.create(null) };
      const remoteCalls = program.imports.some(entry => entry.kind === 'remote');
      if (asynchronous && remoteCalls && typeof WebAssembly.Suspending !== 'function') {
        throw new Error('This browser needs support for WebAssembly JavaScript Promise Integration.');
      }
      for (const entry of program.imports) {
        if (entry.kind === 'remote') {
          imports.remote[entry.name] = asynchronous ? new WebAssembly.Suspending(async (...values) => {
            const args = entry.params.map((param, index) => reveal(param.type, decode(param.type, values[index])));
            const result = await transport(entry.name, args);
            return encode(entry.result, result, entry.name + ' response');
          }) : () => { throw new Error('A server call needs asynchronous invocation.'); };
          continue;
        }
        imports[entry.module][entry.name] = (...values) => {
          // Only the Go server stops calls that run too long.
          if (entry.kind === 'check') return 0x7fffffff;
          if (entry.kind === 'literal') return put('String', literals[values[0]]);
          const args = entry.params.map((param, index) => decode(param.type, values[index]));
          switch (entry.kind) {
            case 'int_text': return put('String', String(args[0]));
            case 'concat': return put('String', args[0] + args[1]);
            case 'trim': return put('String', args[0].trim());
            case 'length': return Array.from(args[0]).length;
            case 'array_count': return args[0].length;
            case 'array_append': return appendItem(entry.result, args[0], args[1]);
            case 'array_at':
              if (args[1] < 0 || args[1] >= args[0].length) throw new RangeError('Flint array index is out of bounds.');
              return store(entry.result, args[0].items[args[1]]);
            case 'some': case 'value': return store(entry.result, args[0]);
            case 'new':
              return put(entry.result, Object.freeze(Object.fromEntries(
                entry.params.map((param, index) => [param.token.value, args[index]])
              )));
            case 'choice_new':
              return put(entry.result, Object.freeze({ case: entry.caseName, value: args[0] }));
            case 'choice_tag': return entry.cases.indexOf(args[0].case);
            case 'choice_payload':
              if (args[0].case !== entry.caseName) throw new Error('Unexpected choice case.');
              return store(entry.result, args[0].value);
            case 'get': return store(entry.result, args[0][entry.field]);
            case 'external':
              return encode(entry.result, bindings[entry.name](...args.map((value, index) => reveal(entry.params[index].type, value))), entry.name + ' result');
            default: throw new Error('Unknown Flint import.');
          }
        };
      }
      let checked;
      try {
        checked = signature.params.map((param, index) => check(param.type, args[index], param.token.value));
      } catch (error) {
        if (error instanceof TypeErrorAtBoundary) error.input = true;
        throw error;
      }
      instance = new WebAssembly.Instance(module, imports);
      const call = instance.exports[name];
      const finish = value => reveal(signature.result, decode(signature.result, value));
      try {
        const inputs = checked.map((value, index) => place(signature.params[index].type, value));
        if (asynchronous && remoteCalls) {
          return WebAssembly.promising(call)(...inputs).then(finish).catch(error => { throw explain(error); });
        }
        return finish(call(...inputs));
      } catch (error) {
        throw explain(error);
      }
    }
    return {
      run: (name, ...args) => invoke(name, args, false),
      runAsync: async (name, ...args) => invoke(name, args, true),
      hasFunction: name => Boolean(program.signatures.get(name)?.body),
      serverFunctions: new Set([...program.signatures].filter(([, fn]) => fn.server).map(([name]) => name)),
      recordTypes: program.recordTypes,
      formRecord: program.formRecord,
      sqlite: program.sqlite
    };
  }
  return { load, instantiate, TypeErrorAtBoundary };
})();

if (typeof module !== 'undefined') module.exports = FlintHosted;
