'use strict';

// JavaScriptCore embeds ECMAScript and WebAssembly without the browser's TextEncoder.
class TextEncoder {
  encode(text) {
    const encoded = encodeURIComponent(text);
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

function prepareNative(server, browser, library, compilerSources) {
  try {
    return JSON.stringify(compileNative(server, browser, library, compilerSources));
  } catch (error) {
    if (!error.diagnostic) throw error;
    return JSON.stringify({ diagnostic: error.diagnostic });
  }
}

function compileNative(server, browser, library, compilerSources) {
  const compiler = bootstrapCompiler(compilerSources, library, Flint, FlintHosted, bootstrapTypeChecker, bootstrapCodegen);
  const serverProgram = withSourceLocation(() => compiler.compileGame(server, { host: true, target: 'server' }), server);
  const image = {
    bytes: Array.from(serverProgram.bytes),
    signatures: Object.fromEntries([...serverProgram.signatures]
      .filter(([, signature]) => signature.server && signature.body)
      .map(([name, signature]) => [name, { params: signature.params, result: signature.result }])),
    arrays: Object.fromEntries(serverProgram.arrays),
    recordTypes: Object.fromEntries(serverProgram.recordTypes),
    choiceTypes: Object.fromEntries([...serverProgram.choiceTypes].map(([name, cases]) => [name, Object.fromEntries(cases)])),
    imports: serverProgram.imports,
    literals: serverProgram.literals
  };
  const browserTokens = withSourceLocation(() => compiler.tokenize(browser), server, browser, 0);
  const shared = withSourceLocation(() => compiler.browserInterface(server, browserTokens), server);
  const serverLines = shared.split(/\r\n?|\n/).length;
  const program = withSourceLocation(() => {
    const compiled = compiler.compileGame(shared + '\n' + browser, { host: true, target: 'browser' });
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
    'if', 'else', 'end', 'while', 'return', 'let', 'var', 'and', 'or', 'game', 'do', 'each_frame']);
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
    else if (token.kind === 'string') tone = 'string';
    else if (token.kind === 'name' && /^[A-Z]/.test(token.value)) tone = 'type';
    sections[line].push({ text: token.value, tone });
    offsets[line] = first + token.value.length;
  }
  lines.forEach((line, index) => gap(index, line.length));
  return JSON.stringify(sections);
}
