'use strict';

function typeBridge(context, fail) {
  const nodes = [];
  const ids = new WeakMap();
  const groups = [];
  const scopes = [];
  const annotations = new WeakMap();
  const propagations = new WeakMap();
  const { recordTypes, choiceTypes, signatures, hosted, gameLists, frameLists } = context;

  function id(node) {
    if (!node) return -1;
    if (!ids.has(node)) ids.set(node, nodes.push(node) - 1);
    return ids.get(node);
  }
  const group = items => items ? groups.push(items) - 1 : -1;
  const token = node => node.token ?? node;
  const transform = scope => scopes.push(scope) - 1;
  const local = (scope, name) => scopes[scope].locals.get(name);
  const list = (scope, name) => scopes[scope].lists.get(name);
  function diagnostic(node, message, hint) {
    fail(token(nodes[node]), message, hint);
  }

  return {
    verify(run) {
      for (const fields of recordTypes.values()) {
        for (const field of fields) run('check_declared', id(field), field.type);
      }
      for (const variants of choiceTypes.values()) {
        for (const field of variants.values()) run('check_declared', id(field), field.type);
      }
      for (const fn of context.declarations) {
        for (const param of fn.params) run('check_declared', id(param), param.type);
        if (fn.result) run('check_declared', id(fn), fn.result);
      }
      for (const fn of context.functions) {
        const scope = transform({ locals: new Map(), lists: new Map(context.listDeclarations), loops: new Set(), fn });
        run('check_function', group(fn.body), group(fn.params), scope, fn.result ?? '', id(fn));
      }
      return { types: annotations, propagations };
    },
    bindings: {
      node_kind: handle => nodes[handle].kind ?? '',
      node_name: handle => token(nodes[handle]).value ?? '',
      node_child: (handle, member) => id(nodes[handle][member]),
      node_group: (handle, member) => group(nodes[handle][member]),
      group_size: handle => groups[handle].length,
      group_item: (handle, index) => id(groups[handle][index]),
      fail_type: diagnostic,
      fail_hint: diagnostic,
      choice_hint(kind) {
        const variants = choiceTypes.get(kind);
        if (kind.endsWith('?')) return kind + ' cases: some(value) and none.';
        return variants
          ? kind + ' cases: ' + [...variants].map(([tag, field]) => tag + ': ' + field.type).join(', ') + '.'
          : 'Found ' + kind + '.';
      },
      remember_propagation(handle, success, failure, target) {
        propagations.set(nodes[handle], { success, failure, target });
        return true;
      },
      remember_type(handle, kind) { annotations.set(nodes[handle], kind); return true; },
      node_annotation: handle => nodes[handle].annotation ?? '',
      note_type(kind) { context.noteArrays(kind); return true; },
      use_array(kind, operation) { context.useArray(kind, operation); return true; },
      use_optional(kind, operation) { context.useOptional(kind, operation); return true; },
      use_text(name) { context.useText(name); return true; },
      field_names: kind => (recordTypes.get(kind) ?? []).map(field => field.token.value).join(', '),
      optional_item: kind => kind.endsWith('?') ? kind.slice(0, -1) : '',
      signature_type: name => signatures.get(name)?.result ?? '',
      signature_parameters: name => group(signatures.get(name)?.params),
      parameter_type: handle => nodes[handle].type,
      argument_hint(name) {
        const entry = signatures.get(name);
        return entry.kind === 'new'
          ? ' (' + entry.params.map(param => param.token.value + ': ' + param.type).join(', ') + ')'
          : '';
      },
      array_element: kind => kind.startsWith('Array[') && kind.endsWith(']') ? kind.slice(6, -1) : '',
      use_arithmetic(kind, op) { context.useArithmetic(kind, op); return true; },
      library_function: name => Boolean(signatures.get(name)?.library),
      page_function: name => Boolean(signatures.get(name)?.body),
      handler_name: handle => context.literalText(token(nodes[handle])),
      has_variants: name => Boolean(signatures.get(name)?.variants),
      choose_variant(handle, name, kind) {
        const entry = context.useVariant(name, kind);
        if (entry) nodes[handle].target = entry;
        return entry?.result ?? '';
      },
      literal_as(handle, kind) { nodes[handle].precise = kind; return true; },
      literal_problem(handle, kind) {
        const { value } = token(nodes[handle]);
        if (kind === 'Long' && value.includes('.')) return 'A Long holds only whole numbers.';
        if (kind === 'Decimal' && /\.\d{4}\d*[1-9]/.test(value)) return 'A Decimal has at most four digits after the point.';
        return Number(value) <= (kind === 'Long' ? 9007199254740991 : 500000000000) ? '' : 'Number is outside the range of ' + kind + '.';
      },
      literal_type(handle) {
        const literal = token(nodes[handle]);
        return literal.kind !== 'number' ? 'Bool' : literal.value.includes('.') ? 'Float' : 'Int';
      },
      literal_fits(handle) {
        const literal = token(nodes[handle]);
        if (literal.kind !== 'number') return true;
        const value = Number(literal.value);
        return Number.isFinite(value) && (literal.value.includes('.') || value <= 2147483647);
      },
      hosted_types: () => hosted,
      declared_type: kind => recordTypes.has(kind) || choiceTypes.has(kind),
      record_fields: kind => group(recordTypes.get(kind)),
      choice_cases: kind => group(choiceTypes.has(kind) ? [...choiceTypes.get(kind).values()] : null),
      field_type: (kind, name) => recordTypes.get(kind)?.find(field => field.token.value === name)?.type ?? '',
      case_type: (kind, tag) => choiceTypes.get(kind)?.get(tag)?.type ?? '',
      function_result: scope => scopes[scope].fn.result ?? '',
      fresh_scope(scope) {
        const parent = scopes[scope];
        return transform({ fn: parent.fn, locals: new Map(parent.locals), lists: new Map(parent.lists), loops: new Set(parent.loops) });
      },
      local_type: (scope, name) => local(scope, name)?.kind ?? '',
      local_record: (scope, name) => local(scope, name)?.record ?? '',
      local_mutable: (scope, name) => local(scope, name)?.mutable ?? false,
      set_local(scope, name, kind, record, mutable) {
        scopes[scope].locals.set(name, { kind, record, mutable });
        return true;
      },
      list_record: (scope, name) => list(scope, name)?.record ?? '',
      list_lifetime: (scope, name) => list(scope, name)?.lifetime ?? '',
      set_frame_list(scope, name, record) { scopes[scope].lists.set(name, { record, lifetime: 'frame' }); return true; },
      loop_active: (scope, name) => scopes[scope].loops.has(name),
      activate_loop(scope, name) { scopes[scope].loops.add(name); return true; },
      permitted_push(scope, lifetime) {
        const fn = scopes[scope].fn.token;
        return fn.kind === 'each_frame' || (fn.value === 'init' && lifetime === 'game');
      },
      permits_frame_list: handle => frameLists.has(nodes[handle]),
      // Browser code sees server functions as remote imports; server code sees their declarations.
      server_function(name) {
        const entry = signatures.get(name);
        return entry?.kind === 'remote' || Boolean(entry?.server && entry.body);
      },
      waiting_function: name => signatures.get(name)?.waits ?? false,
      use_start(name) { context.useStart(name); return true; },
      host_entry(name) {
        const target = signatures.get(name)?.token;
        return (gameLists.size + frameLists.size > 0) && (target?.kind === 'each_frame' || target?.value === 'init');
      }
    }
  };
}

function bootstrapTypeChecker(source, seedCompiler, hosted) {
  let active;
  const bindings = Object.fromEntries(Object.keys(typeBridge({}).bindings).map(name =>
    [name, (...args) => active[name](...args)]));
  const checker = hosted.load(source, seedCompiler, bindings);
  return context => {
    const bridge = typeBridge(context, seedCompiler.diagnostic);
    const previous = active;
    active = bridge.bindings;
    try {
      return bridge.verify(checker.run);
    } finally {
      active = previous;
    }
  };
}

if (typeof module !== 'undefined') module.exports = bootstrapTypeChecker;
