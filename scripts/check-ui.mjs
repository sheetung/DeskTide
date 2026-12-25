import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

const dir = process.argv[2] || 'internal/web';
const html = fs.readFileSync(path.join(dir, 'index.html'), 'utf8');
const jsFiles = ['stats-view.js', 'wave-chart.js', 'charts.js', 'desktop.js', '2048.js'];
const order = ['stats-view.js', 'wave-chart.js', 'charts.js', 'desktop.js', '2048.js'];
const locales = Object.fromEntries(['zh', 'en'].map(l => [l, JSON.parse(fs.readFileSync(path.join(dir, 'locales', l + '.json'), 'utf8'))]));

const ids = new Set([...html.matchAll(/\bid="([^"]+)"/g)].map(m => m[1]));
const htmlKeys = new Set([...html.matchAll(/data-i18n="([^"]+)"/g)].map(m => m[1]));
const labelKeys = new Set([...html.matchAll(/data-label="([^"]+)"/g)].map(m => m[1]));

let failed = false;
const fail = msg => { failed = true; console.log('FAIL', msg); };

for (const file of jsFiles) {
  const src = fs.readFileSync(path.join(dir, file), 'utf8');
  try { new vm.Script(src, { filename: file }); } catch (e) { fail(`${file} syntax: ${e.message}`); }
  for (const m of src.matchAll(/getElementById\(['"]([^'"]+)['"]\)/g)) {
    if (!ids.has(m[1])) fail(`${file} references missing id #${m[1]}`);
  }
  for (const m of src.matchAll(/querySelector(?:All)?\(['"]([^'"]+)['"]\)/g)) {
    const sel = m[1];
    if (/^#[\w-]+$/.test(sel) && !ids.has(sel.slice(1))) fail(`${file} references missing id ${sel}`);
  }
  for (const m of src.matchAll(/\bt\(['"]([\w.]+)['"]\)/g)) htmlKeys.add(m[1]);
}
for (const key of [...htmlKeys, ...labelKeys]) {
  for (const lang of ['zh', 'en']) {
    const parts = key.split('.');
    let v = locales[lang];
    for (const p of parts) v = v?.[p];
    if (typeof v !== 'string') fail(`locale ${lang} missing key ${key}`);
  }
}
for (const lang of ['zh', 'en']) {
  for (const key of labelKeys) if (!(key in locales[lang])) fail(`locale ${lang} missing data-label key ${key}`);
}
for (const file of ['app.css', 'stats-view.css', 'charts.css', '2048.css']) {
  const css = fs.readFileSync(path.join(dir, file), 'utf8');
  let depth = 0;
  for (const ch of css.replace(/\/\*[\s\S]*?\*\//g, '')) { if (ch === '{') depth++; else if (ch === '}') depth--; if (depth < 0) break; }
  if (depth !== 0) fail(`${file} unbalanced braces (${depth})`);
}
// Classic scripts share one global scope; compile them concatenated in load
// order so cross-file const/let collisions surface here rather than at runtime.
try {
  new vm.Script(order.map(f => fs.readFileSync(path.join(dir, f), 'utf8')).join('\n;\n'), { filename: 'bundle(all scripts)' });
} catch (e) {
  fail(`cross-script scope: ${e.message}`);
}

// Stage 3 contract: the statistics page is the default landing view, the
// sidebar exposes it first, and the four ranges exist. New parameterized
// usage endpoints must be used without the old no-argument forms.
for (const token of ['data-page="stats"', 'data-nav="stats"', 'data-range="today"', 'data-range="7d"', 'data-range="30d"', 'id="usageDailyChart"', 'id="usageRankingList"', 'id="usageTotalValue"', 'id="trackingHint"']) {
  if (!html.includes(token)) fail(`stats page missing ${token}`);
}
const desktop = fs.readFileSync(path.join(dir, 'desktop.js'), 'utf8');
if (!/page\s*=\s*\['overview','apps','settings'\]\s*\??.*stats/.test(desktop)) {
  fail('route() does not default to stats');
}
const charts = fs.readFileSync(path.join(dir, 'charts.js'), 'utf8');
if (!charts.includes('/api/app-usage?${') && !charts.includes('/api/app-usage/daily?')) {
  fail('charts.js does not call parameterized usage endpoints');
}
for (const src of [desktop, charts]) {
  if (src.includes("read('/api/app-usage')") || src.includes('read("/api/app-usage")')) {
    fail('charts.js still makes a no-argument usage call');
  }
}
if (!desktop.includes('data-range-i18n') || !desktop.includes('renderTracking')) {
  fail('desktop.js missing range i18n or tracking health rendering');
}
// Stage 4: app detail (sessions) lives on the primary stats view; settings
// put statistics/local data and activity detection ahead of reminder config.
for (const token of ['id="appDetailCard"', 'id="appSessionList"', 'id="appDetailClose"', 'data-range="30d"']) {
  if (!html.includes(token)) fail(`stage 4 stats detail missing ${token}`);
}
const settingsOrder = ['data-i18n="localData"', 'data-i18n="activitySettingsTitle"', 'data-i18n="settingsTitle"', 'data-i18n="notifications"', 'data-i18n="appearance"'].map((k) => html.indexOf(k));
for (let i = 1; i < settingsOrder.length; i++) {
  if (settingsOrder[i] <= settingsOrder[i - 1] || settingsOrder[i - 1] < 0) fail('settings order: statistics/data and activity must precede reminder/notifications');
}
if (!charts.includes('refreshAppSessions') || !charts.includes('/api/app-sessions?')) {
  fail('charts.js missing app session detail wiring');
}
// Run the classic bundle in a minimal VM to catch accidental top-level/IIFE scope
// breaks that plain syntax checks miss.
try {
  const sandbox = { window: {}, document: { addEventListener() {}, getElementById() { return null; }, querySelectorAll() { return []; }, documentElement: {} }, console, Intl, Date, Math, JSON, Map, WeakMap, Set, Number, String, Array, Object, Error, Promise, setTimeout, clearTimeout };
  sandbox.window.window = sandbox.window;
  vm.createContext(sandbox);
  for (const f of order) {
    if (f === 'charts.js' || f === 'stats-view.js') vm.runInContext(fs.readFileSync(path.join(dir, f), 'utf8'), sandbox, { filename: f });
  }
  for (const name of ['refreshUsageView', 'refreshAppSessions', 'dateRangeFor']) {
    if (typeof sandbox.window[name] !== 'function') fail(`charts.js did not export ${name} (scope regression)`);
  }
} catch (e) {
  fail(`charts runtime smoke: ${e.message}`);
}
console.log(failed ? 'UI CHECK FAILED' : `UI CHECK OK — ${ids.size} ids, ${htmlKeys.size} keys, ${jsFiles.length} scripts`);
process.exit(failed ? 1 : 0);
