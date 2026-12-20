'use strict';

const FlintHosted = (() => {
  class TypeErrorAtBoundary extends TypeError {
    constructor(path, expected) {
      super('Expected ' + expected + ' at ' + path + '.');
      this.field = path.split('.').at(-1);
    }
  }

  function load(source, compiler, bindings = {}, { target = 'server', transport } = {}) {
    return instantiate(compiler.compileGame(source, { host: true, target }), bindings, transport);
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
      function put(type, value) {
        if (type === 'String' && strings.has(value)) return strings.get(value);
        const handle = handles.push({ type, value });
        if (type === 'String') strings.set(value, handle);
        return handle;
      }
      function decode(type, value) {
        if (type === 'Int' || type === 'Float') return value;
        if (type === 'Bool') return value !== 0;
        const entry = handles[value - 1];
        if (!entry || entry.type !== type) throw new Error('Invalid Flint handle for ' + type + '.');
        return entry.value;
      }
      function encode(type, value, path) {
        if (type === 'Int' && Number.isInteger(value) && value >= -2147483648 && value <= 2147483647) return value;
        if (type === 'Float' && typeof value === 'number' && Number.isFinite(value)) return value;
        if (type === 'Bool' && typeof value === 'boolean') return Number(value);
        if (type === 'String' && typeof value === 'string') return put(type, value);
        const element = program.arrays.get(type);
        if (element && Array.isArray(value)) {
          const entries = Array.from(value, (entry, i) => decode(element, encode(element, entry, path + '[' + i + ']')));
          return put(type, Object.freeze(entries));
        }
        const choice = program.choiceTypes.get(type);
        if (choice && value && typeof value === 'object' && !Array.isArray(value) &&
            Object.keys(value).length === 2 && Object.hasOwn(value, 'case') && Object.hasOwn(value, 'value')) {
          const variant = choice.get(value.case);
          if (!variant) throw new TypeErrorAtBoundary(path + '.case', 'a case of ' + type);
          const payload = decode(variant.type, encode(variant.type, value.value, path + '.value'));
          return put(type, Object.freeze({ case: value.case, value: payload }));
        }
        const fields = program.recordTypes.get(type);
        if (fields && value && typeof value === 'object' && !Array.isArray(value) &&
            Object.keys(value).length === fields.length) {
          const record = Object.fromEntries(fields.map(field => {
            const key = field.token.value;
            if (!Object.hasOwn(value, key)) throw new TypeErrorAtBoundary(path + '.' + key, field.type);
            const checked = encode(field.type, value[key], path + '.' + key);
            return [key, decode(field.type, checked)];
          }));
          return put(type, Object.freeze(record));
        }
        throw new TypeErrorAtBoundary(path, type);
      }

      const imports = { flint: Object.create(null), host: Object.create(null), remote: Object.create(null) };
      const remoteCalls = program.imports.some(entry => entry.kind === 'remote');
      if (asynchronous && remoteCalls && typeof WebAssembly.Suspending !== 'function') {
        throw new Error('This browser needs support for WebAssembly JavaScript Promise Integration.');
      }
      for (const entry of program.imports) {
        if (entry.kind === 'remote') {
          imports.remote[entry.name] = asynchronous ? new WebAssembly.Suspending(async (...values) => {
            const args = entry.params.map((param, index) => decode(param.type, values[index]));
            const result = await transport(entry.name, args);
            return encode(entry.result, result, entry.name + ' response');
          }) : () => { throw new Error('A server call needs asynchronous invocation.'); };
          continue;
        }
        imports[entry.module][entry.name] = (...values) => {
          if (entry.kind === 'literal') return put('String', literals[values[0]]);
          const args = entry.params.map((param, index) => decode(param.type, values[index]));
          switch (entry.kind) {
            case 'int_text': return put('String', String(args[0]));
            case 'concat': return put('String', args[0] + args[1]);
            case 'array_count': return args[0].length;
            case 'array_at':
              if (args[1] < 0 || args[1] >= args[0].length) throw new RangeError('Flint array index is out of bounds.');
              return encode(entry.result, args[0][args[1]], 'Array entry');
            case 'trim': return put('String', args[0].trim());
            case 'length': return Array.from(args[0]).length;
            case 'new':
              return put(entry.result, Object.freeze(Object.fromEntries(
                entry.params.map((param, index) => [param.token.value, args[index]])
              )));
            case 'choice_new':
              return put(entry.result, Object.freeze({ case: entry.caseName, value: args[0] }));
            case 'choice_tag': return entry.cases.indexOf(args[0].case);
            case 'choice_payload':
              if (args[0].case !== entry.caseName) throw new Error('Unexpected choice case.');
              return encode(entry.result, args[0].value, entry.caseName);
            case 'get': return encode(entry.result, args[0][entry.field], entry.field);
            case 'external':
              return encode(entry.result, bindings[entry.name](...args), entry.name + ' result');
            default: throw new Error('Unknown Flint import.');
          }
        };
      }
      let inputs;
      try {
        inputs = signature.params.map((param, index) => encode(param.type, args[index], param.token.value));
      } catch (error) {
        if (error instanceof TypeErrorAtBoundary) error.input = true;
        throw error;
      }
      const instance = new WebAssembly.Instance(module, imports);
      const call = instance.exports[name];
      if (asynchronous && remoteCalls) return WebAssembly.promising(call)(...inputs)
        .then(value => decode(signature.result, value));
      return decode(signature.result, call(...inputs));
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
