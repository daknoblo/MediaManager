// Takes pictures of the demo. Usage:
//
//   CHROME=/path/to/chrome node scripts/screenshots.mjs http://127.0.0.1:8099 docs/images [plan.json]
//
// A plan is a list of {name, path, width, height, locale, person, full, press, type}. type is
// written into whatever has the focus after that.
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { withBrowser } from './browser.mjs';

const [base, out, planFile] = process.argv.slice(2);
if (!base || !out) {
  console.error('usage: node scripts/screenshots.mjs <address of the demo> <directory> [plan.json]');
  process.exit(2);
}

const wide = { width: 1280, height: 800 };
const phone = { width: 390, height: 844 };
const user = 'user@example.com';
const plan = planFile
  ? JSON.parse(readFileSync(planFile, 'utf8'))
  : [
      { name: 'start', path: '/', ...wide, person: user },
      { name: 'title', path: '/title/movie/301', ...wide },
      { name: 'calendar', path: '/calendar', ...wide, person: user },
      { name: 'suggestions', path: '/suggestions', ...wide, person: user },
      { name: 'files', path: '/versions', ...wide },
      { name: 'intake', path: '/intake', ...wide },
      { name: 'comparison', path: '/intake/compare', ...wide },
      { name: 'changes', path: '/changes', ...wide },
      { name: 'improvements', path: '/improvements', ...wide },
      { name: 'downloads', path: '/downloads', ...wide },
      { name: 'start-phone', path: '/', ...phone, person: user },
      { name: 'intake-phone', path: '/intake', ...phone },
    ];

let failed = false;
mkdirSync(out, { recursive: true });
await fetch(new URL('/downloads', base)); // somebody looks, so that the queue is asked for
await new Promise((r) => setTimeout(r, 1500));
await withBrowser(base, {}, async (open) => {
  for (const shot of plan) {
    await open(shot, async ({ call, run, problems }) => {
      if (shot.press) await run(`document.querySelector(${JSON.stringify(shot.press)})?.focus() ?? 0; document.querySelector(${JSON.stringify(shot.press)})?.click()`);
      if (shot.type) {
        await call('Input.insertText', { text: shot.type });
        await new Promise((r) => setTimeout(r, 1200));
      }
      await run('Promise.all([...document.images].map((i) => { i.loading = "eager"; return i.complete ? 0 : new Promise((r) => { i.onload = i.onerror = r; }); })).then(() => new Promise((r) => setTimeout(r, 400)))');
      const size = await run('({ w: document.documentElement.scrollWidth, h: document.documentElement.scrollHeight, title: document.title })');
      if (size.w > shot.width) problems.push(`wider than the screen: ${size.w} instead of ${shot.width}`);
      const clip = shot.full ? { x: 0, y: 0, width: shot.width, height: Math.min(size.h, 6000), scale: 1 } : undefined;
      const { data } = await call('Page.captureScreenshot', { format: 'webp', quality: 82, captureBeyondViewport: Boolean(shot.full), ...(clip && { clip }) });
      writeFileSync(join(out, `${shot.name}.webp`), Buffer.from(data, 'base64'));
      console.log(`${shot.name}: ${size.title}${problems.map((p) => `\n  ${p}`).join('')}`);
      failed ||= problems.length > 0;
    });
  }
});
process.exit(failed ? 1 : 0);
