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

// The browser compilation unit joins two files. Report locations in the source the user edits.
function withSourceLocation(work, serverLines = null) {
  try {
    return work();
  } catch (error) {
    const match = /^Line (\d+), column (\d+): (.*)$/s.exec(error.message);
    if (!(error instanceof SyntaxError) || !match) throw error;
    const line = Number(match[1]);
    const inBrowser = serverLines !== null && line > serverLines;
    const file = inBrowser ? 'browser.fl' : 'server.fl';
    const actualLine = inBrowser ? line - serverLines : line;
    throw new SyntaxError(file + ':' + actualLine + ':' + match[2] + ': ' + match[3]);
  }
}

function prepareNative(server, browser, library, compilerSources) {
  const compiler = bootstrapCompiler(compilerSources, library, Flint, FlintHosted, bootstrapTypeChecker, bootstrapCodegen);
  const serverProgram = withSourceLocation(() => compiler.compileGame(server, { host: true, target: 'server' }));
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
  const shared = withSourceLocation(() => compiler.browserInterface(server));
  const serverLines = shared.split(/\r\n?|\n/).length;
  const program = withSourceLocation(
    () => compiler.compileGame(shared + '\n' + browser, { host: true, target: 'browser' }), serverLines
  );
  const mount = program.signatures.get('mount');
  if (!mount?.body || mount.params.length || !mount.result) throw new Error('browser.fl: define a zero-argument mount() entry point.');
  return JSON.stringify({ shared, routes: Object.keys(image.signatures), sqlite: serverProgram.sqlite, image });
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
