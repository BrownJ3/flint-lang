'use strict';

const FlintSprites = (() => {
  const source = `type Sprite
  x: Float
  y: Float
  vx: Float
  vy: Float
end

sprites = game List[Sprite](10000)

def init(x: Float, y: Float, vx: Float, vy: Float) -> Bool
  sprites.push(x, y, vx, vy)
end

each_frame do |dt|
  sprites.each do |sprite|
    var x = sprite.x + sprite.vx * dt
    var y = sprite.y + sprite.vy * dt
    if x < 0.0
      x = -x
      sprite.vx = -sprite.vx
    else
      if x > 1.0
        x = 2.0 - x
        sprite.vx = -sprite.vx
      end
    end
    if y < 0.0
      y = -y
      sprite.vy = -sprite.vy
    else
      if y > 1.0
        y = 2.0 - y
        sprite.vy = -sprite.vy
      end
    end
    sprite.x = x
    sprite.y = y
  end
end
`;

  let compiled;
  function create(compiler, simulation) {
    if (!compiled) {
      const { bytes, gameLists } = compiler.compileGame(source);
      compiled = { module: new WebAssembly.Module(bytes), layout: gameLists.get('sprites') };
    }
    const { module, layout } = compiled;
    const { init, frame, memory } = new WebAssembly.Instance(module).exports;
    const { count, seedSprites, stepSeconds } = simulation;
    seedSprites(count, (_, x, y, vx, vy) => {
      if (!init(x, y, vx, vy)) throw new Error('Flint sprite list is full.');
    });
    const x = new Float32Array(memory.buffer, layout.fields.get('x').offset, count);
    const y = new Float32Array(memory.buffer, layout.fields.get('y').offset, count);
    return {
      step() { frame(stepSeconds); },
      positions(output) {
        for (let i = 0; i < count; i++) {
          output[2 * i] = x[i];
          output[2 * i + 1] = y[i];
        }
      }
    };
  }
  return { create };
})();

if (typeof module !== 'undefined') module.exports = FlintSprites;
