'use strict';

// Build repeatable random programs that make, nest, match, and return every kind of value.
// Node loads this file, and values_test.go runs it in the compiler's own engine.
function generateProgram(seed) {
  let state = seed * 7919 + 17;
  const random = limit => {
    state = (Math.imul(state, 1103515245) + 12345) & 0x7fffffff;
    return (state >>> 8) % limit;
  };
  const pick = items => items[random(items.length)];
  const records = {
    Mixed: [['flag', 'Bool'], ['ratio', 'Float'], ['count', 'Int'], ['name', 'String'], ['views', 'Long'], ['price', 'Decimal']],
    Pair: [['first', 'Int'], ['second', 'Float']],
    Dot: [['on', 'Bool'], ['label', 'String'], ['pairs', 'Array[Pair]']],
    Nest: [['pair', 'Pair'], ['size', 'Float'], ['outcome', 'Outcome'], ['mixed', 'Mixed']],
    Twig: [['left', 'Tree'], ['right', 'Tree']],
    Shelf: [['label', 'String'], ['pairs', 'Array[Pair]'], ['ratios', 'Array[Float]'], ['last', 'Outcome']],
    Maybe: [['number', 'Int?'], ['ratio', 'Float?'], ['flag', 'Bool?'], ['words', 'String?'], ['pair', 'Pair?'], ['tree', 'Tree?'], ['ratios', 'Array[Float]?']]
  };
  const choices = {
    Outcome: [['number', 'Int'], ['decimal', 'Float'], ['pair', 'Pair'], ['words', 'String'], ['yes', 'Bool'], ['maybe', 'Float?'], ['cost', 'Decimal?'], ['far', 'Long']],
    Tree: [['leaf', 'Float'], ['branch', 'Twig']],
    Checked: [['good', 'Pair'], ['problem', 'Mixed']]
  };
  const scalars = ['Int', 'Float', 'Bool', 'String', 'Long', 'Decimal'];
  const lists = ['Pair', 'Dot', 'Twig', 'Mixed', 'Dot?', 'Outcome', 'Tree', 'Float', 'Int', 'Bool', 'String', 'Array[Float]', 'Int?', 'Float?', 'Pair?', 'Long', 'Decimal', 'Decimal?'].map(type => 'Array[' + type + ']');
  const optionals = [...scalars, 'Pair', 'Tree', 'Outcome', 'Array[Float]', 'Array[Pair]'].map(type => type + '?');
  const all = [...scalars, ...optionals, ...Object.keys(records), ...Object.keys(choices), ...lists];
  // A tree usually ends at a leaf, so recursive values stay small.
  const anyCase = type => type === 'Tree' && random(4) ? choices.Tree[0] : pick(choices[type]);
  const functions = [];
  let names = 0;
  const shared = ['s0', 's1'];

  function leaf(type, scope) {
    const known = scope.filter(local => local.type === type && !local.parts);
    const fields = scope.flatMap(local => (records[local.type] ?? [])
      .filter(([, kind]) => kind === type).map(([name]) => local.name + '.' + name));
    const options = [...known.map(local => local.name), ...fields];
    if (options.length && random(3)) return pick(options);
    if (type === 'Int') return String(random(2000) - 1000);
    if (type === 'Float') return (random(2) ? '-' : '') + random(100) + '.' + pick(['0', '5', '125']);
    if (type === 'Bool') return pick(['true', 'false']);
    // The type of a bare number depends on where it is, so these say theirs.
    if (type === 'Long') return 'to_long(' + (random(2000000000) - 1000000000) + ')';
    if (type === 'Decimal') return 'to_decimal(' + (random(2000) - 1000) + pick(['', '.5', '.0001', '.125']) + ')';
    if (type === 'String') return pick(['""', '"a"', '"Adá"', '"🙂 ok"', '"' + 'long é '.repeat(20) + '"']);
    if (type.endsWith('?')) return random(3) ? 'some(' + leaf(type.slice(0, -1), scope) + ')' : 'none';
    if (type.startsWith('Array[')) return '[]';
    if (records[type]) return type + '(' + records[type].map(([, kind]) => leaf(kind, scope)).join(', ') + ')';
    const [name, kind] = anyCase(type);
    return name + '(' + leaf(kind, scope) + ')';
  }
  function value(type, scope, depth) {
    if (depth <= 0) return leaf(type, scope);
    const next = kind => value(kind, scope, depth - 1);
    // A value inside text has to end on the line it starts on.
    const oneLine = kind => {
      const made = next(kind);
      return made.includes('\n') ? leaf(kind, scope) : made;
    };
    const callable = functions.filter(fn => fn.result === type);
    if (callable.length && random(4) === 0) {
      const fn = pick(callable);
      return fn.name + '(' + fn.params.map(next).join(', ') + ')';
    }
    // Change some fields of a record, or read a field of any value.
    if (records[type] && random(4) === 0) {
      const changed = records[type].filter(() => random(2));
      if (!changed.length) changed.push(pick(records[type]));
      return '(' + next(type) + ') with { ' + changed.map(([name, kind]) => name + ': ' + next(kind)).join(', ') + ' }';
    }
    if (random(8) === 0) {
      const holders = Object.entries(records).flatMap(([name, fields]) => fields.filter(([, kind]) => kind === type).map(([field]) => [name, field]));
      if (holders.length) {
        const [holder, field] = pick(holders);
        return '(' + next(holder) + ').' + field;
      }
    }
    // A block may use a name that the statement around it is still defining, for a different type.
    const free = shared.filter(name => !scope.some(local => local.name === name));
    if (free.length && random(6) === 0) {
      const local = { name: pick(free), type: pick(Object.keys(records).filter(name => records[name].some(([, kind]) => scalars.includes(kind)))), parts: true };
      const inside = [...scope, local];
      return 'if ' + next('Bool') + ' { let ' + local.name + ' = ' + local.type + '(' + records[local.type].map(([, kind]) => leaf(kind, scope)).join(', ') + ')\n'
        + value(type, inside, depth - 1) + ' } else { ' + next(type) + ' }';
    }
    if (random(6) === 0) return 'if ' + next('Bool') + ' { ' + next(type) + ' } else { ' + next(type) + ' }';
    if (random(5) === 0) {
      const choice = pick(Object.keys(choices));
      return 'match ' + leaf(choice, scope) + ' {\n' + choices[choice].map(([name, kind]) => {
        const local = 'm' + names++;
        return name + '(' + local + ') { ' + value(type, [...scope, { name: local, type: kind }], depth - 1) + ' }';
      }).join('\n') + '\n}';
    }
    // Take an optional value apart both ways. A local has a known type, which none on its own does not.
    const missing = scope.filter(local => local.type.endsWith('?'));
    if (missing.length && random(4) === 0) {
      const subject = pick(missing);
      const local = 'm' + names++;
      const arms = ['some(' + local + ') { ' + value(type, [...scope, { name: local, type: subject.type.slice(0, -1) }], depth - 1) + ' }',
        'none { ' + next(type) + ' }'];
      return 'match ' + subject.name + ' {\n' + (random(2) ? arms : arms.reverse()).join('\n') + '\n}';
    }
    const same = missing.filter(local => local.type === type + '?');
    if (same.length && random(2)) return 'value_or(' + pick(same).name + ', ' + next(type) + ')';
    if (type.endsWith('?')) {
      const present = type.slice(0, -1);
      const source = scope.filter(local => local.type === 'Array[' + present + ']');
      return source.length && random(2) ? 'array_get(' + pick(source).name + ', ' + (random(4) - 1) + ')' : 'some(' + next(present) + ')';
    }
    // Read an item only when the list is long enough, because a bad position stops the call.
    const held = scope.filter(local => local.type === 'Array[' + type + ']');
    if (held.length && random(2)) {
      const list = pick(held).name;
      const index = random(3);
      return '(if array_count(' + list + ') > ' + index + ' { array_at(' + list + ', ' + index + ') } else { ' + next(type) + ' })';
    }
    if (type === 'Int' && random(4) === 0) {
      const counted = scope.filter(local => local.type.startsWith('Array[') && !local.type.endsWith('?'));
      if (counted.length) return 'array_count(' + pick(counted).name + ')';
    }
    if (type === 'Int' && random(6) === 0) return '(' + next('Int') + ' % ' + (1 + random(9)) + ')';
    if (type === 'Bool' && random(6) === 0) return '(not ' + next('Bool') + ')';
    if (type === 'String' && random(3) === 0) return '"a#{' + oneLine('String') + '} \\#{b} #{' + oneLine(pick(['Int', 'Float', 'String', 'Long', 'Decimal'])) + '}"';
    if (type === 'Int') return '(' + next('Int') + ' ' + pick(['+', '-', '*']) + ' ' + next('Int') + ')';
    if (type === 'Long' || type === 'Decimal') return '(' + next(type) + ' ' + pick(['+ ' + next(type), '- ' + next(type), '* 3', '/ 7']) + ')';
    if (type === 'Float') return '(' + next('Float') + ' ' + pick(['+', '-']) + ' ' + next('Float') + ')';
    if (type === 'String') return '(' + next('String') + ' + ' + pick([next('String'), 'int_text(' + next('Int') + ')']) + ')';
    if (type === 'Bool') {
      const kind = pick(scalars);
      const operator = kind !== 'Bool' && kind !== 'String' ? pick(['==', '<', '>=', '!=']) : pick(kind === 'String' ? ['==', '!=', '<', '>='] : ['==', '!=']);
      return '((' + next(kind) + ') ' + operator + ' (' + next(kind) + '))';
    }
    if (type.startsWith('Array[')) {
      const element = type.slice(6, -1);
      return random(2) ? 'array_append(' + next(type) + ', ' + next(element) + ')'
        : '[' + Array.from({ length: random(3) }, () => next(element)).join(', ') + ']';
    }
    if (records[type]) return type + '(' + records[type].map(([, kind]) => next(kind)).join(', ') + ')';
    const [name, kind] = pick(choices[type]);
    return name + '(' + next(kind) + ')';
  }

  for (let index = 0; index < 5; index++) {
    const params = Array.from({ length: random(4) }, () => pick(all));
    const result = index === 4 ? 'Checked' : pick(all);
    const scope = params.map((type, i) => ({ name: 'p' + i, type }));
    const lines = [];
    for (let i = random(4); i > 0; i--) {
      const local = { name: 'v' + names++, type: pick(all) };
      lines.push('let ' + local.name + ': ' + local.type + ' = ' + value(local.type, scope, 2));
      scope.push(local);
    }
    const total = 'v' + names++;
    const item = 'v' + names++;
    const kind = pick(all);
    lines.push('var ' + total + ': ' + kind + ' = ' + value(kind, scope, 1));
    const list = pick(lists);
    const inside = [...scope, { name: total, type: kind }, { name: item, type: list.slice(6, -1) }];
    const rows = 'v' + names++;
    lines.push('let ' + rows + ': ' + list + ' = ' + value(list, scope, 2), 'for ' + item + ' in ' + rows + ' {',
      'if ' + value('Bool', inside, 1) + ' { ' + pick(['break', 'continue']) + ' }', total + ' = ' + value(kind, inside, 1),
      'if ' + value('Bool', inside, 1) + ' { return ' + value(result, inside, 1) + ' }', '}');
    scope.push({ name: total, type: kind });
    // Only the fields of this record are read, so the compiler never needs to make it.
    const parts = { name: pick(shared), type: pick(Object.keys(records)), parts: true };
    const remake = around => parts.type + '(' + records[parts.type].map(([, kind]) => value(kind, around, 1)).join(', ') + ')';
    lines.push('var ' + parts.name + ' = ' + remake(scope));
    scope.push(parts);
    // This loop keeps only scalars, or now and then a larger value, while each turn makes others.
    const turn = 'v' + names++, made = 'v' + names++, inner = 'v' + names++;
    const kept = { name: 'v' + names++, type: pick(random(3) ? scalars.slice(0, 3) : all) };
    const temporary = { name: made, type: pick(all) };
    lines.push('var ' + kept.name + ': ' + kept.type + ' = ' + value(kept.type, scope, 1), 'var ' + turn + ' = 0');
    const around = [...scope, kept, { name: turn, type: 'Int' }];
    const within = [...around, temporary];
    lines.push('while ' + turn + ' < ' + (1 + random(4)) + ' and ' + value('Bool', around, 1) + ' {', turn + ' = ' + turn + ' + 1',
      'var ' + made + ': ' + temporary.type + ' = ' + value(temporary.type, around, 2),
      'for ' + inner + ' in [1, 2] { ' + made + ' = ' + value(temporary.type, [...within, { name: inner, type: 'Int' }], 1) + (random(2) ? '\nif ' + value('Bool', within, 1) + ' { continue }\nif ' + value('Bool', within, 1) + ' { break }' : '') + ' }',
      'let ' + made + 'x = ' + 'if ' + value('Bool', within, 1) + ' { ' + pick(['break', 'continue']) + ' } else { ' + value('Int', within, 1) + ' }',
      'if ' + value('Bool', within, 1) + ' { ' + parts.name + ' = ' + remake(within) + ' }',
      'if ' + value('Bool', within, 1) + ' { ' + kept.name + ' = ' + value(kept.type, within, 2) + ' }',
      'if ' + value('Bool', within, 1) + ' and ' + value('Bool', within, 1) + ' { return ' + value(result, within, 1) + ' }', '}');
    scope.push(kept);
    if (result === 'Checked') {
      lines.push('let unwrapped = (' + value('Checked', scope, 1) + ')?');
      scope.push({ name: 'unwrapped', type: 'Pair' });
    }
    lines.push(value(result, scope, 2));
    const name = 'f' + index;
    functions.push({ name, params, result, text: 'server fn ' + name + '(' + params.map((type, i) => 'p' + i + ': ' + type).join(', ') + ') -> ' + result + ' {\n' + lines.join('\n') + '\n}' });
  }

  function input(type) {
    if (type === 'Int') return pick([0, 1, -1, 2147483647, -2147483648, random(5000)]);
    if (type === 'Float') return pick([0.5, -2.25, 1e100, random(1000) / 8]);
    if (type === 'Bool') return random(2) === 1;
    // These always stop at their limits, so programs start far from them.
    if (type === 'Long') return pick([0, -1, 5000000000, -2147483649, random(5000)]);
    if (type === 'Decimal') return pick([0, -0.0001, 19.99, random(100000) / 100]);
    if (type === 'String') return pick(['', 'a', 'Zoë 🙂', 'line\nbreak']);
    if (type.endsWith('?')) return random(3) ? input(type.slice(0, -1)) : null;
    if (type.startsWith('Array[')) return Array.from({ length: random(4) }, () => input(type.slice(6, -1)));
    if (records[type]) return Object.fromEntries(records[type].map(([name, kind]) => [name, input(kind)])
      .filter(([, given]) => given !== null || random(2)));
    const [name, kind] = anyCase(type);
    return { case: name, value: input(kind) };
  }
  const declare = (word, types) => Object.entries(types).map(([name, fields]) =>
    word + ' ' + name + ' {\n' + fields.map(([field, type]) => '  ' + field + ': ' + type).join('\n') + '\n}').join('\n\n');
  return {
    source: [declare('type', records), declare('choice', choices), ...functions.map(fn => fn.text)].join('\n\n'),
    calls: functions.flatMap(fn => Array.from({ length: 3 }, () => [fn.name, fn.params.map(input)]))
  };
}

if (typeof module !== 'undefined') module.exports = generateProgram;
