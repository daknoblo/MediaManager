// Opens every area of the demo and checks that nothing touches the outline of its funnel while
// the tabs next to it, or the open one, are hovered, pressed or focused. Usage:
//
//   CHROME=/path/to/chrome node scripts/menu-check.mjs http://127.0.0.1:8099 [directory]
//
// With a directory, it keeps a picture of every overlap.
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { withBrowser } from './browser.mjs';

const [base, out] = process.argv.slice(2);
if (!base) {
  console.error('usage: node scripts/menu-check.mjs <address of the demo> [directory]');
  process.exit(2);
}
const scale = 2;
const clear = 1.5; // CSS pixels that have to stay free around the outline
const states = { hovered: ['hover'], pressed: ['hover', 'active'], focused: ['focus', 'focus-visible'] };

// Runs in the page. Compares a picture with the one of the resting menu, in which the outline is
// magenta, and counts what changed at all and what changed next to the outline.
async function compare(picture, reach) {
  const image = new Image();
  image.src = `data:image/png;base64,${picture}`;
  await image.decode();
  const canvas = document.createElement('canvas');
  const { width, height } = Object.assign(canvas, { width: image.width, height: image.height });
  const context = canvas.getContext('2d');
  context.drawImage(image, 0, 0);
  const now = context.getImageData(0, 0, width, height).data;
  if (!window.resting) {
    const outline = [];
    for (let i = 0; i < width * height; i++) {
      if (now[4 * i] - now[4 * i + 1] > 60 && now[4 * i + 2] - now[4 * i + 1] > 60) outline.push(i);
    }
    const near = new Uint8Array(width * height);
    for (const i of outline) {
      const [x, y] = [i % width, Math.floor(i / width)];
      for (let v = Math.max(0, y - reach); v <= Math.min(height - 1, y + reach); v++) {
        for (let u = Math.max(0, x - reach); u <= Math.min(width - 1, x + reach); u++) near[v * width + u] = 1;
      }
    }
    window.resting = { now, near };
    return { outline: outline.length };
  }
  let changed = 0;
  let touching = 0;
  for (let i = 0; i < width * height; i++) {
    if ([0, 1, 2].every((c) => Math.abs(now[4 * i + c] - window.resting.now[4 * i + c]) < 6)) continue;
    changed++;
    touching += window.resting.near[i];
  }
  return { changed, touching };
}

let failed = 0;
let checked = 0;
const complain = (text) => {
  failed++;
  console.error(text);
};
await withBrowser(base, {}, async (open) => {
  const areas = await open({ path: '/', width: 1440, height: 500 }, ({ run }) => run(`[...document.querySelectorAll('.area-tab')].map((a) => a.getAttribute('href'))`));
  for (const width of [768, 1024, 1440, 1920]) {
    for (const locale of ['de', 'en']) {
      for (const path of areas.slice(1)) {
        for (const counters of [true, false]) {
          await open({ path, width, height: 500, scale, locale }, async ({ call, run }) => {
            const where = `${path} (${locale}, ${width}, ${counters ? 'with' : 'without'} counters)`;
            const box = await run(`(() => {
              const sheet = document.styleSheets[0];
              const add = (rule) => sheet.insertRule(rule, sheet.cssRules.length);
              add('.main-nav { --line: #f0f !important; }');
              add('.main-nav * { transition: none !important; }');
              if (!${counters}) add('.main-nav .badge { display: none !important; }');
              const { x, y, width, height } = document.querySelector('.main-nav').getBoundingClientRect();
              return { x, y, width, height };
            })()`);
            const look = async () => {
              const { data } = await call('Page.captureScreenshot', { format: 'png', clip: { ...box, scale: 1 } });
              return { data, ...(await run(`(${compare})('${data}', ${Math.round(clear * scale)})`)) };
            };
            if (!(await look()).outline) return complain(`${where}: the outline was not found`);
            await call('DOM.enable');
            await call('CSS.enable');
            const { root } = await call('DOM.getDocument');
            const { nodeIds } = await call('DOM.querySelectorAll', { nodeId: root.nodeId, selector: '.area-tab' });
            const current = await run(`[...document.querySelectorAll('.area-tab')].findIndex((a) => a.matches('.area-tab-open'))`);
            if (current < 1) return complain(`${where}: no tab is open`);
            for (const [side, nodeId] of Object.entries({ left: nodeIds[current - 1], open: nodeIds[current], right: nodeIds[current + 1] })) {
              if (!nodeId) continue;
              for (const [state, forcedPseudoClasses] of Object.entries(states)) {
                await call('CSS.forcePseudoState', { nodeId, forcedPseudoClasses });
                const got = await look();
                await call('CSS.forcePseudoState', { nodeId, forcedPseudoClasses: [] });
                checked++;
                if (!got.changed && (state === 'focused' || side !== 'open')) complain(`${where}: ${side} tab ${state}: nothing to see`);
                if (!got.touching) continue;
                complain(`${where}: ${side} tab ${state}: ${got.touching} pixels at the outline of the funnel`);
                if (out) {
                  mkdirSync(out, { recursive: true });
                  writeFileSync(join(out, `${path.replace(/\W+/g, '')}-${locale}-${width}-${counters ? 'with' : 'without'}-${side}-${state}.png`), Buffer.from(got.data, 'base64'));
                }
              }
            }
          });
        }
      }
    }
  }
});
console.log(`${checked} states of the menu, ${failed} problems`);
process.exit(failed ? 1 : 0);
