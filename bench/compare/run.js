'use strict';
// Compare Flint's server with Go, Elixir and Node on the same calls. Plug the machine in and close other programs.
// usage: node bench/compare/run.js [runs] [server name]
const { spawn, execFileSync } = require('node:child_process');
const { cpSync, mkdtempSync, readFileSync, rmSync, writeFileSync } = require('node:fs');
const { tmpdir } = require('node:os');
const { join, basename } = require('node:path');
const { isDeepStrictEqual } = require('node:util');
const { setTimeout: sleep } = require('node:timers/promises');

const root = join(__dirname, '../..');
const runs = Number(process.argv[2] ?? 3);
// Optional: only the servers whose names contain this text.
const only = process.argv[3] ?? '';
// The server and the client get separate shares of a ten-core machine.
const serverCores = 6, clientCores = 4;
const work = mkdtempSync(join(tmpdir(), 'flint-compare-'));

function patch(file, before, after) {
  const path = join(work, 'flint', file);
  const text = readFileSync(path, 'utf8');
  if (text.split(before).length !== 2) throw new Error('Update the change this script makes to ' + file + '.');
  writeFileSync(path, text.replace(before, () => after));
}

function build() {
  cpSync(root, join(work, 'flint'), { recursive: true, filter: path => !['.git', 'node_modules', 'bin'].includes(basename(path)) });
  // A wait gives up its execution slot, as any storage call does.
  patch('storage.go', '	switch operation {\n', `	switch operation {
	case "wait_ms":
		var ms int
		if err := json.Unmarshal(args[0], &ms); err != nil {
			return nil, err
		}
		select {
		case <-time.After(time.Duration(ms) * time.Millisecond):
			return true, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
`);
  patch('server_calls.go', 'case "new_id", "utc_now", "storage_exists",', 'case "wait_ms", "new_id", "utc_now", "storage_exists",');
  const go = (cwd, out, target) => execFileSync('go', ['build', '-trimpath', '-o', join(work, out), target], { cwd, stdio: 'inherit' });
  go(join(work, 'flint'), 'flint-server', '.');
  go(root, 'go-server', './bench/compare/go');
  go(root, 'client', './bench/compare/client');
  const elixir = join(work, 'elixir');
  cpSync(join(__dirname, 'elixir'), elixir, { recursive: true });
  for (const step of [['deps.get'], ['compile']]) {
    execFileSync('mix', step, { cwd: elixir, env: { ...process.env, MIX_ENV: 'prod' }, stdio: ['ignore', 'ignore', 'inherit'] });
  }
}

const flint = env => port => [join(work, 'flint-server'), ['run', join(__dirname, 'app')], { FLINT_PORT: port, FLINT_WORKERS: serverCores, ...env }];
const servers = {
  'Flint': flint({}),
  'Go': port => [join(work, 'go-server'), [port], {}],
  'Elixir': port => ['mix', ['run', '--no-halt', '--no-compile', '--no-deps-check'], { MIX_ENV: 'prod', PORT: port, ERL_FLAGS: `+S ${serverCores}:${serverCores}` }, join(work, 'elixir')],
  'Node, one process': port => ['node', [join(__dirname, 'node.js'), port, 1], {}],
  'Node, six processes': port => ['node', [join(__dirname, 'node.js'), port, serverCores], {}]
};
const tests = {
  'Quick call, 100 clients': { route: 'request', body: '[{"x":1,"y":2}]', want: '{"case":"move","value":{"x":2,"y":2}}', clients: 100 },
  // Go and Node can skip making these records, because nothing keeps them. Flint can't yet.
  'Make 100,000 records, 12 clients': { route: 'records', body: '[100000]', want: '704782704', clients: 12 },
  'Read 1,000 items 100 times, 12 clients': { route: 'walk', body: '[100]', want: '99900000', clients: 12 },
  '1,000 clients, each call waits 50 ms': { route: 'wait', body: '[50]', want: 'true', clients: 1000, pause: '10ms' },
  '10,000 clients, each call waits 1 s': { route: 'wait', body: '[1000]', want: 'true', clients: 10000, pause: '10ms', warm: '3s' }
};

const alive = new Set();
async function start(name, port) {
  const [command, args, env, cwd] = servers[name](String(port));
  const child = spawn(command, args.map(String), { cwd, env: { ...process.env, GOMAXPROCS: serverCores, ...env }, stdio: ['ignore', 'ignore', 'pipe'] });
  let log = '';
  child.stderr.on('data', data => { log = (log + data).slice(-2000); });
  alive.add(child);
  child.on('exit', () => alive.delete(child));
  for (let tries = 0; tries < 100; tries++) {
    if (child.exitCode !== null) break;
    try {
      await fetch('http://127.0.0.1:' + port + '/');
      return child;
    } catch {
      await sleep(100);
    }
  }
  throw new Error(name + ' did not start: ' + log);
}

async function stop(child) {
  const gone = new Promise(resolve => child.once('exit', resolve));
  child.kill('SIGKILL');
  await gone;
}

// Megabytes held by the server and the processes it started.
function memory(pid) {
  const rows = execFileSync('ps', ['-axo', 'pid=,ppid=,rss='], { encoding: 'utf8' }).trim().split('\n').map(row => row.trim().split(/\s+/).map(Number));
  return rows.filter(([id, parent]) => id === pid || parent === pid).reduce((sum, row) => sum + row[2], 0) / 1024;
}

// Servers may order the keys of a reply differently. Check one reply's content, then expect that exact text.
async function answer(name, port, { route, body, want }) {
  const reply = await fetch('http://127.0.0.1:' + port + '/rpc/' + route, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body });
  const text = await reply.text();
  if (reply.status !== 200 || !isDeepStrictEqual(JSON.parse(text), JSON.parse(want))) throw new Error(name + ' replied ' + text + ' to ' + route);
  return text;
}

async function measure(child, port, { route, body, want, clients, pause = '1ms', warm = '1s' }) {
  let peak = 0;
  const timer = setInterval(() => { try { peak = Math.max(peak, memory(child.pid)); } catch {} }, 250);
  const client = spawn(join(work, 'client'), ['-address', '127.0.0.1:' + port, '-route', route, '-body', body, '-want', want,
    '-clients', clients, '-pause', pause, '-warm', warm].map(String), { env: { ...process.env, GOMAXPROCS: clientCores } });
  alive.add(client);
  let output = '', errors = '';
  client.stdout.on('data', data => { output += data; });
  client.stderr.on('data', data => { errors += data; });
  await new Promise(resolve => client.on('close', resolve));
  alive.delete(client);
  clearInterval(timer);
  if (!output) throw new Error('The client failed: ' + errors);
  return { ...JSON.parse(output), memory: peak };
}

const middle = values => values.toSorted((a, b) => a - b)[Math.floor(values.length / 2)];

async function main() {
  build();
  const results = {};
  let port = 8900;
  // Taking turns spreads heat and background work across every server.
  for (let run = 0; run < runs; run++) {
    for (const [test, options] of Object.entries(tests)) {
      for (const name of Object.keys(servers).filter(name => name.includes(only))) {
        const child = await start(name, ++port);
        const result = await measure(child, port, { ...options, want: await answer(name, port, options) });
        await stop(child);
        ((results[test] ??= {})[name] ??= []).push(result);
        process.stderr.write('.');
      }
    }
  }
  process.stderr.write('\n');
  for (const [test, rows] of Object.entries(results)) {
    console.log('\n' + test.padEnd(38) + ['calls/s', 'lowest', 'highest', 'p50 ms', 'p99 ms', 'busy', 'failed', 'MB', 'client cores'].map(head => head.padStart(13)).join(''));
    for (const [name, all] of Object.entries(rows)) {
      const pick = key => middle(all.map(row => row[key]));
      const calls = all.map(row => row.calls);
      const busy = middle(all.map(row => row.busy / (row.busy + row.count || 1)));
      console.log(name.padEnd(38) + [pick('calls').toFixed(0), Math.min(...calls).toFixed(0), Math.max(...calls).toFixed(0), pick('p50').toFixed(1), pick('p99').toFixed(1),
        (100 * busy).toFixed(0) + '%', all.reduce((sum, row) => sum + row.failed, 0), pick('memory').toFixed(0), pick('cores').toFixed(1)].map(cell => String(cell).padStart(13)).join(''));
      const problem = all.find(row => row.problem)?.problem;
      if (problem) console.log('  first failure: ' + problem);
    }
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; }).finally(() => {
  for (const child of alive) child.kill('SIGKILL');
  rmSync(work, { recursive: true, force: true });
});
