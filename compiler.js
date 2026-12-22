'use strict';

const Flint = (() => {
  const types = { Int: 0x7f, Float: 0x7c, Bool: 0x7f };
  const own = (object, key) => Object.hasOwn(object, key);
  const keywords = new Set(['import', 'fn', 'def', 'if', 'else', 'end', 'true', 'false', 'type', 'game', 'each_frame', 'do', 'extern', 'server', 'while', 'for', 'and', 'or', 'choice', 'match', 'return', 'let', 'var']);
  const operators = new Map([
    ['or', [1]], ['and', [2]],
    ['==', [3, 0x46, 0x61]], ['!=', [3, 0x47, 0x62]],
    ['<', [4, 0x48, 0x63]], ['>', [4, 0x4a, 0x64]],
    ['<=', [4, 0x4c, 0x65]], ['>=', [4, 0x4e, 0x66]],
    ['+', [5, 0x6a, 0xa0]], ['-', [5, 0x6b, 0xa1]],
    ['*', [6, 0x6c, 0xa2]], ['/', [6, 0x6d, 0xa3]]
  ]);
  function fail(token, message, hint = '') {
    const { line, column, value } = token;
    const error = new SyntaxError('Line ' + line + ', column ' + column + ': ' + message);
    error.diagnostic = { line, column, end_column: column + Math.max(1, value?.length ?? 0),
      severity: 'error', message, hint };
    throw error;
  }
  function lex(source) {
    const tokens = [];
    const lines = source.split(/\r\n?|\n/);
    const pattern = /"(?:[^"\\\x00-\x1f]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*"|[ \t]+|#[^\n]*|\/\/[^\n]*|\d+(?:\.\d+)?|[a-zA-Z_][a-zA-Z_0-9]*|->|==|!=|<=|>=|[{}():,+*/=<>?.\[\]|-]/y;
    for (const [index, line] of lines.entries()) {
      for (let offset = 0; offset < line.length;) {
        pattern.lastIndex = offset;
        const token = { line: index + 1, column: offset + 1 };
        const match = pattern.exec(line);
        if (!match) fail(token, 'Unexpected character ' + JSON.stringify(line[offset]) + '.');
        const value = match[0];
        offset = pattern.lastIndex;
        if (/^[ \t#]/.test(value) || value.startsWith('//')) continue;
        const kind = value.startsWith('"') ? 'string' : /^\d/.test(value) ? 'number' :
          /^[a-zA-Z_]/.test(value) && !keywords.has(value) ? 'name' : value;
        tokens.push({ ...token, kind, value });
      }
      tokens.push({ kind: 'newline', line: index + 1, column: line.length + 1 });
    }
    tokens.push({ kind: 'eof', line: lines.length + 1, column: 1 });
    return tokens;
  }

  function parse(tokens, makeExpressionParser) {
    let index = 0;
    const peek = () => tokens[index];
    const at = kind => peek().kind === kind;
    const take = () => tokens[index++];
    function need(kind, description = kind) {
      if (!at(kind)) fail(peek(), 'Expected ' + description + '.');
      return take();
    }
    function lines() { while (at('newline')) take(); }
    function list(close, item, multiline = false) {
      const items = [];
      if (multiline) lines();
      if (!at(close)) {
        items.push(item());
        if (multiline) lines();
        while (at(',')) {
          take();
          if (multiline) lines();
          items.push(item());
          if (multiline) lines();
        }
      }
      need(close);
      return items;
    }
    function type() {
      const token = need('name', 'a type');
      if (token.value !== 'Array') return token.value;
      need('[');
      const element = type();
      need(']');
      return 'Array[' + element + ']';
    }
    function listDeclaration(lifetime, token) {
      need('=');
      if (lifetime === 'game') need('game');
      if (need('name', 'List').value !== 'List') fail(token, 'Expected List[Type](capacity).');
      need('[');
      const item = need('name', 'a record type');
      need(']');
      need('(');
      const capacity = need('number', 'a positive integer capacity');
      need(')');
      return { kind: 'list', lifetime, token, item, capacity };
    }
    const parseFlintExpression = makeExpressionParser?.(tokens, {
      parseNameOrIf(cursor) {
        index = cursor;
        const token = take();
        return { node: nameOrIf(token), next: index };
      },
      expectToken(cursor, kind) {
        const token = tokens[cursor];
        if (token.kind !== kind) fail(token, 'Expected ' + kind + '.');
        return cursor + 1;
      }
    });

    function expression(level = 1) {
      if (parseFlintExpression) {
        const result = parseFlintExpression(index, level);
        index = result.next;
        return result.node;
      }
      let left = seedPrefix();
      while (at('?')) left = { kind: 'propagate', token: take(), value: left };
      while ((operators.get(peek().kind)?.[0] ?? 0) >= level) {
        const op = take();
        left = { kind: 'binary', token: op, left, right: expression(operators.get(op.kind)[0] + 1) };
      }
      return left;
    }

    function seedPrefix() {
      const token = take();
      switch (token.kind) {
        case 'string': return { kind: 'string', token };
        case 'number': case 'true': case 'false': return { kind: 'literal', token };
        case '-': return { kind: 'negate', token, value: expression(7) };
        case '(': {
          const inner = expression();
          need(')');
          return inner;
        }
        default: return nameOrIf(token);
      }
    }

    function nameOrIf(token) {
      if (token.kind === 'if') return conditional(token);
      if (token.kind === 'match') return matchExpression(token);
      if (token.kind !== 'name') fail(token, 'Expected an expression.');
      if (at('(')) {
        take();
        return { kind: 'call', token, args: list(')', expressionItem, true) };
      }
      if (at('.')) {
        take();
        const member = need('name', 'a field or list operation');
        if (member.value === 'push' && at('(')) {
          take();
          return { kind: 'push', token, args: list(')', expressionItem, true) };
        }
        return { kind: 'field', token, member };
      }
      return { kind: 'read', token };
    }
    const expressionItem = () => expression();
    function bracedBlock() {
      const opening = need('{', 'an opening brace');
      const body = block('}');
      const end = need('}', 'a closing brace');
      return { opening, body, end };
    }

    function conditional(token, requireBraces = false) {
      const condition = expression();
      let yes, no = null;
      if (requireBraces || at('{')) {
        yes = bracedBlock().body;
        const afterBranch = index;
        lines();
        if (at('else')) {
          take();
          no = at('if') ? [conditional(take(), true)] : bracedBlock().body;
        } else index = afterBranch;
      } else {
        need('newline', 'a line break after the condition');
        yes = block('end', true);
        if (at('else')) {
          take();
          need('newline', 'a line break after else');
          no = block('end');
        }
        need('end');
      }
      return { kind: 'if', token, condition, yes, no };
    }

    function matchExpression(token) {
      const value = expression();
      need('{', 'an opening brace after the matched value');
      lines();
      const cases = [];
      while (!at('}')) {
        const tag = need('name', 'a case name');
        need('(');
        const binding = need('name', 'a case variable');
        need(')');
        cases.push({ tag, binding, body: bracedBlock().body });
        lines();
      }
      need('}');
      return { kind: 'match', token, value, cases };
    }

    function iteration() {
      const braced = at('{');
      need(braced ? '{' : 'do');
      need('|');
      const item = need('name', 'a loop variable');
      need('|');
      if (!braced) need('newline', 'a line break');
      const close = braced ? '}' : 'end';
      const body = block(close);
      need(close);
      return { item, body };
    }

    function block(close, allowElse = false) {
      const body = [];
      lines();
      while (!at(close) && !(allowElse && at('else')) && !at('eof')) {
        if (at('return')) {
          const token = take();
          body.push({ kind: 'return', token, value: expression() });
        } else if (at('while')) {
          const token = take();
          const condition = expression();
          let statements;
          if (at('{')) statements = bracedBlock().body;
          else {
            need('newline', 'a line break after the condition');
            statements = block('end');
            need('end');
          }
          body.push({ kind: 'while', token, condition, body: statements });
        } else if (at('let') || at('var')) {
          const kind = take().kind;
          const token = need('name', 'a local name');
          if (at('=') && tokens[index + 1].value === 'List' && tokens[index + 2].kind === '[') {
            if (kind !== 'let') fail(token, 'Declare a frame list with let.');
            body.push(listDeclaration('frame', token));
          } else {
            need('=');
            body.push({ kind, token, value: expression() });
          }
        } else if (at('name') && tokens[index + 1].kind === '.' && tokens[index + 2].value === 'each' &&
                   ['do', '{'].includes(tokens[index + 3].kind)) {
          const token = take();
          take(); take();
          body.push({ kind: 'each', token, ...iteration() });
        } else if (at('name') && tokens[index + 1].kind === '.' && tokens[index + 3]?.kind === '=') {
          const token = take();
          take();
          const member = need('name', 'a field name');
          need('=');
          body.push({ kind: 'write', token, member, value: expression() });
        } else if (at('name') && tokens[index + 1].kind === '=') {
          const token = take();
          take();
          body.push({ kind: 'assign', token, value: expression() });
        } else body.push(expression());
        if (close === '}' && at('}')) break;
        need('newline', 'a line break');
        lines();
      }
      return body;
    }
    const functions = [], records = [], choices = [], lists = [], libraryImports = [];
    lines();
    while (!at('eof')) {
      if (at('import')) {
        const token = take();
        if (need('name', 'std').value !== 'std') fail(token, 'Imports must start with std.');
        need('.');
        const module = need('name', 'a standard library module').value;
        let record = null;
        if (at('[')) {
          take();
          record = need('name', 'a record type');
          need(']');
        }
        libraryImports.push({ token, module, record });
      } else if (at('type') || at('choice')) {
        const choice = take().kind === 'choice';
        const token = need('name', choice ? 'a choice name' : 'a record name');
        const braced = choice || at('{');
        if (braced) need('{', 'an opening brace');
        else need('newline', 'a line break');
        const close = braced ? '}' : 'end';
        lines();
        const fields = [];
        while (!at(close)) {
          const field = need('name', 'a field name or ' + close);
          need(':');
          fields.push({ token: field, type: type() });
          if (braced && at(close)) break;
          need('newline', 'a line break');
          lines();
        }
        need(close);
        if (choice) choices.push({ token, fields });
        else records.push({ token, fields });
      } else if (at('each_frame')) {
        const token = take();
        const { item, body } = iteration();
        functions.push({ token: { ...token, value: 'frame' }, params: [{ token: item, type: 'Float' }], body });
      } else if (at('name') && tokens[index + 1].kind === '=' && tokens[index + 2].kind === 'game') {
        lists.push(listDeclaration('game', take()));
      } else {
        const server = at('server') ? take() : null;
        const external = at('extern');
        if (external) take();
        const braced = at('fn');
        need(braced ? 'fn' : 'def', 'fn, def, type, a game list, or each_frame');
        const token = need('name', 'a function name');
        need('(');
        const params = list(')', () => {
          const name = need('name', 'a parameter name');
          need(':');
          return { token: name, type: type() };
        });
        need('->');
        const result = type();
        if (external) functions.push({ token, params, result, external, server });
        else if (braced) functions.push({ token, params, result, server, ...bracedBlock() });
        else {
          need('newline', 'a line break');
          const body = block('end');
          const end = need('end');
          functions.push({ token, params, result, body, server, end });
        }
      }
      need('newline', 'a line break');
      lines();
    }
    return { functions, records, choices, lists, libraryImports };
  }

  function leb(value, signed = false) {
    const bytes = [];
    do {
      const byte = value & 127;
      value = signed ? value >> 7 : value >>> 7;
      const done = signed ? (value === 0 && !(byte & 64)) || (value === -1 && (byte & 64)) : value === 0;
      bytes.push(byte | (done ? 0 : 128));
      if (done) return bytes;
    } while (true);
  }
  const vector = items => [...leb(items.length), ...items.flat()];
  const sized = bytes => [...leb(bytes.length), ...bytes];
  const section = (id, bytes) => [id, ...sized(bytes)];
  const int = n => [0x41, ...leb(n, true)];
  function float(n) {
    const buffer = new ArrayBuffer(8);
    new DataView(buffer).setFloat64(0, n, true);
    return [0x44, ...new Uint8Array(buffer)];
  }

  function emitFunction(fn, signatures, gameLists, frameLists, hosted, valueType, checkedTypes) {
    const locals = [];
    const scope = new Map();
    const visibleLists = new Map(gameLists);
    const get = index => [0x20, ...leb(index)];
    const set = index => [0x21, ...leb(index)];
    const count = list => [...int(list.offset), 0x28, 2, 0];
    const countStore = (list, value) => [...int(list.offset), ...value, 0x36, 2, 0];
    const address = (field, index) => [...int(field.offset), ...get(index), ...int(4), 0x6c, 0x6a];
    function temporary(type = 'Int') {
      const index = fn.params.length + locals.length;
      locals.push([1, valueType(type)]);
      return index;
    }
    function getList(token, env) {
      if (env.has(token.value) || !visibleLists.has(token.value)) fail(token, 'Unknown list ' + token.value + '.');
      return visibleLists.get(token.value);
    }
    function fieldOf(node, env) {
      const item = env.get(node.token.value);
      if (!item?.list) fail(node.token, 'Fields can only be accessed through an each item.');
      const field = item.list.fields.get(node.member.value);
      if (!field) fail(node.member, 'Unknown field ' + node.member.value + '.');
      return { item, field };
    }
    function storeField(field, index, value) {
      const target = address(field, index);
      return field.type === 'Float'
        ? [...target, ...value, 0xb6, 0x38, 2, 0]
        : [...target, ...value, 0x36, 2, 0];
    }
    const activeLoops = new Set();
    function bind(env, token, type, index, mutable = false) {
      if (env.has(token.value) || visibleLists.has(token.value)) fail(token, 'Duplicate name ' + token.value + '.');
      env.set(token.value, { index, type, mutable });
    }
    fn.params.forEach((param, i) => bind(scope, param.token, param.type, i));
    function expect(actual, expected, token) {
      if (actual !== expected) fail(token, 'Expected ' + expected + ', got ' + actual + '.');
    }
    function block(nodes, env, wantValue, token) {
      if (wantValue && !nodes.length) fail(token, 'Add a final expression to return a value.');
      const code = [];
      let type;
      nodes.forEach((node, i) => {
        if (type === '!return') fail(node.token, 'Statement is unreachable after a return.');
        const value = emit(node, env, wantValue && i === nodes.length - 1);
        for (const byte of value.code) code.push(byte);
        type = value.type;
      });
      return { code, type };
    }
    function emit(node, env, wantValue = true) {
      const value = emitChecked(node, env, wantValue);
      if (checkedTypes?.has(node) && checkedTypes.get(node) !== (value.type ?? '')) {
        throw new Error('Flint type checker and emitter disagree at line ' + node.token.line + '.');
      }
      return value;
    }
    function emitChecked(node, env, wantValue) {
      const { token } = node;
      const name = token.value;
      let type, code;
      switch (node.kind) {
        case 'propagate': {
          const operand = emit(node.value, env);
          const source = hosted?.choices.get(operand.type);
          if (!source || source.arms.size !== 2) fail(token, '? needs a choice with a success case and one error case.');
          const output = hosted.choices.get(fn.result);
          if (!output) fail(token, '? needs a function that returns a choice.');
          const [success, error] = [...source.arms.values()];
          const compatible = [...output.arms].slice(1).filter(([, variant]) => variant.get.result === error.get.result);
          if (!compatible.length) fail(token, 'Cannot propagate ' + error.get.result + ' into ' + fn.result + '.');
          if (compatible.length > 1) fail(token, '? has more than one matching error case in ' + fn.result + '.');
          const slot = temporary();
          const constructor = signatures.get(compatible[0][0]);
          type = success.get.result;
          code = [...operand.code, ...set(slot), ...get(slot), 0x10, ...leb(source.tag.index), 0x45,
            0x04, valueType(type), ...get(slot), 0x10, ...leb(success.get.index), 0x05,
            ...get(slot), 0x10, ...leb(error.get.index), 0x10, ...leb(constructor.index), 0x0f, 0x0b];
          break;
        }
        case 'return': {
          if (!fn.result) fail(token, 'Return needs a function with a result type.');
          const value = emit(node.value, env);
          if (value.type !== '!return') expect(value.type, fn.result, node.value.token);
          return { type: '!return', code: [...value.code, 0x0f] };
        }
        case 'string': {
          if (!hosted) fail(token, 'String literals need the hosted Flint runtime.');
          const value = JSON.parse(name);
          let index = hosted.literals.indexOf(value);
          if (index < 0) index = hosted.literals.push(value) - 1;
          type = 'String';
          code = [...int(index), 0x10, ...leb(hosted.literal.index)];
          break;
        }
        case 'literal': {
          if (token.kind !== 'number') {
            type = 'Bool'; code = int(name === 'true' ? 1 : 0);
          } else {
            const value = Number(name);
            type = name.includes('.') ? 'Float' : 'Int';
            if (!Number.isFinite(value) || (type === 'Int' && value > 2147483647)) {
              fail(token, 'Number is outside the range of ' + type + '.');
            }
            code = type === 'Int' ? int(value) : float(value);
          }
          break;
        }
        case 'read': {
          const local = env.get(name);
          if (!local) fail(token, 'Unknown variable ' + name + '.');
          if (local.list) fail(token, 'Copy a scalar field instead of a list item.');
          type = local.type; code = [0x20, ...leb(local.index)];
          break;
        }
        case 'list': {
          const list = frameLists.get(node);
          if (!list || wantValue) fail(token, 'Declare a frame list directly inside each_frame.');
          if (env.has(name) || visibleLists.has(name)) fail(token, 'Duplicate name ' + name + '.');
          visibleLists.set(name, list);
          return { code: countStore(list, int(0)) };
        }
        case 'each': {
          if (wantValue) fail(token, 'An each loop does not return a value.');
          const list = getList(token, env);
          const index = temporary();
          const inner = new Map(env);
          bind(inner, node.item, null, index);
          inner.get(node.item.value).list = list;
          const alreadyActive = activeLoops.has(list);
          activeLoops.add(list);
          const body = block(node.body, inner, false, token);
          if (!alreadyActive) activeLoops.delete(list);
          return { code: [
            ...int(0), ...set(index), 0x02, 0x40, 0x03, 0x40,
            ...get(index), ...count(list), 0x4e, 0x0d, 1,
            ...body.code, ...get(index), ...int(1), 0x6a, ...set(index),
            0x0c, 0, 0x0b, 0x0b
          ] };
        }
        case 'field': {
          const local = env.get(name);
          const record = hosted?.records.get(local?.type);
          if (record) {
            const field = record.get(node.member.value);
            if (!field) fail(node.member, 'Unknown field ' + node.member.value + '.');
            type = field.result;
            code = [...get(local.index), 0x10, ...leb(field.index)];
            break;
          }
          const { item, field } = fieldOf(node, env);
          type = field.type;
          code = [...address(field, item.index), ...(type === 'Float' ? [0x2a, 2, 0, 0xbb] : [0x28, 2, 0])];
          break;
        }
        case 'write': {
          if (wantValue) fail(token, 'Add a final expression after the field assignment.');
          const { item, field } = fieldOf(node, env);
          const value = emit(node.value, env);
          expect(value.type, field.type, node.member);
          return { code: storeField(field, item.index, value.code) };
        }
        case 'push': {
          const list = getList(token, env);
          if (fn.token.kind !== 'each_frame' && (fn.token.value !== 'init' || list.lifetime !== 'game')) {
            fail(token, 'Use push in init or each_frame.');
          }
          if (activeLoops.has(list)) fail(token, 'Cannot push to a list while iterating it.');
          const fields = Array.from(list.fields.values());
          if (node.args.length !== fields.length) fail(token, 'Pass one value for each record field.');
          const index = temporary();
          activeLoops.add(list);
          const stores = node.args.flatMap((arg, i) => {
            const value = emit(arg, env);
            expect(value.type, fields[i].type, arg.token);
            return storeField(fields[i], index, value.code);
          });
          activeLoops.delete(list);
          type = 'Bool';
          code = [...count(list), ...set(index), ...get(index), ...int(list.capacity), 0x48,
            0x04, types.Bool, ...stores, ...countStore(list, [...get(index), ...int(1), 0x6a]),
            ...int(1), 0x05, ...int(0), 0x0b];
          break;
        }
        case 'let':
        case 'var':
        case 'assign': {
          const localBefore = env.get(name);
          if (node.kind === 'assign') {
            if (!localBefore && !visibleLists.has(name)) fail(token, 'Unknown variable ' + name + '. Declare it with let or var.');
            if (!localBefore?.mutable) fail(token, 'Cannot assign to immutable binding ' + name + '.');
          } else if (localBefore || visibleLists.has(name)) {
            fail(token, 'Duplicate name ' + name + '.');
          }
          const value = emit(node.value, env);
          if (value.type === '!return') return value;
          if (node.kind !== 'assign') {
            bind(env, token, value.type, fn.params.length + locals.length, node.kind === 'var');
            locals.push([1, valueType(value.type)]);
          }
          const local = env.get(name);
          expect(value.type, local.type, token);
          return { type: local.type, code: [...value.code, wantValue ? 0x22 : 0x21, ...leb(local.index)] };
        }
        case 'negate': {
          if (node.value.kind === 'literal' && node.value.token.value === '2147483648') {
            type = 'Int'; code = int(-2147483648);
            break;
          }
          const value = emit(node.value, env);
          type = value.type;
          if (type !== 'Int' && type !== 'Float') fail(token, 'Negation needs a number.');
          code = type === 'Int' ? [...int(0), ...value.code, 0x6b] : [...value.code, 0x9a];
          break;
        }
        case 'while': {
          if (wantValue) fail(token, 'A while loop does not return a value.');
          const condition = emit(node.condition, env);
          expect(condition.type, 'Bool', node.condition.token);
          const body = block(node.body, new Map(env), false, token);
          return { code: [0x02, 0x40, 0x03, 0x40, ...condition.code, 0x45, 0x0d, 1,
            ...body.code, 0x0c, 0, 0x0b, 0x0b] };
        }
        case 'binary': {
          const a = emit(node.left, env), b = emit(node.right, env);
          if (name === 'and' || name === 'or') {
            expect(a.type, 'Bool', node.left.token);
            expect(b.type, 'Bool', node.right.token);
            const yes = name === 'and' ? b.code : int(1);
            const no = name === 'and' ? int(0) : b.code;
            type = 'Bool';
            code = [...a.code, 0x04, types.Bool, ...yes, 0x05, ...no, 0x0b];
            break;
          }
          expect(b.type, a.type, token);
          const [level, integer, decimal] = operators.get(name);
          if (a.type === 'String' && name === '+') {
            type = 'String';
            code = [...a.code, ...b.code, 0x10, ...leb(hosted.concat.index)];
            break;
          }
          if (a.type === 'String' && level === 3) {
            type = 'Bool';
            code = [...a.code, ...b.code, integer];
            break;
          }
          if (a.type !== 'Int' && a.type !== 'Float' && a.type !== 'Bool') fail(token, 'This operator needs numeric operands or matching scalars for equality.');
          if (a.type === 'Bool' && level !== 3) fail(token, 'Only equality operators accept Bool.');
          type = level <= 4 ? 'Bool' : a.type;
          code = [...a.code, ...b.code, a.type === 'Float' ? decimal : integer];
          break;
        }
        case 'call': {
          if (hosted && (name === 'array_count' || name === 'array_at')) {
            const indexed = name === 'array_at';
            if (node.args.length !== (indexed ? 2 : 1)) fail(token, 'Wrong argument count for ' + name + '.');
            const array = emit(node.args[0], env);
            const imports = hosted.arrays.get(array.type);
            if (!imports) fail(token, 'Expected an Array as the first argument.');
            const operation = indexed ? imports.at : imports.count;
            code = [...array.code];
            if (indexed) {
              const index = emit(node.args[1], env);
              expect(index.type, 'Int', node.args[1].token);
              code.push(...index.code);
            }
            code.push(0x10, ...leb(operation.index));
            type = operation.result;
            break;
          }
          const target = signatures.get(name);
          if (target && (target.token?.kind === 'each_frame' || target.token?.value === 'init') && gameLists.size + frameLists.size > 0) {
            fail(token, 'The host calls init and frame.');
          }
          if (!target) fail(token, 'Unknown function ' + name + '.');
          if (node.args.length !== target.params.length) {
            const fields = target.kind === 'new'
              ? ' (' + target.params.map(param => param.token.value + ': ' + param.type).join(', ') + ')'
              : '';
            fail(token, 'Expected ' + target.params.length + ' arguments for ' + name + fields +
              ', got ' + node.args.length + '.');
          }
          code = node.args.flatMap((arg, i) => {
            const value = emit(arg, env);
            expect(value.type, target.params[i].type, arg.token);
            return value.code;
          });
          code.push(0x10, ...leb(target.index));
          type = target.result;
          break;
        }
        case 'match': {
          const subject = emit(node.value, env);
          const choice = hosted?.choices.get(subject.type);
          if (!choice) fail(token, 'Match needs a choice value.');
          const index = temporary();
          const covered = new Set();
          const arms = node.cases.map(arm => {
            const name = arm.tag.value;
            const variant = choice.arms.get(name);
            if (!variant) fail(arm.tag, 'Unknown case ' + name + ' for ' + subject.type + '.');
            if (covered.has(name)) fail(arm.tag, 'Duplicate case ' + name + '.');
            covered.add(name);
            const inner = new Map(env);
            const payload = temporary(variant.get.result);
            bind(inner, arm.binding, variant.get.result, payload);
            const branch = block(arm.body, inner, wantValue, arm.tag);
            return {
              tag: arm.tag, type: branch.type, ordinal: variant.ordinal,
              code: [...get(index), 0x10, ...leb(variant.get.index), ...set(payload), ...branch.code]
            };
          });
          const missing = [...choice.arms.keys()].filter(name => !covered.has(name));
          if (missing.length) fail(token, 'Missing cases for ' + subject.type + ': ' + missing.join(', ') + '.');
          const continuing = arms.filter(arm => arm.type !== '!return');
          const type = continuing.length ? continuing[0].type : '!return';
          const resultBlock = wantValue && type !== '!return' ? valueType(type) : 0x40;
          if (wantValue) for (const arm of continuing) expect(arm.type, type, arm.tag);
          const code = [...subject.code, ...set(index)];
          for (const [position, arm] of arms.entries()) {
            if (position < arms.length - 1) {
              code.push(...get(index), 0x10, ...leb(choice.tag.index), ...int(arm.ordinal), 0x46,
                0x04, resultBlock, ...arm.code, 0x05);
            } else code.push(...arm.code);
          }
          for (let i = 1; i < arms.length; i++) code.push(0x0b);
          if (type === '!return') code.push(0x00);
          return { type, code };
        }
        case 'if': {
          const condition = emit(node.condition, env);
          expect(condition.type, 'Bool', node.condition.token);
          if (wantValue && !node.no) fail(token, 'Add an else branch when if returns a value.');
          const yes = block(node.yes, new Map(env), wantValue, token);
          const no = node.no && block(node.no, new Map(env), wantValue, token);
          if (wantValue && yes.type !== '!return' && no.type !== '!return') expect(no.type, yes.type, token);
          const type = yes.type === '!return' ? no?.type : yes.type;
          const resultBlock = wantValue && type !== '!return' ? valueType(type) : 0x40;
          code = [...condition.code, 0x04, resultBlock, ...yes.code,
            ...(no ? [0x05, ...no.code] : []), 0x0b];
          if (type === '!return') code.push(0x00);
          return { type, code };
        }
      }
      if (!wantValue) code.push(0x1a);
      return { type, code };
    }
    const value = block(fn.body, scope, Boolean(fn.result), fn.token);
    if (fn.result) {
      if (value.type !== '!return') expect(value.type, fn.result, fn.body.at(-1).token);
    } else for (const node of fn.body) {
      const list = frameLists.get(node);
      if (list) value.code.push(...countStore(list, int(0)));
    }
    return sized([...vector(locals), ...value.code, 0x0b]);
  }

  function compileGame(source, { host = false, target = 'server', memory = false, wraps = false, library = {}, tokenize = lex, makeExpressionParser, parseProgram, checkProgram, emitModule } = {}) {
    const parseSource = text => {
      const tokens = tokenize(text);
      return parseProgram ? parseProgram(tokens) : parse(tokens, makeExpressionParser);
    };
    const { functions: declarations, records, choices, lists, libraryImports } = parseSource(source);
    const seen = new Set();
    let formBinding;
    for (const { token, module, record } of libraryImports) {
      if (!host) fail(token, 'Standard library imports need the hosted Flint runtime.');
      // std.json names its functions after the record, so an app can import it for several.
      const imported = module === 'json' && record ? module + '[' + record.value + ']' : module;
      if (seen.has(imported)) fail(token, 'Duplicate import std.' + imported + '.');
      seen.add(imported);
      if (!['browser', 'storage', 'sqlite', 'form', 'collection', 'http', 'json', 'time'].includes(module)) fail(token, 'Unknown module std.' + module + '.');
      if (module === 'browser' && (record || target !== 'browser')) {
        fail(token, 'Use import std.browser without a type in browser code.');
      }
      if (serverModules.has(module) && target === 'browser') fail(token, 'std.' + module + ' can only be imported on the server.');
      if ((module === 'http' || module === 'time') && record) fail(token, 'Use import std.' + module + ' without a type.');
      if (module === 'storage' || module === 'sqlite' || module === 'json') {
        if (!record || !records.some(entry => entry.token.value === record.value)) {
          fail(token, 'Use import std.' + module + '[Record] with a declared record type.');
        }
      }
      if (module === 'collection') {
        if (target !== 'browser') fail(token, 'Use import std.collection[Record] in browser code.');
        const model = records.find(entry => entry.token.value === record?.value);
        if (!model) fail(token, 'Use import std.collection[Record] with a declared record type.');
        const draft = libraryImports.find(entry => entry.module === 'form')?.record?.value;
        if (!draft || !libraryImports.some(entry => entry.module === 'browser')) {
          fail(token, 'Import std.browser and bind the editable draft with std.form.');
        }
        const id = model.fields.find(field => field.token.value === 'id');
        const editable = model.fields.find(field => field.token.value === 'draft');
        if (id?.type !== 'String' || editable?.type !== draft) {
          fail(token, 'A collection record needs id: String and draft: ' + draft + '.');
        }
      }
      if (module === 'form') {
        if (target !== 'browser') fail(token, 'Use import std.form[Record] in browser code.');
        const model = records.find(entry => entry.token.value === record?.value);
        if (!model) fail(token, 'Use import std.form[Record] with a declared record type.');
        for (const field of model.fields) {
          if (field.type === 'Bool?') {
            fail(field.token, 'A bound form field can\'t be Bool?.', 'A checkbox is on or off. Use Bool, or a choice with three cases outside the form.');
          }
          const type = field.type.replace(/\?$/, '');
          if (!own(types, type) && type !== 'String') {
            fail(field.token, 'A bound form field needs type String, Int, Float, or Bool.');
          }
        }
        const labels = model.token.value + 'Labels';
        formBinding = { token, record: model.token.value, labels };
        records.push({
          token: { ...token, value: labels },
          fields: model.fields.map(field => ({ token: field.token, type: 'String' }))
        });
      }
      const text = library[module];
      if (typeof text !== 'string') fail(token, 'Standard library module std.' + module + ' is unavailable.');
      const added = parseSource(text);
      // Problems in what a library adds point at the line that imports it.
      const here = node => ({ ...node, token: { ...token, value: node.token.value } });
      for (const entry of added.records) records.push({ ...here(entry), fields: entry.fields.map(here) });
      for (const entry of added.choices) choices.push({ ...here(entry), fields: entry.fields.map(here) });
      const specialize = type => {
        if (!record) return type;
        if (module === 'form' && type === 'Labels') return formBinding.labels;
        return type.replace(/\bRecord\b/, record.value);
      };
      const prefix = module === 'json' ? record.value.replace(/([a-z0-9])([A-Z])/g, '$1_$2').replace(/([A-Z])([A-Z][a-z])/g, '$1_$2').toLowerCase() : '';
      for (const fn of added.functions) {
        const name = fn.token.value;
        declarations.push({
          ...fn,
          token: { ...token, value: prefix ? name.replace('record', prefix) : name },
          operation: prefix ? name : undefined,
          // These spend their time waiting, so a together block starts them all before waiting for any.
          waits: name === 'wait_ms' || name.startsWith('http_'),
          params: fn.params.map(param => ({ ...param, type: specialize(param.type) })),
          result: specialize(fn.result)
        });
      }
    }
    const functions = declarations.filter(fn => !fn.external && !(fn.server && target === 'browser'));
    const recordTypes = new Map(), gameLists = new Map(), frameLists = new Map();
    let offset = 0;
    // In memory, address 0 is the empty list. Its 8 bytes stay zero, so reading its length needs no check.
    const reserved = host && memory ? 8 : 0;
    for (const record of records) {
      const name = record.token.value;
      if (recordTypes.has(name) || own(types, name) || name === 'String' || !record.fields.length) {
        fail(record.token, 'Use a unique record name and add at least one field.');
      }
      const fieldNames = new Set();
      for (const field of record.fields) {
        if (fieldNames.has(field.token.value)) fail(field.token, 'Duplicate field.');
        fieldNames.add(field.token.value);
      }
      recordTypes.set(name, record.fields);
    }
    const choiceTypes = new Map();
    for (const { token, fields } of choices) {
      const name = token.value;
      if (!host) fail(token, 'Choices need the hosted Flint runtime.');
      if (recordTypes.has(name) || choiceTypes.has(name) || own(types, name) || name === 'String' || fields.length < 2) {
        fail(token, 'Use a unique choice name and declare at least two cases.');
      }
      const variants = new Map();
      for (const field of fields) {
        const tag = field.token.value;
        if (variants.has(tag)) fail(field.token, 'Duplicate case ' + tag + '.');
        variants.set(tag, field);
      }
      choiceTypes.set(name, variants);
    }
    const valueType = type => own(types, type) ? types[type] : 0x7f;
    const arrays = new Map();
    function noteArrays(type) {
      if (type.endsWith('?')) return noteArrays(type.slice(0, -1));
      if (!type.startsWith('Array[')) return;
      const element = type.slice(6, -1);
      noteArrays(element);
      arrays.set(type, element);
    }
    function checkType(type, token) {
      if (host && checkProgram && type.endsWith('?')) return checkType(type.slice(0, -1), token);
      if (host && type.startsWith('Array[')) {
        checkType(type.slice(6, -1), token);
        noteArrays(type);
        return;
      }
      if (!checkProgram && !own(types, type) && !(host && (type === 'String' || recordTypes.has(type) || choiceTypes.has(type)))) {
        fail(token, 'Unknown or unavailable type ' + type + '.');
      }
    }
    for (const fields of recordTypes.values()) {
      for (const field of fields) checkType(field.type, field.token);
    }
    for (const variants of choiceTypes.values()) {
      for (const field of variants.values()) checkType(field.type, field.token);
    }
    for (const fn of declarations) {
      for (const param of fn.params) checkType(param.type, param.token);
      if (fn.result) checkType(fn.result, fn.token);
      if ((fn.external || fn.server) && !host) fail(fn.token, 'External and server functions need the hosted Flint runtime.');
    }
    function allocate(node) {
      const fields = recordTypes.get(node.item.value);
      if (!fields) fail(node.item, 'Unknown record type.');
      if (fields.some(field => !own(types, field.type))) fail(node.item, 'Lists only store Int, Float and Bool fields.');
      const capacity = Number(node.capacity.value);
      offset ||= reserved;
      if (!/^\d+$/.test(node.capacity.value) || capacity < 1 ||
          offset + 4 + 4 * capacity * fields.length > 16 * 1024 * 1024 + reserved) {
        fail(node.capacity, 'Use a positive integer capacity within the 16 MiB storage limit.');
      }
      const layout = { offset, capacity, fields: new Map(), lifetime: node.lifetime };
      offset += 4;
      for (const field of fields) {
        layout.fields.set(field.token.value, { type: field.type, offset });
        offset += 4 * capacity;
      }
      return layout;
    }
    for (const node of lists) {
      if (gameLists.has(node.token.value)) fail(node.token, 'Duplicate game list.');
      gameLists.set(node.token.value, allocate(node));
    }
    for (const fn of functions) {
      if (fn.token.kind !== 'each_frame') continue;
      for (const node of fn.body) {
        if (node.kind === 'list') frameLists.set(node, allocate(node));
      }
    }
    const signatures = new Map();
    const imports = [];
    // With the memory option, records, choices, and lists live in WebAssembly memory. Builtins are functions the
    // backend writes into the module, and layouts tell the hosts where each field is.
    if (memory && !emitModule) throw new Error('Values in memory need the Flint WebAssembly backend.');
    const builtins = [];
    const layouts = host && memory ? new Map() : null;
    // Tests pass memory: { start } to begin near the end of a page, so growth happens at awkward moments.
    const heap = layouts && { literals: Math.ceil(Math.max(offset, 8) / 8) * 8 + 16, start: Math.ceil(Math.max(offset, memory.start ?? 8) / 8) * 8 + 16, pages: Math.ceil(offset / 65536) + 4096 };
    function layOut(fields, first) {
      let size = first;
      const placed = fields.map(field => {
        const width = field.type === 'Float' ? 8 : 4;
        const at = Math.ceil(size / width) * width;
        size = at + width;
        return { name: field.token.value, type: field.type, offset: at };
      });
      return { size: Math.ceil(size / 8) * 8, fields: placed };
    }
    function addBuiltin(name, params, result, metadata) {
      const signature = { name, params, result, ...metadata };
      builtins.push(signature);
      return signature;
    }
    const inMemory = field => ({ index: -1, offset: field.offset, result: field.type });
    const hosted = host ? { rowSize, literals: [], records: new Map(), arrays: new Map(), optionals: new Map(), choices: new Map() } : null;
    function addImport(module, name, params, result, metadata = {}) {
      const signature = { module, name, params, result, index: imports.length, ...metadata };
      imports.push(signature);
      return signature;
    }
    // A list holds its small records side by side, copied in. Values never change, so a record read from
    // a list can be the copy inside it. Larger records are held by address, so sharing one stays cheap.
    const rowLimit = 16;
    function rowSize(type) {
      const fields = layouts && recordTypes.get(type);
      const size = fields ? layOut(fields, 0).size : 0;
      return size <= rowLimit ? size : 0;
    }
    // Every other element except Float takes 4 bytes, so one version of each list function covers all the
    // types of each size.
    function arrayBuiltin(operation, element) {
      const size = rowSize(element);
      const kind = size || element === 'Float' ? element : 'Int';
      const name = operation + ':' + (size || kind);
      const list = { type: 'Array[' + kind + ']' };
      return builtins.find(entry => entry.name === name) ?? (operation === 'at'
        ? addBuiltin(name, [list, { type: 'Int' }], kind, { work: 'at' })
        : addBuiltin(name, [list, { type: kind }], list.type, { work: 'append' }));
    }
    // The checker asks for list operations as it finds them, so function numbers are assigned after it runs.
    function useArray(type, operation) {
      noteArrays(type);
      if (!hosted.arrays.has(type)) hosted.arrays.set(type, {});
      const operations = hosted.arrays.get(type);
      if (operations[operation]) return;
      const element = arrays.get(type);
      const [params, result] = {
        count: [[], 'Int'],
        at: [[{ type: 'Int' }], element],
        append: [[{ type: element }], type]
      }[operation];
      if (layouts) {
        operations[operation] = operation === 'count' ? inMemory({ type: 'Int', offset: 0 }) : arrayBuiltin(operation, element);
        return;
      }
      operations[operation] = addImport('flint', operation + ':' + type, [{ type }, ...params], result, { kind: 'array_' + operation });
    }
    // Records, choices, and strings are never 0, so an optional one needs no box. In memory, a box is a
    // record with one field, and two versions cover all types.
    function useOptional(type, operation) {
      if (!hosted.optionals.has(type)) hosted.optionals.set(type, {});
      const operations = hosted.optionals.get(type);
      if (operations[operation]) return;
      const present = type.slice(0, -1);
      if (!own(types, present) && !present.startsWith('Array[')) {
        operations[operation] = { index: -2, result: present };
      } else if (!layouts) {
        operations[operation] = operation === 'some'
          ? addImport('flint', 'some:' + type, [{ type: present }], type, { kind: 'some' })
          : addImport('flint', 'value:' + type, [{ type }], present, { kind: 'value' });
      } else if (operation === 'value') {
        operations[operation] = inMemory({ type: present, offset: 0 });
      } else {
        const kind = present === 'Float' ? 'Float' : 'Int';
        const name = 'some:' + kind;
        operations[operation] = builtins.find(entry => entry.name === name)
          ?? addBuiltin(name, [{ type: kind }], kind + '?', { work: 'new', size: 8, tag: -1, offsets: [0] });
      }
    }
    function useStart(name) {
      const signature = signatures.get(name);
      signature.start ??= addImport('flint', 'start:' + name, signature.params, 'Int', { kind: 'start', field: name });
      signature.finish ??= addImport('flint', 'finish:' + name, [{ type: 'Int' }], signature.result, { kind: 'finish', field: name });
    }
    const genericFunctions = new Set(['array_count', 'array_at', 'array_append', 'array_get', 'some', 'value_or']);
    function declare(name, signature, token) {
      if (signatures.has(name) || (hosted && genericFunctions.has(name))) fail(token, 'Duplicate function or constructor ' + name + '.');
      signatures.set(name, signature);
    }
    if (hosted) {
      const stringParam = [{ type: 'String' }];
      for (const [name, result] of [['trim', 'String'], ['length', 'Int']]) {
        declare(name, addImport('flint', name, stringParam, result, { kind: name }), { line: 1, column: 1 });
      }
      const text = (name, params, result) => layouts ? addBuiltin('flint:' + name, params, result, { work: name })
        : addImport('flint', name, params, result, { kind: name });
      declare('int_text', text('int_text', [{ type: 'Int' }], 'String'), { line: 1, column: 1 });
      hosted.concat = text('concat', [...stringParam, ...stringParam], 'String');
      if (layouts) hosted.equal = text('equal', [...stringParam, ...stringParam], 'Bool');
      for (const type of arrays.keys()) {
        useArray(type, 'count');
        useArray(type, 'at');
      }
      if (!layouts) hosted.literal = addImport('flint', 'literal', [{ type: 'Int' }], 'String', { kind: 'literal' });
      // With checks, every loop and function counts down and calls this at zero, so the host can stop a call that runs too long.
      if (layouts && memory.checks) heap.check = addImport('flint', 'check', [], 'Int', { kind: 'check' }).index;
      if (layouts) hosted.allocate = addBuiltin('flint:allocate', [{ type: 'Int' }], 'Int', { work: 'allocate' });
      for (const record of records) {
        const type = record.token.value;
        const layout = layouts && layOut(record.fields, 0);
        if (layout) layouts.set(type, { ...layout, row: rowSize(type) });
        const constructor = layout ? addBuiltin('new:' + type, record.fields, type, { work: 'new', size: layout.size, tag: -1, offsets: layout.fields.map(field => field.offset) })
          : addImport('flint', 'new:' + type, record.fields, type, { kind: 'new' });
        declare(type, constructor, record.token);
        const fields = new Map(layout?.fields.map(field => [field.name, inMemory(field)]));
        hosted.records.set(type, fields);
        if (layout) continue;
        for (const field of record.fields) {
          const name = field.token.value;
          fields.set(name, addImport('flint', 'get:' + type + ':' + name, [{ type }], field.type, { kind: 'get', field: name }));
        }
      }
      for (const [type, variants] of choiceTypes) {
        if (layouts) {
          // Each case uses the space after the case number, so the cases overlap.
          const cases = [...variants.values()].map(field => layOut([field], 4));
          const layout = { choice: true, size: Math.max(...cases.map(entry => entry.size)), fields: cases.map(entry => entry.fields[0]) };
          layouts.set(type, layout);
          const arms = new Map();
          layout.fields.forEach((field, ordinal) => {
            const variant = variants.get(field.name);
            declare(field.name, addBuiltin('case:' + type + ':' + field.name, [variant], type,
              { work: 'new', size: layout.size, tag: ordinal, offsets: [field.offset] }), variant.token);
            arms.set(field.name, { get: inMemory(field), ordinal });
          });
          hosted.choices.set(type, { tag: inMemory({ type: 'Int', offset: 0 }), arms });
          continue;
        }
        const tag = addImport('flint', 'tag:' + type, [{ type }], 'Int', {
          kind: 'choice_tag', cases: [...variants.keys()]
        });
        const arms = new Map();
        for (const [name, field] of variants) {
          const constructor = addImport('flint', 'case:' + type + ':' + name, [field], type,
            { kind: 'choice_new', caseName: name });
          declare(name, constructor, field.token);
          const get = addImport('flint', 'payload:' + type + ':' + name, [{ type }], field.type,
            { kind: 'choice_payload', caseName: name });
          arms.set(name, { get, ordinal: arms.size });
        }
        hosted.choices.set(type, { tag, arms });
      }
      if (target === 'browser') {
        for (const fn of declarations.filter(fn => fn.server && !fn.external)) {
          const name = fn.token.value;
          declare(name, addImport('remote', name, fn.params, fn.result, { kind: 'remote', token: fn.token }), fn.token);
        }
      }
      for (const fn of declarations.filter(fn => fn.external && !(fn.server && target === 'browser'))) {
        const name = fn.token.value;
        if (layouts && seen.has('sqlite') && name === 'sqlite_bind') {
          // Adding a parameter is a plain append, so it shares items instead of copying the list each time.
          declare(name, addBuiltin(name, fn.params, fn.result, { work: 'append' }), fn.token);
          continue;
        }
        declare(name, addImport('host', name, fn.params, fn.result, { kind: 'external', token: fn.token, operation: fn.operation, waits: fn.waits }), fn.token);
      }
    }
    functions.forEach(fn => {
      const name = fn.token.value;
      if (name === 'memory' && offset) fail(fn.token, 'This name is reserved for exported list memory.');
      declare(name, { ...fn }, fn.token);
    });
    if (formBinding) {
      const { record, token } = formBinding;
      const callback = signatures.get('submit_form');
      if (!callback?.body || callback.params.length !== 1 || callback.params[0].type !== record || callback.result !== 'Bool') {
        fail(callback?.token ?? token, 'A bound form needs fn submit_form(input: ' + record + ') -> Bool.');
      }
      const failure = signatures.get('submit_failed');
      if (failure && (!failure.body || failure.params.length !== 0 || failure.result !== 'Bool')) {
        fail(failure.token, 'The optional submit_failed handler needs no parameters and returns Bool.');
      }
    }
    const checked = checkProgram?.({
      functions, declarations, recordTypes, choiceTypes, signatures, hosted: host, gameLists, frameLists, noteArrays, useArray, useOptional, useStart,
      listDeclarations: new Map(lists.map(node => [node.token.value, { record: node.item.value, lifetime: 'game' }]))
    });
    const checkedTypes = checked?.types;
    builtins.forEach((fn, index) => { fn.index = imports.length + index; });
    functions.forEach((fn, index) => { signatures.get(fn.token.value).index = imports.length + builtins.length + index; });
    if (emitModule) {
      // Apps stop when a whole number doesn't fit. Games keep the plain, faster arithmetic, and so does the
      // starter compiler, so the tests that compare its output byte for byte ask for wraps.
      const bytes = emitModule({ functions, imports, builtins, heap, signatures, hosted, frameLists, gameLists, checkedTypes, propagations: checked?.propagations, offset, checksNumbers: host && !wraps });
      return { bytes, gameLists, recordTypes, choiceTypes, signatures, imports, arrays, layouts, formRecord: formBinding?.record, sqlite: seen.has('sqlite'), literals: hosted?.literals ?? [] };
    }
    const encoder = new TextEncoder();
    const str = name => sized(encoder.encode(name));
    const exports = functions.map((fn, index) => [...str(fn.token.value), 0, ...leb(imports.length + index)]);
    if (offset) exports.push([...sized(encoder.encode('memory')), 2, 0]);
    const bytes = Uint8Array.from([
      0, 97, 115, 109, 1, 0, 0, 0,
      ...section(1, vector([...imports, ...functions].map(fn => [0x60, ...vector(fn.params.map(p => valueType(p.type))), ...(fn.result ? [1, valueType(fn.result)] : [0])]))),
      ...(imports.length ? section(2, vector(imports.map((entry, index) => [...str(entry.module), ...str(entry.name), 0, ...leb(index)]))) : []),
      ...section(3, vector(functions.map((_, index) => leb(imports.length + index)))),
      ...(offset ? section(5, [1, 0, ...leb(Math.ceil(offset / 65536))]) : []),
      ...section(7, vector(exports)),
      ...section(10, vector(functions.map(fn => emitFunction(fn, signatures, gameLists, frameLists, hosted, valueType, checkedTypes))))
    ]);
    return { bytes, gameLists, recordTypes, choiceTypes, signatures, imports, arrays, formRecord: formBinding?.record, sqlite: seen.has('sqlite'), literals: hosted?.literals ?? [] };
  }
  const serverModules = new Set(['storage', 'sqlite', 'http', 'json', 'time']);
  // The runtime and std.collection call these by name, so browser code may define them without calling them.
  const browserEntryPoints = ['mount', 'mount_failed', 'submit_form', 'submit_failed', 'collection_row'];
  function calledNames(tokens) {
    return tokens.filter((token, index) => token.kind === 'name' && tokens[index + 1]?.kind === '(').map(token => token.value);
  }
  // Everything returned here is public. Comments are always removed. Given the browser's tokens,
  // helpers the browser never calls are removed too, so server-only helpers stay on the server.
  function browserInterface(source, browserTokens, tokenize = lex, makeExpressionParser, parseProgram) {
    const lines = source.split(/\r\n?|\n/);
    const tokens = tokenize(source);
    const { functions, libraryImports } = parseProgram ? parseProgram(tokens) : parse(tokens, makeExpressionParser);
    const codeEnds = lines.map(() => 0);
    for (const token of tokens) {
      if (token.value !== undefined) codeEnds[token.line - 1] = token.column - 1 + token.value.length;
    }
    codeEnds.forEach((end, index) => { lines[index] = lines[index].slice(0, end); });
    if (browserTokens) {
      const helpers = new Map(functions.filter(fn => !fn.server && fn.end).map(fn => [fn.token.value, fn]));
      const body = fn => tokens.filter(({ line }) => line >= fn.token.line && line <= fn.end.line);
      const hidden = [...helpers.values(), ...functions.filter(fn => fn.server && fn.end)].flatMap(body);
      const outside = new Set(tokens);
      for (const token of hidden) outside.delete(token);
      const reached = new Set();
      // on_submit and form_submit name their handlers in strings.
      const handlerNames = list => list.filter(token => token.kind === 'string').map(token => JSON.parse(token.value))
        .filter(name => helpers.get(name)?.params.length === 0 && helpers.get(name).result === 'Bool');
      const references = list => [...calledNames(list), ...handlerNames(list)];
      const pending = [...browserEntryPoints, ...references(browserTokens), ...references([...outside])];
      while (pending.length) {
        const name = pending.pop();
        if (reached.has(name) || !helpers.has(name)) continue;
        reached.add(name);
        pending.push(...references(body(helpers.get(name))));
      }
      for (const [name, fn] of helpers) {
        if (!reached.has(name)) lines.fill('', fn.token.line - 1, fn.end.line);
      }
    }
    for (const entry of libraryImports) {
      if (serverModules.has(entry.module)) lines[entry.token.line - 1] = '';
    }
    for (const fn of functions) {
      if (!fn.server) continue;
      if (fn.external) lines[fn.server.line - 1] = '';
      else if (fn.opening && fn.opening.line === fn.end.line) {
        const line = fn.opening.line - 1;
        lines[line] = lines[line].slice(0, fn.opening.column) + lines[line].slice(fn.end.column - 1);
      } else {
        if (fn.opening) {
          const line = fn.opening.line - 1;
          lines[line] = lines[line].slice(0, fn.opening.column);
          lines[fn.end.line - 1] = '}';
        }
        for (let line = fn.server.line; line < fn.end.line - 1; line++) lines[line] = '';
      }
    }
    return lines.join('\n');
  }
  function withStandardLibrary(sources, tokenize = lex, makeExpressionParser, parseProgram, checkProgram, emitModule) {
    return {
      diagnostic: fail,
      compileGame: (source, options) => compileGame(source, { ...options, library: sources, tokenize, makeExpressionParser, parseProgram, checkProgram, emitModule }),
      tokenize,
      browserInterface: (source, browserTokens) => browserInterface(source, browserTokens, tokenize, makeExpressionParser, parseProgram)
    };
  }
  return { compile: source => compileGame(source).bytes, compileGame, browserInterface, withStandardLibrary, tokenize: lex, diagnostic: fail };
})();

if (typeof module !== 'undefined') module.exports = Flint;
