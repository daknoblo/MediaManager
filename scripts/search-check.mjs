// Types into the search of the header like a person and checks what the browser makes of it:
// keys, focus, what a screen reader is told, how often TMDB is asked, and that the header is as
// high as without the search. Usage:
//
//   CHROME=/path/to/chrome node scripts/search-check.mjs http://127.0.0.1:8099
import { withBrowser } from './browser.mjs';

const [base] = process.argv.slice(2);
if (!base) {
  console.error('usage: node scripts/search-check.mjs <address of the demo>');
  process.exit(2);
}
let checks = 0;
let failed = 0;
const wait = (ms) => new Promise((r) => setTimeout(r, ms));

await withBrowser(base, {}, async (open) => {
  const session = async (view, use) =>
    open(view, async ({ call, run, problems }) => {
      const check = async (what, expression) => {
        checks++;
        const got = await run(expression);
        if (got !== true) {
          failed++;
          console.error(`${view.path} (${view.locale ?? 'en'}, ${view.width}, ${view.person ?? 'admin'}): ${what}: ${JSON.stringify(got)}`);
        }
      };
      const key = async (name, text) => {
        await call('Input.dispatchKeyEvent', { type: 'keyDown', key: name, ...(text && { text }) });
        await call('Input.dispatchKeyEvent', { type: 'keyUp', key: name });
        await wait(40);
      };
      const type = async (text, pause = 30) => {
        for (const c of text) {
          await call('Input.insertText', { text: c });
          await wait(pause);
        }
      };
      await use({ call, run, check, key, type });
      if (problems.length) {
        failed++;
        console.error(`${view.path}: ${problems.join(', ')}`);
      }
    });
  const input = `document.getElementById('search-input')`;
  const panel = `document.getElementById('search-panel')`;
  const asked = (path) => `performance.getEntriesByType('resource').filter((e) => new URL(e.name).pathname === '${path}').length`;
  const active = `document.getElementById(${input}.getAttribute('aria-activedescendant'))`;

  await session({ path: '/gaps', width: 1280, height: 900 }, async ({ check, key, type, run }) => {
    await check('the field is not in the focus at first', `document.activeElement !== ${input}`);
    await key('/', '/');
    await check('/ leads to the field and is not written', `document.activeElement === ${input} && ${input}.value === ''`);
    await type('lanterns');
    await wait(1200);
    await check('suggestions are open', `!${panel}.hidden && ${input}.getAttribute('aria-expanded') === 'true' && ${panel}.querySelectorAll('[role=option]').length > 1`);
    await check('TMDB is asked once for a word', `${asked('/partials/search/more')} === 1 || ${asked('/partials/search/more')}`);
    await check('a screen reader hears how many there are', `/\\d/.test(document.querySelector('[data-search-status]').textContent)`);
    await check('every option has its own id', `new Set([...${panel}.querySelectorAll('[role=option]')].map((o) => o.id)).size === ${panel}.querySelectorAll('[role=option]').length`);
    await key('ArrowDown');
    await check('the first one is chosen', `${active} === ${panel}.querySelector('[role=option]') && ${active}.getAttribute('aria-selected') === 'true' && document.activeElement === ${input}`);
    await key('ArrowUp');
    await check('back in the field', `!${input}.hasAttribute('aria-activedescendant')`);
    await key('ArrowUp');
    await check('from the field to the last one', `${active}?.id === 'find-all'`);
    await key('Escape');
    await check('Escape closes and keeps the text', `${panel}.hidden && ${input}.getAttribute('aria-expanded') === 'false' && ${input}.value === 'lanterns'`);
    await key('ArrowDown');
    await check('an arrow opens it again', `!${panel}.hidden`);
    await key('Escape');
    await key('Escape');
    await check('another Escape empties it', `${input}.value === ''`);
    await type('a/b');
    await check('/ is an ordinary sign in a field', `${input}.value === 'a/b'`);
    await run(`document.getElementById('finding-search').focus()`);
    await check('leaving the field closes it', `${panel}.hidden`);
    await key('/', '/');
    await check('/ stays in other fields', `document.activeElement.id === 'finding-search'`);
  });
  await session({ path: '/', width: 1280, height: 900 }, async ({ check, key, type }) => {
    await key('/', '/');
    await type('paper lanterns');
    await wait(900);
    await key('ArrowDown');
    await key('Enter', '\r');
    await wait(1200);
    await check('Enter opens what is chosen', `location.pathname === '/title/tv/403'`);
  });
  await session({ path: '/', width: 1280, height: 900 }, async ({ check, key, type }) => {
    await key('/', '/');
    await type('lanterns', 5);
    await key('Enter', '\r');
    await wait(1200);
    await check('Enter without a choice shows all results', `location.pathname === '/search' && location.search === '?q=lanterns' && ${input}.value === 'lanterns' && document.querySelectorAll('[data-found-title]').length > 1`);
  });
  await session({ path: '/', width: 390, height: 844 }, async ({ check, key, type, run }) => {
    await check('the field is closed on phones', `${input}.offsetParent === null`);
    await run(`document.querySelector('[data-search-toggle]').click()`);
    await check('the symbol opens it', `${input}.offsetParent !== null && document.activeElement === ${input} && document.querySelector('[data-search-toggle]').getAttribute('aria-expanded') === 'true'`);
    await check('the letters are large enough not to zoom', `parseFloat(getComputedStyle(${input}).fontSize) >= 16`);
    await type('lanterns');
    await wait(900);
    await check('suggestions fit', `!${panel}.hidden && ${panel}.getBoundingClientRect().right <= innerWidth && document.documentElement.scrollWidth <= innerWidth`);
    await key('Escape');
    await key('Escape');
    await check('Escape closes it and returns to the symbol', `${input}.offsetParent === null && document.activeElement.hasAttribute('data-search-toggle')`);
    await run(`document.querySelector('[data-search-toggle]').click(); document.querySelector('#nav-menu summary').click()`);
    await wait(100);
    await check('the menu takes its place', `${input}.offsetParent === null && document.getElementById('nav-menu').open`);
  });
  for (const locale of ['de', 'en']) {
    for (const width of [320, 360, 390, 430, 600, 768, 900, 1024, 1440, 2560]) {
      for (const person of ['admin@example.com', 'user@example.com']) {
        await session({ path: '/calendar', width, height: 700, locale, person }, async ({ check }) => {
          await check('the header stays on one line and as high as it was', `(() => {
            const row = document.querySelector('header > div');
            const high = row.getBoundingClientRect().height;
            document.querySelectorAll('#site-search, .search-toggle').forEach((e) => { e.style.display = 'none'; });
            const before = row.getBoundingClientRect().height;
            return high === before || [high, before];
          })()`);
          await check('nothing in the header overlaps', `(() => {
            document.querySelectorAll('#site-search, .search-toggle').forEach((e) => { e.style.display = ''; });
            const parts = [...document.querySelectorAll('header > div > *, header > div > :last-child > *')].filter((e) => e.offsetParent && getComputedStyle(e).position !== 'absolute' && !e.querySelector('#site-search'));
            const boxes = [document.querySelector('header > div > :first-child'), ...parts.filter((e) => e.id === 'site-search'), ...document.querySelector('header > div > :last-child').children].filter((e) => e && e.offsetParent && e.offsetWidth && getComputedStyle(e).position !== 'absolute').map((e) => e.getBoundingClientRect());
            for (let i = 1; i < boxes.length; i++) if (boxes[i].left < boxes[i - 1].right - 1) return [i, boxes[i - 1].right, boxes[i].left];
            return boxes.length > 2;
          })()`);
          await check('the page is not wider than the window', `document.documentElement.scrollWidth <= innerWidth || document.documentElement.scrollWidth`);
        });
      }
    }
  }
});
console.log(`${checks} checks of the search, ${failed} problems`);
process.exit(failed ? 1 : 0);
