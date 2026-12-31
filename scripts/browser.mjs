// Speaks to a Chromium browser directly, so that no package is needed. Only the demo on this
// computer is opened.
import { spawn } from 'node:child_process';
import { existsSync, mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const browsers = [
  process.env.CHROME,
  '/usr/bin/google-chrome',
  '/usr/bin/chromium',
  '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
  '/Applications/Chromium.app/Contents/MacOS/Chromium',
  '/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge',
];

// withBrowser calls work with a function that opens a page: open(view, use). A view is
// {path, width, height, scale, locale, person}. use gets {call, run, problems}: call speaks to
// the page, run evaluates an expression in it, problems are the errors it reported.
export async function withBrowser(base, options, work) {
  if (!['127.0.0.1', 'localhost'].includes(new URL(base).hostname)) throw new Error('only the demo on this computer is opened');
  const browser = browsers.find((p) => p && existsSync(p));
  if (!browser) throw new Error('no Chromium browser found; set CHROME');
  const profile = mkdtempSync(join(tmpdir(), 'mediamanager-browser-'));
  const child = spawn(
    browser,
    ['--headless=new', '--remote-debugging-port=0', `--user-data-dir=${profile}`, '--no-first-run', ...(options.scrollbars ? [] : ['--hide-scrollbars']), '--disable-background-networking', '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost', 'about:blank'],
    { stdio: ['ignore', 'ignore', 'pipe'] },
  );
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
    const open = async (view, use) => {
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
      const small = view.width < 600;
      await page('Page.enable');
      await page('Runtime.enable');
      await page('Log.enable');
      await page('Emulation.setDeviceMetricsOverride', { width: view.width, height: view.height, deviceScaleFactor: view.scale ?? (small ? 2 : 1.5), mobile: small });
      for (const [name, value] of [['mm_demo_locale', view.locale ?? 'en'], ['mm_demo_person', view.person ?? 'admin@example.com']]) {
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
      const { errorText } = await page('Page.navigate', { url: base + view.path });
      if (errorText) throw new Error(`${view.path}: ${errorText}`);
      await loaded;
      const run = async (expression) => (await page('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true })).result.value;
      try {
        return await use({ call: page, run, problems });
      } finally {
        listeners.delete(listen);
        await call('Target.disposeBrowserContext', { browserContextId });
      }
    };
    const result = await work(open);
    await call('Browser.close').catch(() => {});
    return result;
  } finally {
    child.kill();
    await new Promise((resolve) => (child.exitCode === null && child.signalCode === null ? child.once('exit', resolve) : resolve()));
    rmSync(profile, { recursive: true, force: true, maxRetries: 5 });
  }
}
