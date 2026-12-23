'use strict';

// The Go engine has ECMAScript and WebAssembly without the browser's TextEncoder.
class TextEncoder {
  encode(text) {
    // Half of a surrogate pair isn't a character, so it becomes the standard replacement.
    const encoded = encodeURIComponent(Array.from(text, part => part.length === 1 && part >= '\uD800' && part <= '\uDFFF' ? '\uFFFD' : part).join(''));
    const bytes = [];
    for (let i = 0; i < encoded.length; i++) {
      if (encoded[i] === '%') {
        bytes.push(parseInt(encoded.slice(i + 1, i + 3), 16));
        i += 2;
      } else bytes.push(encoded.charCodeAt(i));
    }
    return new Uint8Array(bytes);
  }
}

// Translate locations in the joined browser unit back to the source on disk.
function withSourceLocation(work, server, browser = null, serverLines = null) {
  try {
    return work();
  } catch (error) {
    if (!error.diagnostic) throw error;
    const diagnostic = error.diagnostic;
    const inBrowser = serverLines !== null && diagnostic.line > serverLines;
    const file = inBrowser ? 'browser.fl' : 'server.fl';
    const lines = (inBrowser ? browser : server).split(/\r\n?|\n/);
    let line = inBrowser ? diagnostic.line - serverLines : diagnostic.line;
    let { column, end_column } = diagnostic;
    if (line > lines.length) {
      line = lines.length;
      column = lines.at(-1).length + 1;
      end_column = column + 1;
    }
    error.diagnostic = { ...diagnostic, file, line, column, end_column };
    throw error;
  }
}

function prepareNative(server, browser, library, compilerSources, stages, memory, serverMemory) {
  try {
    return JSON.stringify(compileNative(server, browser, library, compilerSources, stages, memory, serverMemory));
  } catch (error) {
    if (!error.diagnostic) throw error;
    return JSON.stringify({ diagnostic: error.diagnostic });
  }
}

// The later stages of the compiler are written in Flint, so the compiler first compiles itself. They only
// change with Flint, so Flint ships them already built in runtime/stages.json.
function buildStages(library, compilerSources) {
  const stages = [];
  const recorder = {
    load(source, compiler, bindings) {
      const program = compiler.compileGame(source, { host: true, target: 'server' });
      const typed = ({ type, token }) => ({ type, token: token && { value: token.value } });
      const cases = found => Object.fromEntries([...found].map(([name, { type }]) => [name, { type }]));
      stages.push({
        bytes: Array.from(program.bytes),
        imports: program.imports.map(({ module, name, kind, params, result, field, caseName, cases }) =>
          ({ module, name, kind, params: params.map(typed), result, field, caseName, cases })),
        literals: program.literals,
        signatures: Object.fromEntries([...program.signatures].filter(([, { body }]) => body)
          .map(([name, { params, result }]) => [name, { params: params.map(typed), result, body: true }])),
        arrays: Object.fromEntries(program.arrays),
        recordTypes: Object.fromEntries([...program.recordTypes].map(([name, fields]) => [name, fields.map(typed)])),
        choiceTypes: Object.fromEntries([...program.choiceTypes].map(([name, found]) => [name, cases(found)]))
      });
      return FlintHosted.instantiate(program, bindings);
    }
  };
  const compiler = bootstrapCompiler(compilerSources, library, Flint, recorder, bootstrapTypeChecker, bootstrapCodegen);
  return { compiler, stages };
}

// The compiler asks for its stages in the order they were built.
function loadStages(stages, library, compilerSources) {
  const map = value => new Map(Object.entries(value));
  const remaining = stages.values();
  const shipped = {
    load(source, compiler, bindings) {
      const stage = remaining.next().value;
      return FlintHosted.instantiate({
        ...stage,
        bytes: Uint8Array.from(stage.bytes),
        signatures: map(stage.signatures),
        arrays: map(stage.arrays),
        recordTypes: map(stage.recordTypes),
        choiceTypes: new Map(Object.entries(stage.choiceTypes).map(([name, cases]) => [name, map(cases)]))
      }, bindings);
    }
  };
  return bootstrapCompiler(compilerSources, library, Flint, shipped, bootstrapTypeChecker, bootstrapCodegen);
}

// The standard section that names functions, so the engine's error says where a call stopped.
function nameSection(functions) {
  const number = value => {
    const bytes = [];
    do {
      bytes.push(value > 127 ? value & 127 | 128 : value);
      value >>>= 7;
    } while (value);
    return bytes;
  };
  const sized = bytes => [...number(bytes.length), ...bytes];
  const text = value => sized([...new TextEncoder().encode(value)]);
  const names = functions.sort(([a], [b]) => a - b).flatMap(([index, name]) => [...number(index), ...text(name)]);
  return [0, ...sized([...text('name'), 1, ...sized([...number(functions.length), ...names])])];
}

// The server and the browser exchange JSON, so each can keep its values in memory without the other.
function compileNative(server, browser, library, compilerSources, stages, memory, serverMemory = memory) {
  const compiler = stages ? loadStages(stages, library, compilerSources) : buildStages(library, compilerSources).compiler;
  const serverProgram = withSourceLocation(() => compiler.compileGame(server, { host: true, target: 'server', memory: serverMemory && { ...serverMemory, checks: true } }), server);
  const lines = server.split(/\r\n?|\n/);
  const named = [...serverProgram.signatures].filter(([, signature]) => signature.body);
  const image = {
    bytes: [...serverProgram.bytes, ...nameSection(named.map(([name, { index }]) => [index, name]))],
    // Library functions have lines in their own files, so leave those out.
    lines: Object.fromEntries(named.map(([name, { token }]) => [name, token?.line])
      .filter(([name, line]) => new RegExp('\\bfn\\s+' + name + '\\b').test(lines[line - 1] ?? ''))),
    signatures: Object.fromEntries([...serverProgram.signatures]
      .filter(([, signature]) => signature.server && signature.body)
      .map(([name, signature]) => [name, { params: signature.params, result: signature.result }])),
    arrays: Object.fromEntries(serverProgram.arrays),
    recordTypes: Object.fromEntries(serverProgram.recordTypes),
    choiceTypes: Object.fromEntries([...serverProgram.choiceTypes].map(([name, cases]) => [name, Object.fromEntries(cases)])),
    layouts: serverProgram.layouts && Object.fromEntries(serverProgram.layouts),
    // A function a together block starts early also has start and finish imports, listed on their own.
    imports: serverProgram.imports.map(({ start, finish, ...entry }) => entry),
    literals: serverProgram.literals
  };
  const browserTokens = withSourceLocation(() => compiler.tokenize(browser), server, browser, 0);
  const shared = withSourceLocation(() => compiler.browserInterface(server, browserTokens), server);
  const serverLines = shared.split(/\r\n?|\n/).length;
  const program = withSourceLocation(() => {
    const compiled = compiler.compileGame(shared + '\n' + browser, { host: true, target: 'browser', memory });
    const mount = compiled.signatures.get('mount');
    if (!mount?.body || mount.params.length || !mount.result) {
      const token = mount?.token?.line > serverLines ? mount.token : { line: serverLines + 1, column: 1 };
      Flint.diagnostic(token, 'Define a zero-argument mount() entry point.', 'Use fn mount() -> Bool { ... } in browser.fl.');
    }
    return compiled;
  }, server, browser, serverLines);
  new WebAssembly.Module(program.bytes);
  return { shared, routes: Object.keys(image.signatures), sqlite: serverProgram.sqlite, image };
}

function sourceSections(source) {
  const lines = source.split(/\r\n?|\n/);
  const sections = lines.map(() => []);
  const offsets = lines.map(() => 0);
  const keywords = new Set(['import', 'fn', 'def', 'extern', 'server', 'type', 'choice', 'match',
    'if', 'else', 'end', 'while', 'for', 'return', 'let', 'var', 'and', 'or', 'not', 'break', 'continue', 'together', 'game', 'do', 'each_frame']);
  function gap(line, end) {
    const text = lines[line].slice(offsets[line], end);
    const comment = text.search(/#|\/\//);
    if (comment < 0) sections[line].push({ text });
    else {
      sections[line].push({ text: text.slice(0, comment) });
      sections[line].push({ text: text.slice(comment), tone: 'comment' });
    }
  }
  for (const token of Flint.tokenize(source)) {
    if (token.value === undefined) continue;
    const line = token.line - 1;
    const first = token.column - 1;
    gap(line, first);
    let tone = '';
    if (keywords.has(token.kind)) tone = 'keyword';
    else if (token.kind === '?') tone = 'keyword';
    else if (token.kind === 'number' || token.kind === 'true' || token.kind === 'false') tone = 'value';
    else if (token.kind === 'string' || token.kind.startsWith('text_')) tone = 'string';
    else if (token.kind === 'name' && /^[A-Z]/.test(token.value)) tone = 'type';
    sections[line].push({ text: token.value, tone });
    offsets[line] = first + token.value.length;
  }
  lines.forEach((line, index) => gap(index, line.length));
  return JSON.stringify(sections);
}
