'use strict';
// The Node version of app/server.fl. usage: node node.js <port> <processes>
const http = require('node:http');
const cluster = require('node:cluster');
const { setTimeout: sleep } = require('node:timers/promises');

const int = value => Number.isInteger(value) && value >= -2147483648 && value <= 2147483647;
const isPoint = value => value !== null && typeof value === 'object' && int(value.x) && int(value.y);

function records(rounds) {
  let total = 0;
  for (let i = 0; i < rounds; i++) {
    const step = { case: 'move', value: { x: i, y: 2 } };
    if (step.case === 'move') total = (step.value.x - step.value.y - total) | 0;
    else total = 0;
  }
  return total;
}

function walk(rounds) {
  const points = [];
  for (let i = 0; i < 1000; i++) points.push({ x: i, y: 2 });
  let total = 0;
  for (let i = 0; i < rounds; i++) {
    for (const point of points) total = (total + Math.imul(point.x, point.y)) | 0;
  }
  return total;
}

function words(rounds) {
  let total = 0;
  for (let i = 0; i < rounds; i++) if ('item ' + i === 'item 7') total = (total + 1) | 0;
  return total;
}

const functions = {
  '/rpc/request': [isPoint, p => p.x < 0 ? { case: 'stop', value: true } : { case: 'move', value: { x: (p.x + 1) | 0, y: p.y } }],
  '/rpc/records': [int, records],
  '/rpc/walk': [int, walk],
  '/rpc/words': [int, words],
  '/rpc/wait': [int, async ms => { await sleep(ms); return true; }],
  '/rpc/fetch': [int, itemName],
  '/rpc/fetch_two': [int, async id => (await Promise.all([itemName(id), itemName(id)])).join(' ')]
};

// Node's own fetch keeps its connections open.
async function itemName(id) {
  const reply = await fetch(process.env.SERVICE + '?id=' + id, { signal: AbortSignal.timeout(3000) });
  return (await reply.json()).name;
}

function serve() {
  http.createServer(async (request, response) => {
    const [valid, run] = functions[request.url] ?? [];
    let text = '';
    for await (const chunk of request) text += chunk;
    let args;
    try { args = JSON.parse(text); } catch {}
    if (!run || request.method !== 'POST' || !Array.isArray(args) || args.length !== 1 || !valid(args[0])) {
      response.writeHead(422).end('Send one argument.');
      return;
    }
    const reply = JSON.stringify(await run(args[0]));
    response.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8', 'Content-Length': Buffer.byteLength(reply) }).end(reply);
  }).listen({ port: Number(process.argv[2]), host: '127.0.0.1', backlog: 1024 });
}

const processes = Number(process.argv[3] ?? 1);
if (cluster.isPrimary && processes > 1) {
  for (let i = 0; i < processes; i++) cluster.fork();
} else serve();
