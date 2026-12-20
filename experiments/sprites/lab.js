'use strict';

const $ = id => document.getElementById(id);
const scene = $('scene'), trace = $('trace');
const ctx = trace.getContext('2d');
const mode = $('mode'), pause = $('pause'), run = $('run'), download = $('download');
const names = { flint: 'Flint · WebAssembly', objects: 'JS · Objects', arrays: 'JS · Typed arrays' };
const renderPositions = new Float32Array(2 * FlintSim.count);
const warmupMs = 2000, measureMs = 15000;
const completed = [];
let sim, render, request = 0, last, runState, budget, calibration = [];
let paused = matchMedia('(prefers-reduced-motion: reduce)').matches;
let recent = new Float64Array(240), cursor = 0, length = 0, nextUpdate = 0;
let failed = false;

function makeRenderer() {
  const gl = scene.getContext('webgl2', { alpha: false, antialias: false });
  if (!gl) throw new Error('This demo needs WebGL2. Try a browser with hardware acceleration enabled.');
  function shader(type, source) {
    const sh = gl.createShader(type);
    gl.shaderSource(sh, source);
    gl.compileShader(sh);
    if (!gl.getShaderParameter(sh, gl.COMPILE_STATUS)) throw new Error(gl.getShaderInfoLog(sh));
    return sh;
  }
  const program = gl.createProgram();
  gl.attachShader(program, shader(gl.VERTEX_SHADER, `#version 300 es
    layout(location=0) in vec2 center;
    const vec2 corners[4] = vec2[4](vec2(-1.,-1.),vec2(1.,-1.),vec2(-1.,1.),vec2(1.,1.));
    out vec2 uv;
    flat out float tone;
    void main() {
      uv = corners[gl_VertexID];
      tone = float(gl_InstanceID % 17) / 16.;
      vec2 extent = vec2(3.4 / 960., 3.4 / 540.);
      gl_Position = vec4(center * 2. - 1. + uv * extent, 0., 1.);
    }`));
  gl.attachShader(program, shader(gl.FRAGMENT_SHADER, `#version 300 es
    precision mediump float;
    in vec2 uv;
    flat in float tone;
    out vec4 color;
    void main() {
      if (dot(uv, uv) > 1.) discard;
      color = vec4(mix(vec3(.31,.53,.27),vec3(.84,.98,.48),tone),1.);
    }`));
  gl.linkProgram(program);
  if (!gl.getProgramParameter(program, gl.LINK_STATUS)) throw new Error(gl.getProgramInfoLog(program));
  gl.useProgram(program);
  const buffer = gl.createBuffer();
  gl.bindBuffer(gl.ARRAY_BUFFER, buffer);
  gl.bufferData(gl.ARRAY_BUFFER, renderPositions.byteLength, gl.DYNAMIC_DRAW);
  gl.enableVertexAttribArray(0);
  gl.vertexAttribPointer(0, 2, gl.FLOAT, false, 0, 0);
  gl.vertexAttribDivisor(0, 1);
  gl.viewport(0, 0, scene.width, scene.height);
  gl.clearColor(.043, .065, .047, 1);
  return () => {
    sim.positions(renderPositions);
    gl.bufferSubData(gl.ARRAY_BUFFER, 0, renderPositions);
    gl.clear(gl.COLOR_BUFFER_BIT);
    gl.drawArraysInstanced(gl.TRIANGLE_STRIP, 0, 4, FlintSim.count);
  };
}

function clearTrace() {
  cursor = length = 0;
  last = undefined;
  nextUpdate = 0;
  updateTrace();
}

function updateTrace() {
  const values = Array.from({ length }, (_, i) => recent[(cursor - length + i + recent.length) % recent.length]);
  const w = trace.width, h = trace.height, left = 48, bottom = h - 18;
  const limit = Math.max(10, (budget || 16.67) * 2, ...values);
  const y = ms => bottom - (bottom - 14) * ms / limit;
  ctx.fillStyle = '#101610'; ctx.fillRect(0, 0, w, h);
  ctx.font = '17px monospace';
  for (const ms of [0, limit / 2, limit]) {
    ctx.fillStyle = '#acb9aa'; ctx.fillText(ms.toFixed(0), 5, y(ms) + 5);
    ctx.strokeStyle = '#394238'; ctx.beginPath(); ctx.moveTo(left, y(ms)); ctx.lineTo(w - 10, y(ms)); ctx.stroke();
  }
  if (budget) {
    ctx.setLineDash([6, 6]); ctx.strokeStyle = '#acb9aa';
    ctx.beginPath(); ctx.moveTo(left, y(budget)); ctx.lineTo(w - 10, y(budget)); ctx.stroke();
    ctx.setLineDash([]);
  }
  ctx.strokeStyle = '#d4f976'; ctx.lineWidth = 2; ctx.beginPath();
  values.forEach((ms, i) => {
    const x = w - 10 - (w - 10 - left) * (values.length - 1 - i) / (recent.length - 1);
    if (i === 0) ctx.moveTo(x, y(ms)); else ctx.lineTo(x, y(ms));
  });
  ctx.stroke(); ctx.lineWidth = 1;
  const metrics = FlintSim.stats(values, budget);
  for (const key of ['median', 'p95', 'p99']) $(key).textContent = metrics ? metrics[key].toFixed(1) + ' ms' : '—';
  $('missed').textContent = metrics?.missed ?? '—';
}

function reset() {
  sim = mode.value === 'flint' ? FlintSprites.create(Flint, FlintSim) : FlintSim.create(mode.value);
  $('active').textContent = names[mode.value];
  clearTrace();
  render();
}

function controls() {
  const locked = Boolean(runState);
  mode.disabled = locked || failed;
  pause.disabled = locked || failed || !budget;
  run.disabled = locked || failed || !budget;
  $('device').disabled = locked;
  pause.textContent = paused ? 'Resume' : 'Pause';
}

function schedule() {
  if (!request && !failed && !document.hidden && (!budget || !paused)) request = requestAnimationFrame(tick);
}

function finish(metric) {
  const { samples, start, sampleStart, ...metadata } = runState;
  completed.push({ ...metadata, ...FlintSim.stats(samples, budget),
    samples: samples.length, durationMs: metric - sampleStart, frameIntervalsMs: samples });
  runState = null;
  const result = completed.at(-1);
  if (completed.length === 1) $('runs').replaceChildren();
  const row = document.createElement('p');
  row.textContent = names[result.mode] + ' · ' + result.device + ' · ~' + result.refreshHz +
    ' Hz · median ' + result.median.toFixed(2) + ' ms · P95 ' + result.p95.toFixed(2) +
    ' ms · P99 ' + result.p99.toFixed(2) + ' ms · ' + result.missed + ' missed';
  $('runs').prepend(row);
  download.disabled = false;
  $('status').textContent = 'Measure finished. Switch simulations to compare or export the runs.';
  controls();
}

function tick(now) {
  request = 0;
  const interval = last === undefined ? 0 : now - last;
  last = now;
  if (!budget) {
    if (interval > 0) calibration.push(interval);
    if (calibration.length >= 60) {
      // Use a lower percentile to reduce the effect of occasional missed callbacks.
      budget = calibration.sort((a, b) => a - b)[11];
      $('refresh').textContent = '~' + Math.round(1000 / budget) + ' Hz';
      $('status').textContent = 'Ready. Live metrics use the last 240 intervals.';
      last = undefined;
      controls();
    }
    schedule();
    return;
  }

  if (runState) {
    runState.start ??= now;
    if (runState.sampleStart === undefined && now - runState.start >= warmupMs) {
      runState.sampleStart = now;
      $('status').textContent = 'Measuring for 15 seconds…';
    } else if (runState.sampleStart !== undefined) {
      runState.samples.push(interval);
      if (now - runState.sampleStart >= measureMs) finish(now);
    }
  }
  if (interval > 0) {
    recent[cursor] = interval;
    cursor = (cursor + 1) % recent.length;
    length = Math.min(length + 1, recent.length);
  }
  sim.step();
  render();
  if (now >= nextUpdate) {
    updateTrace();
    nextUpdate = now + 250;
  }
  schedule();
}

try {
  render = makeRenderer();
  reset();
  schedule();
} catch (e) {
  failed = true;
  $('status').textContent = e.message;
  $('refresh').textContent = 'Unavailable';
}
controls();

mode.addEventListener('change', () => { reset(); schedule(); });
pause.addEventListener('click', () => {
  paused = !paused;
  last = undefined;
  if (paused && request) { cancelAnimationFrame(request); request = 0; }
  controls(); schedule();
});
run.addEventListener('click', () => {
  paused = false;
  reset();
  runState = {
    mode: mode.value, device: $('device').value.trim() || 'Device not specified',
    browser: navigator.userAgent, refreshHz: Math.round(1000 / budget), refreshBudgetMs: budget,
    canvasPixels: [scene.width, scene.height],
    displayPixels: [screen.width, screen.height], pixelRatio: devicePixelRatio,
    canvasCssPixels: [scene.clientWidth, scene.clientHeight],
    sprites: FlintSim.count, seed: FlintSim.seed, stepSeconds: FlintSim.stepSeconds,
    warmupMs, targetMeasureMs: measureMs, startedAt: new Date().toISOString(), samples: []
  };
  $('status').textContent = 'Warming up for 2 seconds…';
  controls(); schedule();
});
download.addEventListener('click', () => {
  const link = document.createElement('a');
  link.href = URL.createObjectURL(new Blob([JSON.stringify(completed, null, 2)], { type: 'application/json' }));
  link.download = 'flint-sprite-runs.json';
  link.click();
  const url = link.href;
  setTimeout(() => URL.revokeObjectURL(url), 1000);
});
function invalidate(message) {
  if (runState) { runState = null; $('status').textContent = message; controls(); }
}
window.addEventListener('resize', () => invalidate('Run discarded because the window was resized.'));
document.addEventListener('visibilitychange', () => {
  last = undefined;
  if (document.hidden) {
    if (request) { cancelAnimationFrame(request); request = 0; }
    if (!budget) calibration = [];
    invalidate('Run discarded because the tab was hidden.');
  } else schedule();
});
scene.addEventListener('webglcontextlost', () => {
  failed = true;
  runState = null;
  if (request) { cancelAnimationFrame(request); request = 0; }
  $('status').textContent = 'WebGL context lost. Reload to restart the demo.';
  controls();
});
