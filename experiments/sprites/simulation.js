'use strict';

const FlintSim = (() => {
  const count = 10000;
  const seed = 0x464c494e;
  const stepSeconds = 1 / 60;
  const f32 = Math.fround;

  function seedSprites(size, add) {
    let state = seed;
    function random() {
      state = (Math.imul(state, 1664525) + 1013904223) >>> 0;
      return state / 4294967296;
    }
    for (let i = 0; i < size; i++) {
      add(i, f32(random()), f32(random()), f32((random() - .5) * .45), f32((random() - .5) * .65));
    }
  }

  function create(mode, size = count) {
    const objects = mode === 'objects' ? [] : null;
    const x = objects ? null : new Float32Array(size);
    const y = objects ? null : new Float32Array(size);
    const vx = objects ? null : new Float32Array(size);
    const vy = objects ? null : new Float32Array(size);
    seedSprites(size, (i, a, b, u, v) => {
      if (objects) objects.push({ x: a, y: b, vx: u, vy: v });
      else { x[i] = a; y[i] = b; vx[i] = u; vy[i] = v; }
    });
    return objects ? {
      step() {
        for (let i = 0; i < size; i++) {
          const p = objects[i];
          let a = p.x + p.vx * stepSeconds, b = p.y + p.vy * stepSeconds;
          if (a < 0 || a > 1) { a = a < 0 ? -a : 2 - a; p.vx = -p.vx; }
          if (b < 0 || b > 1) { b = b < 0 ? -b : 2 - b; p.vy = -p.vy; }
          p.x = f32(a); p.y = f32(b);
        }
      },
      positions(out) {
        for (let i = 0; i < size; i++) {
          out[2 * i] = objects[i].x; out[2 * i + 1] = objects[i].y;
        }
      }
    } : {
      step() {
        for (let i = 0; i < size; i++) {
          let a = x[i] + vx[i] * stepSeconds, b = y[i] + vy[i] * stepSeconds;
          if (a < 0 || a > 1) { a = a < 0 ? -a : 2 - a; vx[i] = -vx[i]; }
          if (b < 0 || b > 1) { b = b < 0 ? -b : 2 - b; vy[i] = -vy[i]; }
          x[i] = a; y[i] = b;
        }
      },
      positions(out) {
        for (let i = 0; i < size; i++) {
          out[2 * i] = x[i]; out[2 * i + 1] = y[i];
        }
      }
    };
  }

  function stats(samples, budget) {
    if (!samples.length) return null;
    const sorted = Array.from(samples).sort((a, b) => a - b);
    const rank = p => sorted[Math.ceil(p * sorted.length) - 1];
    return {
      median: (sorted[Math.floor((sorted.length - 1) / 2)] + sorted[Math.floor(sorted.length / 2)]) / 2,
      p95: rank(.95), p99: rank(.99),
      missed: budget ? sorted.reduce((n, ms) => n + Math.max(0, Math.round(ms / budget) - 1), 0) : null
    };
  }
  return { count, seed, stepSeconds, create, seedSprites, stats };
})();

if (typeof module !== 'undefined') module.exports = FlintSim;
