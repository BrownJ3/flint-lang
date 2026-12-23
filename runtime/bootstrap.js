'use strict';

function bootstrapLexer(source, seedCompiler, hosted) {
  let active;
  const scanner = hosted.load(source, seedCompiler, {
    source_line_count: () => active.lines.length,
    source_line_length: line => active.lines[line].length,
    source_code(line, offset) {
      const code = active.lines[line].charCodeAt(offset);
      return Number.isNaN(code) ? -1 : code;
    },
    source_text: (line, first, last) => active.lines[line].slice(first, last),
    emit_token(kind, line, first, last) {
      const token = { line: line + 1, column: first + 1 };
      if (kind === 'invalid') {
        const character = active.lines[line][first];
        seedCompiler.diagnostic({ ...token, value: character }, 'Unexpected character ' + JSON.stringify(character) + '.', seedCompiler.characterHint(character));
      }
      if (kind === 'unfinished_text') {
        seedCompiler.diagnostic({ ...token, value: active.lines[line][first] }, seedCompiler.unfinishedText, seedCompiler.textHint);
      }
      if (kind === 'unfinished_value') seedCompiler.diagnostic(token, seedCompiler.unfinishedValue);
      if (kind === 'newline' || kind === 'eof') {
        active.tokens.push({ kind, ...token });
      } else {
        active.tokens.push({ ...token, kind, value: active.lines[line].slice(first, last) });
      }
      return true;
    }
  });
  return text => {
    active = { lines: text.split(/\r\n?|\n/), tokens: [] };
    try {
      scanner.run('tokenize');
      return active.tokens;
    } finally {
      active = undefined;
    }
  };
}

function parserBridge(state, FlintDiagnostic) {
  const token = cursor => state.tokens[cursor] ?? state.tokens.at(-1);
  const node = handle => state.nodes[handle];
  const store = value => state.nodes.push(value) - 1;
  function report(cursor, message, hint) {
    FlintDiagnostic(token(cursor), message, hint);
  }
  function requireKind(cursor, kind, description = kind) {
    const found = token(cursor);
    if (found.kind !== kind) {
      // A word such as type means something in Flint, so it can't be a name.
      const reserved = kind === 'name' && /^[a-z_]+$/.test(found.value ?? '');
      report(cursor, 'Expected ' + description + '.', reserved ? found.value + ' is a reserved word in Flint, so pick another name.' : undefined);
    }
    return cursor + 1;
  }
  const shapes = {
    read: t => ({ kind: 'read', token: t }),
    call: (t, a) => ({ kind: 'call', token: t, args: node(a) }),
    push: (t, a) => ({ kind: 'push', token: t, args: node(a) }),
    field: (t, a) => ({ kind: 'field', token: t, member: token(a) }),
    access: (t, a) => ({ kind: 'access', token: t, value: node(a) }),
    not: (t, a) => ({ kind: 'not', token: t, value: node(a) }),
    template: (t, a) => ({ kind: 'template', token: t, parts: node(a) }),
    with: (t, a, b) => ({ kind: 'with', token: t, value: node(a), changes: node(b) }),
    // The operator in += is the character before the equals sign.
    change: (t, a, b) => ({ kind: 'binary', token: { ...t, kind: t.value[0], value: t.value[0] }, left: node(a), right: node(b) }),
    break: t => ({ kind: 'break', token: t }),
    continue: t => ({ kind: 'continue', token: t }),
    if: (t, a, b, c) => ({ kind: 'if', token: t, condition: node(a), yes: node(b), no: c < 0 ? null : node(c) }),
    match: (t, a, b) => ({ kind: 'match', token: t, value: node(a), cases: node(b) }),
    case: (t, a, b) => ({ tag: t, binding: a < 0 ? null : token(a), body: node(b) }),
    return: (t, a) => ({ kind: 'return', token: t, value: node(a) }),
    array: (t, a) => ({ kind: 'array', token: t, items: node(a) }),
    for: (t, a, b, c) => ({ kind: 'for', token: t, item: token(a), value: node(b), body: node(c) }),
    while: (t, a, b) => ({ kind: 'while', token: t, condition: node(a), body: node(b) }),
    together: (t, a) => ({ kind: 'together', token: t, body: node(a) }),
    each: (t, a, b) => ({ kind: 'each', token: t, item: token(a), body: node(b) }),
    let: (t, a) => ({ kind: 'let', token: t, value: node(a) }),
    var: (t, a) => ({ kind: 'var', token: t, value: node(a) }),
    assign: (t, a) => ({ kind: 'assign', token: t, value: node(a) }),
    write: (t, a, b) => ({ kind: 'write', token: t, member: token(a), value: node(b) }),
    game_list: (t, a, b) => ({ kind: 'list', lifetime: 'game', token: t, item: token(a), capacity: token(b) }),
    frame_list: (t, a, b) => ({ kind: 'list', lifetime: 'frame', token: t, item: token(a), capacity: token(b) }),
    import: (t, a, b, c) => ({ token: t, module: token(a).value, record: b < 0 ? null : token(b), name: c < 0 ? null : token(c) }),
    record: (t, a) => ({ token: t, fields: node(a) }),
    frame: (t, a, b) => ({ token: { ...t, value: 'frame' }, params: [{ token: token(a), type: 'Float' }], body: node(b) })
  };
  const groups = {
    function: 'functions', record: 'records', choice: 'choices', list: 'lists', import: 'libraryImports'
  };
  return {
    token_kind: cursor => token(cursor).kind,
    token_value: cursor => token(cursor).value ?? '',
    expect_token: requireKind,
    require_kind: requireKind,
    syntax_error: report,
    syntax_hint: report,
    change_node: (cursor, value) => store({ token: token(cursor), value: node(value) }),
    leaf_node: (kind, cursor) => store({ kind, token: token(cursor) }),
    propagate_node: (cursor, operand) => store({ kind: 'propagate', token: token(cursor), value: node(operand) }),
    negate_node: (cursor, operand) => store({ kind: 'negate', token: token(cursor), value: node(operand) }),
    binary_node: (cursor, left, right) => store({ kind: 'binary', token: token(cursor), left: node(left), right: node(right) }),
    sequence: () => store([]),
    append_node: (list, item) => Boolean(node(list).push(node(item))),
    syntax: (kind, cursor, ...args) => store(shapes[kind](token(cursor), ...args)),
    annotate(handle, type) { node(handle).annotation = type; return handle; },
    parameter: (cursor, type) => store({ token: token(cursor), type }),
    function_node(cursor, params, result, serverCursor, body, opening, end) {
      const signature = {
        token: token(cursor), params: node(params), result, server: serverCursor < 0 ? null : token(serverCursor)
      };
      if (body < 0) return store({ ...signature, external: true });
      const declaration = { ...signature, body: node(body), end: token(end) };
      if (opening >= 0) declaration.opening = token(opening);
      return store(declaration);
    },
    add_declaration: (group, handle) => Boolean(state.program[groups[group]].push(node(handle))),
    parse_name_or_if(cursor) {
      const result = state.host.parseNameOrIf(cursor);
      return { node: store(result.node), next: result.next };
    }
  };
}

function parserRuntime(source, seedCompiler, hosted) {
  let active;
  const bindings = Object.fromEntries(Object.keys(parserBridge({}, seedCompiler.diagnostic)).map(name =>
    [name, (...args) => active[name](...args)]));
  const parser = hosted.load(source, seedCompiler, bindings);
  return (state, entry, ...args) => {
    const previous = active;
    active = state.bridge;
    try {
      return parser.run(entry, ...args);
    } finally {
      active = previous;
    }
  };
}

function bootstrapExpressionParser(source, seedCompiler, hosted) {
  const declarations = '\nextern fn parse_name_or_if(cursor: Int) -> ParsedExpression\n';
  const run = parserRuntime(source + declarations, seedCompiler, hosted);
  return (tokens, host) => {
    const state = { tokens, host, nodes: [] };
    state.bridge = parserBridge(state, seedCompiler.diagnostic);
    return (cursor, minimum) => {
      const result = run(state, 'parse_expression', cursor, minimum);
      return { node: state.nodes[result.node], next: result.next };
    };
  };
}

function bootstrapProgramParser(source, seedCompiler, hosted) {
  const run = parserRuntime(source, seedCompiler, hosted);
  return tokens => {
    const program = { functions: [], records: [], choices: [], lists: [], libraryImports: [] };
    const state = { tokens, program, nodes: [] };
    state.bridge = parserBridge(state, seedCompiler.diagnostic);
    run(state, 'parse_program');
    return program;
  };
}

function bootstrapCompiler(sources, library, seedCompiler, hosted, loadTypeChecker, loadCodegen) {
  const tokenize = bootstrapLexer(sources.lexer, seedCompiler, hosted);
  const stageOne = seedCompiler.withStandardLibrary(library, tokenize);
  const expressions = bootstrapExpressionParser(sources.expressions, stageOne, hosted);
  const stageTwo = seedCompiler.withStandardLibrary(library, tokenize, expressions);
  const parseProgram = bootstrapProgramParser(sources.expressions + '\n' + sources.program, stageTwo, hosted);
  const stageThree = seedCompiler.withStandardLibrary(library, tokenize, expressions, parseProgram);
  if (!loadTypeChecker) return stageThree;
  const checkProgram = loadTypeChecker(sources.types, stageThree, hosted);
  const stageFour = seedCompiler.withStandardLibrary(library, tokenize, expressions, parseProgram, checkProgram);
  if (!loadCodegen) return stageFour;
  const emitModule = loadCodegen(sources.wasm, stageFour, hosted);
  return seedCompiler.withStandardLibrary(library, tokenize, expressions, parseProgram, checkProgram, emitModule);
}

if (typeof module !== 'undefined') {
  module.exports = { bootstrapLexer, bootstrapExpressionParser, bootstrapProgramParser, bootstrapCompiler };
}
