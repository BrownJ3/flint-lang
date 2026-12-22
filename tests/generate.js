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
    Mixed: [['flag', 'Bool'], ['ratio', 'Float'], ['count', 'Int'], ['name', 'String']],
    Pair: [['first', 'Int'], ['second', 'Float']],
    Nest: [['pair', 'Pair'], ['size', 'Float'], ['outcome', 'Outcome'], ['mixed', 'Mixed']],
    Twig: [['left', 'Tree'], ['right', 'Tree']],
    Shelf: [['label', 'String'], ['pairs', 'Array[Pair]'], ['ratios', 'Array[Float]'], ['last', 'Outcome']]
  };
  const choices = {
    Outcome: [['number', 'Int'], ['decimal', 'Float'], ['pair', 'Pair'], ['words', 'String'], ['yes', 'Bool']],
    Tree: [['leaf', 'Float'], ['branch', 'Twig']],
    Checked: [['good', 'Pair'], ['problem', 'Mixed']]
  };
  const scalars = ['Int', 'Float', 'Bool', 'String'];
  const lists = ['Pair', 'Outcome', 'Tree', 'Float', 'Int', 'Bool', 'String', 'Array[Float]'].map(type => 'Array[' + type + ']');
  const all = [...scalars, ...Object.keys(records), ...Object.keys(choices), ...lists];
  // A tree usually ends at a leaf, so recursive values stay small.
  const anyCase = type => type === 'Tree' && random(4) ? choices.Tree[0] : pick(choices[type]);
  const functions = [];
  let names = 0;

  function leaf(type, scope) {
    const known = scope.filter(local => local.type === type);
    const fields = scope.flatMap(local => (records[local.type] ?? [])
      .filter(([, kind]) => kind === type).map(([name]) => local.name + '.' + name));
    const options = [...known.map(local => local.name), ...fields];
    if (options.length && random(3)) return pick(options);
    if (type === 'Int') return String(random(2000) - 1000);
    if (type === 'Float') return (random(2) ? '-' : '') + random(100) + '.' + pick(['0', '5', '125']);
    if (type === 'Bool') return pick(['true', 'false']);
    if (type === 'String') return pick(['""', '"a"', '"Adá"', '"🙂 ok"']);
    if (type.startsWith('Array[')) return '[]';
    if (records[type]) return type + '(' + records[type].map(([, kind]) => leaf(kind, scope)).join(', ') + ')';
    const [name, kind] = anyCase(type);
    return name + '(' + leaf(kind, scope) + ')';
  }
  function value(type, scope, depth) {
    if (depth <= 0) return leaf(type, scope);
    const next = kind => value(kind, scope, depth - 1);
    const callable = functions.filter(fn => fn.result === type);
    if (callable.length && random(4) === 0) {
      const fn = pick(callable);
      return fn.name + '(' + fn.params.map(next).join(', ') + ')';
    }
    if (random(6) === 0) return 'if ' + next('Bool') + ' { ' + next(type) + ' } else { ' + next(type) + ' }';
    if (random(5) === 0) {
      const choice = pick(Object.keys(choices));
      return 'match ' + leaf(choice, scope) + ' {\n' + choices[choice].map(([name, kind]) => {
        const local = 'm' + names++;
        return name + '(' + local + ') { ' + value(type, [...scope, { name: local, type: kind }], depth - 1) + ' }';
      }).join('\n') + '\n}';
    }
    // Read an item only when the list is long enough, because a bad position stops the call.
    const held = scope.filter(local => local.type === 'Array[' + type + ']');
    if (held.length && random(2)) {
      const list = pick(held).name;
      const index = random(3);
      return '(if array_count(' + list + ') > ' + index + ' { array_at(' + list + ', ' + index + ') } else { ' + next(type) + ' })';
    }
    if (type === 'Int' && random(4) === 0) {
      const counted = scope.filter(local => local.type.startsWith('Array['));
      if (counted.length) return 'array_count(' + pick(counted).name + ')';
    }
    if (type === 'Int') return '(' + next('Int') + ' ' + pick(['+', '-', '*']) + ' ' + next('Int') + ')';
    if (type === 'Float') return '(' + next('Float') + ' ' + pick(['+', '-']) + ' ' + next('Float') + ')';
    if (type === 'String') return '(' + next('String') + ' + ' + pick([next('String'), 'int_text(' + next('Int') + ')']) + ')';
    if (type === 'Bool') {
      const kind = pick(scalars);
      const operator = kind === 'Int' || kind === 'Float' ? pick(['==', '<', '>=', '!=']) : pick(['==', '!=']);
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
      total + ' = ' + value(kind, inside, 1),
      'if ' + value('Bool', inside, 1) + ' { return ' + value(result, inside, 1) + ' }', '}');
    scope.push({ name: total, type: kind });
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
    if (type === 'String') return pick(['', 'a', 'Zoë 🙂', 'line\nbreak']);
    if (type.startsWith('Array[')) return Array.from({ length: random(4) }, () => input(type.slice(6, -1)));
    if (records[type]) return Object.fromEntries(records[type].map(([name, kind]) => [name, input(kind)]));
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
