'use strict';

function outputBridge(context) {
  const { functions, imports, signatures, hosted, frameLists, gameLists, checkedTypes, propagations, offset, builtins = [], heap } = context;
  const nodes = [];
  const ids = new WeakMap();
  const groups = [];
  const buffers = [];
  const scopes = [];
  const lists = [...gameLists.values(), ...frameLists.values()];
  const listIds = new Map(lists.map((layout, index) => [layout, index]));
  const fields = lists.map(layout => [...layout.fields.values()]);
  const gameBindings = new Map([...gameLists].map(([name, layout]) => [name, listIds.get(layout)]));
  const entries = [...imports, ...builtins, ...functions];
  // A value is read by calling an import, or straight from memory when index is -1.
  const access = entry => ({ index: entry.index, offset: entry.offset ?? 0, kind: entry.result });
  const encoder = new TextEncoder();
  let params = [];
  let paramCount = 0;
  let localTypes = [];
  const newBuffer = (bytes = []) => buffers.push(bytes) - 1;
  function id(node) {
    if (!node) return -1;
    if (!ids.has(node)) ids.set(node, nodes.push(node) - 1);
    return ids.get(node);
  }
  const group = items => items ? groups.push(items) - 1 : -1;
  const codeColumn = column => ({ offset: column.offset, kind: column.type });
  const token = node => node.token ?? node;

  return {
    bytes: handle => Uint8Array.from(buffers[handle]),
    bindings: {
      buffer: () => newBuffer(),
      buffer_size: out => buffers[out].length,
      byte(out, value) {
        if (value < 0 || value > 255) throw new RangeError('WebAssembly byte out of range.');
        buffers[out].push(value);
        return true;
      },
      append_buffer(out, other) {
        for (const value of buffers[other]) buffers[out].push(value);
        return true;
      },
      utf8: value => newBuffer(encoder.encode(value)),
      float64_bytes(out, value) {
        const bytes = new Uint8Array(8);
        new DataView(bytes.buffer).setFloat64(0, value, true);
        for (const part of bytes) buffers[out].push(part);
        return true;
      },
      function_count: () => entries.length,
      import_count: () => imports.length,
      builtin_count: () => builtins.length,
      builtin_info(index) {
        const fn = entries[index];
        return { work: fn.work, size: fn.size ?? 0, tag: fn.tag ?? -1 };
      },
      builtin_offset: (index, param) => entries[index].offsets[param],
      heap_start: () => heap?.start ?? 0,
      heap_pages: () => heap?.pages ?? 0,
      check_index: () => heap?.check ?? -1,
      function_info(index) {
        const fn = entries[index];
        return { name: fn.name ?? fn.token.value, module: fn.module ?? '',
          params: fn.params.map(param => param.type), result: fn.result ?? '', body: group(fn.body) };
      },
      memory_size: () => offset,
      node_kind: handle => nodes[handle].kind ?? '',
      node_name: handle => token(nodes[handle]).value ?? '',
      node_type(handle) {
        if (!checkedTypes.has(nodes[handle])) throw new Error('WebAssembly lowering needs a checked node.');
        return checkedTypes.get(nodes[handle]);
      },
      child: (handle, member) => id(nodes[handle][member]),
      group: (handle, member) => group(nodes[handle][member]),
      count: handle => groups[handle].length,
      item: (handle, index) => id(groups[handle][index]),
      scope_reset(index) {
        const fn = entries[index];
        localTypes = [];
        params = fn.params;
        paramCount = params.length;
        const locals = new Map(fn.params.map((param, index) => [param.token.value, { index, list: -1 }]));
        scopes.length = 0;
        return scopes.push({ locals, lists: new Map(gameBindings) }) - 1;
      },
      scope_child(scope) {
        return scopes.push({ locals: new Map(scopes[scope].locals), lists: new Map(scopes[scope].lists) }) - 1;
      },
      slot_lookup: (scope, name) => scopes[scope].locals.get(name) ?? { index: -1, list: -1 },
      slot_kind(scope, name) {
        const index = scopes[scope].locals.get(name).index;
        return index < paramCount ? params[index].type : localTypes[index - paramCount];
      },
      slot_bind(scope, name, index, list) {
        scopes[scope].locals.set(name, { index, list });
        return true;
      },
      allocate_slot: kind => paramCount + localTypes.push(kind) - 1,
      slot_types: () => localTypes,
      frame_list: node => listIds.get(frameLists.get(nodes[node])) ?? -1,
      list_bind(scope, name, list) { scopes[scope].lists.set(name, list); return true; },
      list_lookup: (scope, name) => scopes[scope].lists.get(name),
      list_offset: list => lists[list].offset,
      list_capacity: list => lists[list].capacity,
      column_by_name: (list, name) => codeColumn(lists[list].fields.get(name)),
      column_by_index: (list, index) => codeColumn(fields[list][index]),
      function_index: name => signatures.get(name).index,
      start_index: name => signatures.get(name).start?.index ?? -1,
      finish_index: name => signatures.get(name).finish.index,
      intrinsic_index: name => hosted[name].index,
      array_item: kind => kind.startsWith('Array[') && kind.endsWith(']') ? kind.slice('Array['.length, -1) : '',
      array_access: (name, kind) => access(hosted.arrays.get(kind)[name.slice('array_'.length)]),
      optional_type: kind => kind.endsWith('?'),
      optional_access: (operation, kind) => access(hosted.optionals.get(kind)[operation]),
      field_access: (kind, name) => access(hosted.records.get(kind).get(name)),
      propagation_info(handle) {
        const node = nodes[handle];
        const plan = propagations.get(node);
        const choice = hosted.choices.get(checkedTypes.get(node.value));
        return {
          tag: access(choice.tag),
          success: access(choice.arms.get(plan.success).get),
          failure: access(choice.arms.get(plan.failure).get),
          target: signatures.get(plan.target).index
        };
      },
      choice_variant(kind, name) {
        const choice = hosted.choices.get(kind);
        const variant = choice.arms.get(name);
        return { tag: access(choice.tag), payload: access(variant.get), ordinal: variant.ordinal, kind: variant.get.result };
      },
      literal_index(handle) {
        const value = JSON.parse(token(nodes[handle]).value);
        const index = hosted.literals.indexOf(value);
        return index < 0 ? hosted.literals.push(value) - 1 : index;
      },
      literal_int(handle) {
        const value = token(nodes[handle]);
        return value.kind === 'number' ? Number(value.value) : Number(value.value === 'true');
      },
      literal_float: handle => Number(token(nodes[handle]).value),
      emitter_error(message) { throw new Error(message); }
    }
  };
}

function bootstrapCodegen(source, seedCompiler, hosted) {
  let active;
  const empty = { functions: [], imports: [], gameLists: new Map(), frameLists: new Map() };
  const bindings = Object.fromEntries(Object.keys(outputBridge(empty).bindings).map(name =>
    [name, (...args) => active[name](...args)]));
  const emitter = hosted.load(source, seedCompiler, bindings);
  return context => {
    const bridge = outputBridge(context);
    const previous = active;
    active = bridge.bindings;
    try {
      return bridge.bytes(emitter.run('emit_module'));
    } finally {
      active = previous;
    }
  };
}

if (typeof module !== 'undefined') module.exports = bootstrapCodegen;
