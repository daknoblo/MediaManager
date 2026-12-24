// Takes pictures of the demo with a Chromium browser, spoken to directly, so that no
// package is needed. Usage:
//
//   CHROME=/path/to/chrome node scripts/screenshots.mjs http://127.0.0.1:8099 docs/images [plan.json]
//
// A plan is a list of {name, path, width, height, locale, person, full, press}.
import { spawn } from 'node:child_process';
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const [base, out, planFile] = process.argv.slice(2);
if (!base || !out) {
  console.error('usage: node scripts/screenshots.mjs <address of the demo> <directory> [plan.json]');
  process.exit(2);
}
if (!['127.0.0.1', 'localhost'].includes(new URL(base).hostname)) {
  console.error('screenshots are only taken of the demo on this computer');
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

const browser = [
  process.env.CHROME,
  '/usr/bin/google-chrome',
  '/usr/bin/chromium',
  '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
  '/Applications/Chromium.app/Contents/MacOS/Chromium',
  '/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge',
].find((p) => p && existsSync(p));
if (!browser) {
  console.error('no Chromium browser found; set CHROME');
  process.exit(1);
}

const profile = mkdtempSync(join(tmpdir(), 'mediamanager-shots-'));
const child = spawn(
  browser,
  ['--headless=new', '--remote-debugging-port=0', `--user-data-dir=${profile}`, '--no-first-run', '--hide-scrollbars', '--disable-background-networking', '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost', 'about:blank'],
  { stdio: ['ignore', 'ignore', 'pipe'] },
);
let failed = false;
try {
  const address = await new Promise((resolve, reject) => {
    let text = '';
    const timer = setTimeout(() => reject(new Error('the browser did not start')), 30_000);
    child.on('exit', () => reject(new Error(`the browser ended: ${text}`)));
    child.stderr.on('data', (chunk) => {
      text += chunk;
      const found = /ws:\/\/\S+/.exec(text);
      if (found) {
        clearTimeout(timer);
        resolve(found[0]);
      }
    });
  });
  const socket = new WebSocket(address);
  await new Promise((resolve, reject) => {
    socket.onopen = resolve;
    socket.onerror = () => reject(new Error('the browser does not answer'));
  });
  let id = 0;
  const waiting = new Map();
  const listeners = new Set();
  socket.onmessage = ({ data }) => {
    const m = JSON.parse(data);
    if (m.id) {
      const { resolve, reject } = waiting.get(m.id);
      waiting.delete(m.id);
      if (m.error) reject(new Error(m.error.message));
      else resolve(m.result);
    } else {
      for (const l of listeners) l(m);
    }
  };
  const call = (method, params = {}, sessionId) =>
    new Promise((resolve, reject) => {
      waiting.set(++id, { resolve, reject });
      socket.send(JSON.stringify({ id, method, params, sessionId }));
    });
  mkdirSync(out, { recursive: true });
  await fetch(new URL('/downloads', base)); // somebody looks, so that the queue is asked for
  await new Promise((r) => setTimeout(r, 1500));
  for (const shot of plan) {
    const { browserContextId } = await call('Target.createBrowserContext');
    const { targetId } = await call('Target.createTarget', { url: 'about:blank', browserContextId });
    const { sessionId } = await call('Target.attachToTarget', { targetId, flatten: true });
    const page = (method, params) => call(method, params, sessionId);
    const problems = [];
    const listen = (m) => {
      if (m.sessionId !== sessionId) return;
      if (m.method === 'Runtime.exceptionThrown') problems.push(m.params.exceptionDetails.text);
      if (m.method === 'Log.entryAdded' && m.params.entry.level === 'error') problems.push(`${m.params.entry.text} ${m.params.entry.url ?? ''}`);
    };
    listeners.add(listen);
    const small = shot.width < 600;
    await page('Page.enable');
    await page('Runtime.enable');
    await page('Log.enable');
    await page('Emulation.setDeviceMetricsOverride', { width: shot.width, height: shot.height, deviceScaleFactor: small ? 2 : 1.5, mobile: small });
    for (const [name, value] of [['mm_demo_locale', shot.locale ?? 'en'], ['mm_demo_person', shot.person ?? 'admin@example.com']]) {
      await page('Network.setCookie', { name, value, url: base });
    }
    const loaded = new Promise((resolve) => {
      const l = (m) => {
        if (m.sessionId === sessionId && m.method === 'Page.loadEventFired') {
          listeners.delete(l);
          resolve();
        }
      };
      listeners.add(l);
    });
    const { errorText } = await page('Page.navigate', { url: base + shot.path });
    if (errorText) throw new Error(`${shot.path}: ${errorText}`);
    await loaded;
    const run = async (expression) => (await page('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })).result.value;
    if (shot.press) await run(`document.querySelector(${JSON.stringify(shot.press)})?.click()`);
    await run('Promise.all([...document.images].map((i) => { i.loading = "eager"; return i.complete ? 0 : new Promise((r) => { i.onload = i.onerror = r; }); })).then(() => new Promise((r) => setTimeout(r, 400)))');
    const size = await run('({ w: document.documentElement.scrollWidth, h: document.documentElement.scrollHeight, title: document.title })');
    if (size.w > shot.width) problems.push(`wider than the screen: ${size.w} instead of ${shot.width}`);
    const clip = shot.full ? { x: 0, y: 0, width: shot.width, height: Math.min(size.h, 6000), scale: 1 } : undefined;
    const { data } = await page('Page.captureScreenshot', { format: 'webp', quality: 82, captureBeyondViewport: Boolean(shot.full), ...(clip && { clip }) });
    writeFileSync(join(out, `${shot.name}.webp`), Buffer.from(data, 'base64'));
    console.log(`${shot.name}: ${size.title}${problems.map((p) => `\n  ${p}`).join('')}`);
    failed ||= problems.length > 0;
    listeners.delete(listen);
    await call('Target.disposeBrowserContext', { browserContextId });
  }
  await call('Browser.close').catch(() => {});
} finally {
  child.kill();
  await new Promise((resolve) => (child.exitCode === null && child.signalCode === null ? child.once('exit', resolve) : resolve()));
  rmSync(profile, { recursive: true, force: true, maxRetries: 5 });
}
process.exit(failed ? 1 : 0);
