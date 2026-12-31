// Opens every page of the demo and checks that header, menu and content have the same left and
// right edge, and that nothing sticks out sideways. Usage:
//
//   CHROME=/path/to/chrome node scripts/layout-check.mjs http://127.0.0.1:8099
//
// The pages are found by following links, one of each kind, so new pages are checked as well.
import { withBrowser } from './browser.mjs';

const [base] = process.argv.slice(2);
if (!base) {
  console.error('usage: node scripts/layout-check.mjs <address of the demo>');
  process.exit(2);
}
const widths = [390, 768, 1024, 1440, 2560];
const locales = ['de', 'en'];
const expected = ['/', '/gaps', '/users', '/profile', '/title/movie/#', '/files/#']; // or following links is broken

// Runs in the page.
function measure() {
  const found = [];
  const main = document.querySelector('main');
  const header = document.querySelector('header');
  const inner = (e) => {
    const r = e.getBoundingClientRect();
    const s = getComputedStyle(e);
    return [r.left + parseFloat(s.paddingLeft), r.right - parseFloat(s.paddingRight)];
  };
  const edges = main.getBoundingClientRect();
  const same = (name, [left, right]) => {
    if (Math.abs(left - edges.left) > 1 || Math.abs(right - edges.right) > 1) {
      found.push(`${name} goes from ${left} to ${right}, the content from ${edges.left} to ${edges.right}`);
    }
  };
  same('the header', inner(header));
  const menu = document.querySelector('.main-nav');
  if (menu && menu.offsetWidth) same('the menu', inner(menu));
  const root = document.documentElement;
  if (root.scrollWidth > root.clientWidth) found.push(`the page is ${root.scrollWidth} wide, the window ${root.clientWidth}`);

  // What scrolls or is cut off inside of something does not stick out.
  const contained = (e) => {
    for (let p = e.parentElement; p && p !== document.body; p = p.parentElement) {
      if (getComputedStyle(p).overflowX !== 'visible') return true;
      if (p === main || p === header) return false;
    }
    return false;
  };
  let left = Infinity;
  let right = -Infinity;
  for (const e of document.querySelectorAll('main *, header *, .main-nav *')) {
    const r = e.getBoundingClientRect();
    if (!r.width || !r.height || r.width <= 1 || getComputedStyle(e).position === 'fixed') continue;
    const band = r.left <= 1 && r.right >= root.clientWidth - 1; // from edge to edge of a small window
    const [from, to] = band ? inner(e) : [r.left, r.right];
    if ((from < edges.left - 1 || to > edges.right + 1) && !contained(e)) {
      found.push(`<${e.localName} class="${e.getAttribute('class') ?? ''}"> goes from ${r.left} to ${r.right}`);
    }
    if (main.contains(e)) {
      left = Math.min(left, r.left);
      right = Math.max(right, r.right);
    }
  }
  if (left > edges.left + 1 || right < edges.right - 1) found.push(`the content only fills ${left} to ${right} of ${edges.left} to ${edges.right}`);
  return { found: found.slice(0, 6), edges: [edges.left, edges.right] };
}

const kind = (path) => path.replace(/\d+/g, '#').replace(/#(-#)+/g, '#');
let failed = 0;
const complain = (text) => {
  failed++;
  console.error(text);
};
await withBrowser(base, { scrollbars: true }, async (open) => {
  const pages = new Map([['/', '/']]);
  for (const path of pages.values()) {
    const links = await open({ path, width: 1440, height: 900 }, ({ run }) =>
      run(`document.contentType === 'text/html' && document.querySelector('main') ? [...document.querySelectorAll('a[href^="/"]:not([download])')].map((a) => a.getAttribute('href')) : null`),
    );
    if (!links) {
      pages.set(kind(path), null);
      continue;
    }
    for (const link of links) {
      const next = new URL(link, base).pathname;
      if (!/^\/(static|export|auth|api|partials|posters?)\b|export$/.test(next) && !pages.has(kind(next))) pages.set(kind(next), next);
    }
  }
  const all = [...pages.values()].filter(Boolean);
  for (const p of expected) if (!pages.get(p)) complain(`${p} was not found by following links`);
  for (const width of widths) {
    let edges;
    for (const locale of locales) {
      for (const path of all) {
        await open({ path, width, height: 900, scale: 1, locale }, async ({ run }) => {
          const got = await run(`(${measure})()`);
          if (!got) return complain(`${path} (${locale}, ${width}): there is nothing to measure`);
          edges ??= got.edges;
          if (edges.some((e, i) => Math.abs(e - got.edges[i]) > 0.5)) got.found.push(`the page jumps: its edges are ${got.edges} instead of ${edges}`);
          if (got.found.length) complain(`${path} (${locale}, ${width}):\n  ${got.found.join('\n  ')}`);
        });
      }
    }
    console.log(`${width}: ${all.length} pages, content from ${edges[0]} to ${edges[1]}, ${Math.round(edges[1] - edges[0])} wide`);
  }
});
process.exit(failed ? 1 : 0);
