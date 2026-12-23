'use strict';

// Count a number's ten thousandths from its digits, so none are lost.
function decimalUnits(text) {
  const [whole, places = ''] = text.split('.');
  return Number(whole + places.slice(0, 4).padEnd(4, '0'));
}

function outputBridge(context) {
  const { literalText } = context;
  const { functions, imports, signatures, hosted, frameLists, gameLists, checkedTypes, propagations, offset, builtins = [], heap, checksNumbers = false } = context;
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
  let makerSlots = new Map();
  let turnSlot = -1;
  let sumSlots = new Map();
  // In memory, each literal is a finished string placed before the heap.
  const literalStart = heap?.literals ?? 0;
  const literalData = [];
  const literalAddresses = new Map();
  const align = size => Math.ceil(size / 8) * 8;
  // One entry for the function and one for each loop around the code being written.
  let regions = [];
  // Blocks open inside the loop being written, with the counts of the loops around it.
  let nesting = 0;
  let loops = [];
  function hasContinue(node) {
    if (Array.isArray(node)) return node.some(hasContinue);
    if (!node || typeof node !== 'object') return false;
    if (node.kind === 'continue') return true;
    // A loop inside this one keeps its own continue.
    if (['while', 'for', 'each'].includes(node.kind)) return false;
    return Object.entries(node).some(([key, part]) => key !== 'token' && hasContinue(part));
  }
  const newBuffer = (bytes = []) => buffers.push(bytes) - 1;
  function id(node) {
    if (!node) return -1;
    if (!ids.has(node)) ids.set(node, nodes.push(node) - 1);
    return ids.get(node);
  }
  const group = items => items ? groups.push(items) - 1 : -1;
  const codeColumn = column => ({ offset: column.offset, kind: column.type });
  const token = node => node.token ?? node;

  // Names in this function that only ever hold a record made right there and are only read one field at a
  // time. Nothing else can see such a record, so its fields can live in slots and it is never made.
  let fieldNames = new Set();
  const spreadLimit = 1000;
  const spread = new WeakMap(); // from a name's slot to the fields it holds
  const made = node => {
    const entry = node?.kind === 'call' ? entries[signatures.get(token(node).value)?.index] : null;
    return entry?.work === 'new' ? entry : null;
  };
  const madeRecord = node => {
    const entry = made(node);
    return entry && entry.tag < 0 && hosted.records.has(entry.result) ? entry : null;
  };
  function findFieldNames(body) {
    const found = new Set();
    const whole = new Set();
    let slots = 0;
    const pending = [...body];
    while (pending.length) {
      const node = pending.pop();
      if (Array.isArray(node)) { for (const part of node) pending.push(part); continue; }
      if (!node || typeof node !== 'object') continue;
      const name = token(node).value;
      if (node.kind === 'while') findSafeSteps(node);
      if (node.kind === 'read') whole.add(name);
      if (node.kind === 'assign' || node.kind === 'let' || node.kind === 'var') {
        const entry = madeRecord(node.value);
        if (entry) { found.add(name); slots += entry.params.length; } else whole.add(name);
      }
      if (node.kind === 'match') {
        const chosen = made(node.value)?.tag >= 0 && node.cases.find(arm => token(arm.tag).value === token(node.value).value);
        const entry = chosen && madeRecord(node.value.args[0]);
        if (entry) { found.add(token(chosen.binding).value); slots += entry.params.length; }
      }
      for (const [key, part] of Object.entries(node)) if (key !== 'token' && part && typeof part === 'object') pending.push(part);
    }
    // Engines limit the slots in one function.
    return slots > spreadLimit ? new Set() : new Set([...found].filter(name => !whole.has(name)));
  }

  // Whole numbers are worked out in 64 bits and checked once at the end. A result this function gives as n
  // is never past 2^n, so 63 is the most: 2^63 itself becomes a number that the check still refuses.
  const wideSizes = new WeakMap();
  const checkedParts = new WeakSet();
  function wideSize(node) {
    const op = token(node).value;
    if (node.kind !== 'binary' || op === '/' || op === '%' || checkedTypes.get(node) !== 'Int') return 31;
    if (!wideSizes.has(node)) {
      const combine = (left, right) => op === '*' ? left + right : Math.max(left, right) + 1;
      const size = combine(wideSize(node.left), wideSize(node.right));
      // When the parts are too big together, each one is checked by itself first.
      if (size > 63) checkedParts.add(node);
      wideSizes.set(node, size > 63 ? combine(31, 31) : size);
    }
    return wideSizes.get(node);
  }

  // In while i < limit { ... i = i + 1 }, i is below another Int just before it goes up by one, so it
  // always fits. That holds when nothing else in the loop changes i, and the step runs once a turn.
  const safeSteps = new WeakSet();
  function findSafeSteps(loop) {
    const bounded = new Map();
    const conditions = [loop.condition];
    while (conditions.length) {
      const node = conditions.pop(), op = token(node).value;
      if (node.kind !== 'binary') continue;
      if (op === 'and') conditions.push(node.left, node.right);
      const ends = op === '<' ? [node.left, node.right] : op === '>' ? [node.right, node.left] : [];
      ends.forEach((end, index) => { if (end.kind === 'read') bounded.set(token(end).value + '+-'[index], true); });
    }
    if (!bounded.size) return;
    const changes = new Map();
    const pending = [[loop.condition, false], ...loop.body.map(node => [node, false])];
    while (pending.length) {
      const [node, repeats] = pending.pop();
      if (Array.isArray(node)) { for (const part of node) pending.push([part, repeats]); continue; }
      if (!node || typeof node !== 'object') continue;
      if (node.kind === 'assign') {
        const name = token(node).value;
        changes.set(name, changes.has(name) || repeats ? null : node.value);
      }
      const inner = repeats || ['while', 'for', 'each'].includes(node.kind);
      for (const [key, part] of Object.entries(node)) if (key !== 'token' && part && typeof part === 'object') pending.push([part, inner]);
    }
    for (const [name, value] of changes) {
      if (value?.kind === 'binary' && value.left.kind === 'read' && token(value.left).value === name &&
          value.right.kind === 'literal' && token(value.right).value === '1' && checkedTypes.get(value) === 'Int' &&
          bounded.has(name + token(value).value)) safeSteps.add(value);
    }
  }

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
        return { work: fn.work ?? '', size: fn.size ?? 0, tag: fn.tag ?? -1, precise: Boolean(fn.precise) };
      },
      builtin_offset: (index, param) => entries[index].offsets[param],
      heap_start: () => heap ? Math.max(heap.start, literalStart + literalData.length) : 0,
      // Space before the literals for one small record on its way into a list.
      row_scratch: () => literalStart - 16,
      made_row: handle => Boolean(heap && madeRecord(nodes[handle]) && hosted.rowSize(madeRecord(nodes[handle]).result)),
      row_size: kind => hosted.rowSize?.(kind) ?? 0,
      heap_pages: () => heap ? heap.pages + Math.ceil(literalData.length / 65536) : 0,
      literal_start: () => literalStart,
      literal_bytes: () => newBuffer([...literalData]),
      begin_region() {
        regions.push({ lowest: Infinity, allocates: false });
        return true;
      },
      // Says whether a loop makes values and keeps none of them. The slots before mark are from outside it.
      end_region(mark) {
        const region = regions.pop();
        const around = regions.at(-1);
        around.lowest = Math.min(around.lowest, region.lowest);
        around.allocates ||= region.allocates;
        return region.allocates && region.lowest >= mark;
      },
      note_call(index) {
        if (regions.length && !entries[index].precise && !['at', 'equal', 'compare', 'to_float', 'round', 'floor', 'ceiling'].includes(entries[index].work)) regions.at(-1).allocates = true;
        return true;
      },
      note_assign(slot, kind) {
        if (!['Int', 'Float', 'Bool', 'Long', 'Decimal'].includes(kind)) regions.at(-1).lowest = Math.min(regions.at(-1).lowest, slot);
        return true;
      },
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
        makerSlots = new Map();
        turnSlot = -1;
        sumSlots = new Map();
        fieldNames = findFieldNames(fn.body);
        if (!heap) fieldNames = new Set();
        regions = [{ lowest: Infinity, allocates: false }];
        nesting = 0;
        loops = [];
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
      // Says whether this name can hold the record's fields in slots instead of a real record.
      can_spread(scope, name, value) {
        const slot = scopes[scope].locals.get(name);
        return fieldNames.has(name) && Boolean(madeRecord(nodes[value])) && (!slot || spread.has(slot));
      },
      // The first of the slots that hold this name's fields. This makes the name visible, so call it only
      // after the record's values are worked out: a block inside them may use the same name.
      spread_slots(scope, name, value) {
        const entry = madeRecord(nodes[value]);
        const locals = scopes[scope].locals;
        if (!locals.has(name)) {
          const index = paramCount + localTypes.length;
          localTypes.push(...entry.params.map(param => param.type));
          const slot = { index, list: -1 };
          spread.set(slot, entry.params.map(param => param.token.value));
          locals.set(name, slot);
        }
        return locals.get(name).index;
      },
      field_slot(scope, name, member) {
        const slot = scopes[scope].locals.get(name);
        if (!spread.has(slot)) return -1;
        const position = spread.get(slot).indexOf(member);
        if (position < 0) throw new Error('No slot holds ' + name + '.' + member + '.');
        return slot.index + position;
      },
      // One slot counts the turns of every loop in the function. has_turns says whether it has any.
      turn_slot() {
        if (turnSlot < 0) turnSlot = paramCount + localTypes.push('Int') - 1;
        return turnSlot;
      },
      has_turns: () => turnSlot >= 0,
      made_case: handle => Boolean(heap) && made(nodes[handle])?.tag >= 0,
      scope_forget(scope, name) {
        scopes[scope].locals.delete(name);
        return true;
      },
      // A constructor needs its slots only until its value is built, so every use of it can share them.
      maker_slots(index) {
        if (!makerSlots.has(index)) {
          makerSlots.set(index, paramCount + localTypes.length);
          localTypes.push(...entries[index].params.map(param => param.type), 'Int');
        }
        return makerSlots.get(index);
      },
      // A sum needs these only while its result is checked, so every sum in a function shares them. With
      // slots of their own, a function with thousands of sums took gigabytes for the browser to load.
      sum_slot(name, kind) {
        if (!sumSlots.has(name)) sumSlots.set(name, paramCount + localTypes.push(kind) - 1);
        return sumSlots.get(name);
      },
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
        const value = literalText(token(nodes[handle]));
        const index = hosted.literals.indexOf(value);
        return index < 0 ? hosted.literals.push(value) - 1 : index;
      },
      literal_address(handle) {
        const value = literalText(token(nodes[handle]));
        if (!literalAddresses.has(value)) {
          const text = encoder.encode(value);
          const address = literalStart + literalData.length;
          for (const part of [text.length, address + 16, 0, 0]) {
            for (let shift = 0; shift < 32; shift += 8) literalData.push(part >>> shift & 255);
          }
          for (const part of text) literalData.push(part);
          while (literalData.length < align(literalData.length)) literalData.push(0);
          literalAddresses.set(value, address);
        }
        return literalAddresses.get(value);
      },
      literal_int(handle) {
        const value = token(nodes[handle]);
        return value.kind === 'number' ? Number(value.value) : Number(value.value === 'true');
      },
      wide_size: handle => wideSize(nodes[handle]),
      checks_numbers: () => checksNumbers,
      checked_parts: handle => checkedParts.has(nodes[handle]),
      safe_step: handle => safeSteps.has(nodes[handle]),
      empty_text: handle => literalText(token(nodes[handle])) === '',
      nest(change) { nesting += change; return true; },
      enter_loop() { loops.push(nesting); nesting = 0; return true; },
      exit_loop() { nesting = loops.pop(); return true; },
      open_blocks: () => nesting,
      continues: handle => hasContinue(nodes[handle].body),
      chosen_function: handle => nodes[handle].target?.index ?? -1,
      param_name: (index, param) => entries[index].params[param].token.value,
      // A Decimal in the code counts ten thousandths, like every other Decimal in a call.
      literal_float: handle => nodes[handle].precise === 'Decimal' ? decimalUnits(token(nodes[handle]).value) : Number(token(nodes[handle]).value),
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
    const bridge = outputBridge({ ...context, literalText: seedCompiler.literalText });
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
