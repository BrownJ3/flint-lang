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

  // The server has its own version of each of these in text.go, and both must give the same answers.
  const characters = text => Array.from(text);
  // Some letters change into two, such as ß into SS. Those stay as they are, so the length never changes.
  const changeCase = (text, change) => characters(text).map(part => {
    const changed = change(part);
    return characters(changed).length === 1 ? changed : part;
  }).join('');
  // Float, Long, and Decimal take 8 bytes and the rest take 4.
  const isWide = type => type === 'Float' || type === 'Long' || type === 'Decimal';
  const mostDecimal = 500000000000;
  // A Decimal as a whole number of ten thousandths. For large values the product can land halfway between
  // two of them, and only the right one gives the value back.
  const toUnits = value => {
    const near = Math.round(value * 10000);
    return [near, near - 1, near + 1].find(units => units / 10000 === value) ?? near;
  };
  const isDecimal = value => typeof value === 'number' && Math.abs(value) <= mostDecimal && toUnits(value) / 10000 === value;
  const limitError = decimal => new RangeError(decimal ? 'A number went past the largest or smallest Decimal, 500 billion or -500 billion.'
    : 'A number went past the largest or smallest Long, 9,007,199,254,740,991 or -9,007,199,254,740,991.');
  // Half goes away from zero. The value is a whole number of ten thousandths.
  const roundUnits = (units, digits) => {
    const step = 10 ** (4 - Math.min(Math.max(digits, 0), 4));
    return step === 1 ? units : Math.sign(units) * Math.floor(Math.abs(units) / step + 0.5) * step;
  };
  // Days are counted from March, so a leap day comes last in its year.
  function readDate(text) {
    const match = /^([0-9]{4})-([0-9]{2})-([0-9]{2})(T[0-9:.Z+-]*)?$/.exec(text);
    if (!match) return null;
    const [year, month, day] = match.slice(1, 4).map(Number);
    return year > 0 && month > 0 && month <= 12 && day > 0 && day <= monthDays(year, month) ? { year, month, day } : null;
  }
  const monthDays = (year, month) => month === 2 ? 28 + (year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0)) : 30 + ((month + (month > 7)) % 2);
  function dayNumber({ year, month, day }) {
    const y = month > 2 ? year : year - 1;
    return 365 * y + Math.floor(y / 4) - Math.floor(y / 100) + Math.floor(y / 400) + Math.floor((153 * ((month + 9) % 12) + 2) / 5) + day;
  }
  function dateText({ year, month, day }) {
    return year > 0 && year < 10000 ? String(year).padStart(4, '0') + '-' + String(month).padStart(2, '0') + '-' + String(day).padStart(2, '0') : null;
  }
  function dateOf(number) {
    let year = Math.floor(number / 365.2425) + 1;
    while (dayNumber({ year, month: 1, day: 1 }) > number) year--;
    let month = 12;
    while (dayNumber({ year, month, day: 1 }) > number) month--;
    return { year, month, day: number - dayNumber({ year, month, day: 1 }) + 1 };
  }
  const floatText = value => Object.is(value, -0) ? '0' : String(value);
  const textWork = {
    split: (text, separator) => separator ? text.split(separator) : characters(text),
    join: (items, separator) => items.join(separator),
    replace: (text, from, to) => from ? text.split(from).join(to) : text,
    find(text, part) {
      const at = text.indexOf(part);
      return at < 0 ? null : characters(text.slice(0, at)).length;
    },
    contains: (text, part) => text.includes(part),
    starts_with: (text, part) => text.startsWith(part),
    ends_with: (text, part) => text.endsWith(part),
    slice: (text, start, end) => characters(text).slice(Math.max(start, 0), Math.max(end, 0)).join(''),
    upper: text => changeCase(text, part => part.toUpperCase()),
    lower: text => changeCase(text, part => part.toLowerCase()),
    float_text: floatText,
    fixed_text(value, digits) {
      if (!Number.isFinite(value) || Math.abs(value) >= 1e21) return floatText(value);
      const text = value.toFixed(Math.min(Math.max(digits, 0), 20));
      return /^-[0.]*$/.test(text) ? text.slice(1) : text;
    },
    parse_int(text) {
      const clean = text.trim();
      const value = Number(clean);
      return /^[+-]?[0-9]+$/.test(clean) && value >= -2147483648 && value <= 2147483647 ? value + 0 : null;
    },
    parse_float(text) {
      const clean = text.trim();
      const value = Number(clean);
      return /^[+-]?([0-9]+\.?[0-9]*|\.[0-9]+)([eE][+-]?[0-9]+)?$/.test(clean) && Number.isFinite(value) ? value + 0 : null;
    },
    limit(decimal) { throw limitError(decimal); },
    to_decimal_Float(value) {
      const rounded = Number(textWork.fixed_text(value, 4));
      if (!(Math.abs(rounded) <= mostDecimal)) throw limitError(true);
      return rounded + 0;
    },
    round_to(value, digits) {
      const units = roundUnits(toUnits(value), digits);
      if (Math.abs(units) > mostDecimal * 10000) throw limitError(true);
      return units / 10000 + 0;
    },
    fixed_text_Decimal(value, digits) {
      const places = Math.min(Math.max(digits, 0), 20);
      const units = roundUnits(toUnits(value), digits);
      const text = String(Math.abs(units)).padStart(5, '0');
      return (units < 0 ? '-' : '') + text.slice(0, -4) + (places ? '.' + text.slice(-4).padEnd(places, '0').slice(0, places) : '');
    },
    parse_long(text) {
      const clean = text.trim();
      return /^[+-]?[0-9]+$/.test(clean) && Number.isSafeInteger(Number(clean)) ? Number(clean) + 0 : null;
    },
    parse_decimal(text) {
      const match = /^([+-]?)([0-9]*)(?:\.([0-9]*))?$/.exec(text.trim());
      if (!match || !(match[2] || match[3])) return null;
      const places = (match[3] ?? '').replace(/0+$/, '');
      const units = Number(match[2] + places.padEnd(4, '0'));
      if (places.length > 4 || units > mostDecimal * 10000) return null;
      return (match[1] === '-' ? -units : units) / 10000 + 0;
    },
    utc_today: () => new Date().toISOString().slice(0, 10),
    valid_date: text => readDate(text) !== null,
    add_days(text, days) {
      const date = readDate(text);
      return date && dayNumber(date) + days > 0 ? dateText(dateOf(dayNumber(date) + days)) : null;
    },
    add_months(text, months) {
      const date = readDate(text);
      if (!date) return null;
      const total = date.year * 12 + date.month - 1 + months;
      const [year, month] = [Math.floor(total / 12), total - Math.floor(total / 12) * 12 + 1];
      return dateText({ year, month, day: Math.min(date.day, monthDays(year, month)) });
    },
    days_between(from, to) {
      const [first, last] = [readDate(from), readDate(to)];
      return first && last ? dayNumber(last) - dayNumber(first) : null;
    },
    weekday(text) {
      const date = readDate(text);
      // 1 is Monday and 7 is Sunday. Day 3 of this count was a Friday.
      return date ? (dayNumber(date) + 1) % 7 + 1 : null;
    },
    // JavaScript puts some rare characters in a different order than their numbers, so compare the numbers.
    compare(left, right) {
      const a = characters(left), b = characters(right);
      for (let i = 0; i < a.length && i < b.length; i++) {
        if (a[i] !== b[i]) return a[i].codePointAt(0) < b[i].codePointAt(0) ? -1 : 1;
      }
      return Math.sign(a.length - b.length);
    }
  };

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
          if (isWide(present)) memory().setFloat64(address, stored, true);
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
      const itemSize = element => program.layouts.get(element)?.row || (isWide(element) ? 8 : 4);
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
          if (isWide(field.type)) data.setFloat64(address + field.offset, stored[index], true);
          else data.setInt32(address + field.offset, stored[index], true);
        });
      }
      const readAt = (type, address) => reveal(type, decode(type, isWide(type)
        ? memory().getFloat64(address, true) : memory().getInt32(address, true)));
      function readValue(layout, address) {
        const read = field => readAt(field.type, address + field.offset);
        if (!layout.choice) return Object.freeze(Object.fromEntries(layout.fields.map(field => [field.name, read(field)])));
        const field = layout.fields[memory().getInt32(address, true)];
        return Object.freeze({ case: field.name, value: read(field) });
      }
      // Inside a call a missing optional is 0. Numbers, Bools, and lists can also be 0, so an optional one
      // is held in a box.
      const boxed = type => type === 'Int' || type === 'Bool' || isWide(type) || type.startsWith('Array[');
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
        if (type === 'Int' || type === 'Float' || type === 'Long') return value;
        if (type === 'Decimal') return value / 10000;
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
        if (type === 'Int' || type === 'Float' || type === 'Long') return value;
        // Inside a call a Decimal is a count of ten thousandths.
        if (type === 'Decimal') return toUnits(value);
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
        if (type === 'Long' && Number.isSafeInteger(value)) return value + 0;
        if (type === 'Decimal' && isDecimal(value)) return value + 0;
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
          if (entry.module === 'flint' && Object.hasOwn(textWork, entry.kind)) {
            const plain = args.map((value, index) => program.arrays.has(entry.params[index].type) ? reveal(entry.params[index].type, value) : value);
            const result = textWork[entry.kind](...plain);
            return place(entry.result, Array.isArray(result) ? { items: result, length: result.length } : result);
          }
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
  return { load, instantiate, isDecimal, TypeErrorAtBoundary };
})();

if (typeof module !== 'undefined') module.exports = FlintHosted;
