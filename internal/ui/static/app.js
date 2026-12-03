// paasout ui: one page, nine steps. Every button runs a registry command through
// POST /api/run/<command> (the same Run the CLI and the MCP server call); progress arrives over
// GET /api/events. Secret values are typed only into the env-file form and the token field, and
// are never sent back to this page.

const STEPS = [
  ['source', 'Source'], ['analyze', 'Analyze'], ['target', 'Target'], ['secrets', 'Secrets'], ['plan', 'Plan'],
  ['approve', 'Approve'], ['deploy', 'Deploy'], ['preview', 'Preview'], ['cutover', 'Cutover'],
];
const SCREENS = STEPS.map(s => s[0]);
const KINDS = {
  'digitalocean-app-platform': 'App Platform', heroku: 'Heroku', render: 'Render', railway: 'Railway',
  'fly-io': 'Fly.io', vercel: 'Vercel', compose: 'Docker Compose',
};
const FEATURES = [
  ['backups', 'Nightly database backups', 'Dumps each database on the server, 7 days kept'],
  ['deploy-on-push', 'Deploy on push', 'Redeploys when the branch moves, as the platform did'],
  ['volumes', 'Persistent volumes', 'Keeps data directories across deploys'],
  ['security-updates', 'Security updates', 'Automatic updates and key-only SSH on new servers'],
];
const $app = document.getElementById('app');

let info = { demo: false };
let S = fresh();
let busy = {};
let sources = null;
let targets = null;
let toastTimer = 0;

function fresh() {
  return {
    screen: 'source', reached: 0,
    source: { mode: 'file', ref: '', platform: 'do', apps: [], tokenSet: false },
    report: null, keep: [], dbMove: null,
    target: { mode: 'new', provider: 'digitalocean', region: '', size: '', host: '', server: '', name: '', runtime: 'compose', skip: [], current_cost: 0 },
    sizes: [], env: { mode: 'existing', file: '', keys: [], written: false }, missing: null,
    plan: null, planFile: '', approved: false, readPlan: false,
    run: null, outcome: null, verify: null,
    oldStopped: false, cutoverApproved: false, cutoverRun: null, cutover: null, share: '',
    servers: null, serverDetails: {}, panel: false, error: null,
  };
}

/* ---------- DOM ---------- */

function h(tag, props, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === null || v === undefined || v === false) continue;
    if (k === 'class') el.className = v;
    else if (k === 'text') el.textContent = v;
    else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'value') el.value = v;
    else if (k === 'checked') el.checked = !!v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  for (const kid of kids.flat(Infinity)) {
    if (kid === null || kid === undefined || kid === false) continue;
    el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return el;
}

const svgNS = 'http://www.w3.org/2000/svg';
function logo() {
  const svg = document.createElementNS(svgNS, 'svg');
  svg.setAttribute('viewBox', '0 0 64 64');
  svg.setAttribute('aria-hidden', 'true');
  const rect = document.createElementNS(svgNS, 'rect');
  for (const [k, v] of Object.entries({ width: 64, height: 64, rx: 14, fill: '#75F269' })) rect.setAttribute(k, v);
  const path = document.createElementNS(svgNS, 'path');
  for (const [k, v] of Object.entries({ d: 'M19 45 L44 20 M24 20 H44 V40', fill: 'none', stroke: '#110C09', 'stroke-width': 8 })) path.setAttribute(k, v);
  svg.append(rect, path);
  return svg;
}

/* ---------- helpers ---------- */

const usd = v => (v == null ? '' : Number.isInteger(v) ? `$${v}` : `$${v.toFixed(2)}`);
const gb = mb => `${(mb / 1024).toFixed(1).replace(/\.0$/, '')} GB`;
const kindName = k => KINDS[k] || k;
const PROVIDERS = { digitalocean: 'DigitalOcean', hetzner: 'Hetzner', vultr: 'Vultr', linode: 'Linode', lightsail: 'Lightsail', scaleway: 'Scaleway', ssh: 'SSH' };
const provName = p => PROVIDERS[p] || p;
const plural = (n, one, many) => `${n} ${n === 1 ? one : many || one + 's'}`;
const num = n => Number(n).toLocaleString('en-US');
const timeOf = t => { const d = new Date(t); return isNaN(d) ? '' : d.toTimeString().slice(0, 8); };

function badge(kind, text) { return h('span', { class: `badge b-${kind}` }, text || kind); }

function save() {
  try { sessionStorage.setItem('paasout-ui', JSON.stringify(S)); } catch (_) { /* full or blocked */ }
}

function toast(msg) {
  clearTimeout(toastTimer);
  document.querySelector('.toast')?.remove();
  document.body.append(h('div', { class: 'toast', role: 'status' }, msg));
  toastTimer = setTimeout(() => document.querySelector('.toast')?.remove(), 2200);
}

async function copy(text) {
  try { await navigator.clipboard.writeText(text); toast('Copied'); } catch (_) { toast('Copy failed: select the text instead'); }
}

/* ---------- API ---------- */

async function post(url, body) {
  const r = await fetch(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body || {}), credentials: 'same-origin' });
  if (r.status === 403) throw new Error('This page is no longer signed in: open the address `paasout ui` printed in your terminal.');
  return r.json();
}

// api runs one command; it answers {result} or {error} (the command's structured Error).
async function api(command, input) {
  busy[command] = true;
  render();
  try {
    const j = await post('/api/run/' + command.replace(/ /g, '_'), input);
    if (j.ok === false && j.error) return { error: j.error };
    return { result: j };
  } catch (e) {
    return { error: { code: 'UI_OFFLINE', message: e.message.includes('signed in') ? e.message : 'The UI server stopped answering. Is `paasout ui` still running in your terminal?' } };
  } finally {
    busy[command] = false;
    render();
  }
}

// streaming runs fn with the progress stream open: it connects first (so no event is missed),
// and closes when fn ends, so an idle page holds no connection open.
async function streaming(fn) {
  const es = new EventSource('/api/events?replay=0');
  es.onmessage = e => {
    let m;
    try { m = JSON.parse(e.data); } catch (_) { return; }
    for (const run of [S.run, S.cutoverRun]) {
      if (!run || run.status !== 'running' || run.command !== m.command) continue;
      if (m.type === 'event' && m.event) run.events.push(m.event);
    }
    if (m.type === 'event' && m.command === 'plan' && busy.plan) S.planProgress = m.event.message;
    schedule();
  };
  await new Promise(resolve => { es.onopen = resolve; es.onerror = resolve; setTimeout(resolve, 2000); });
  try { return await fn(); } finally { es.close(); }
}

/* ---------- state ---------- */

let pending = false;
function schedule() {
  if (pending) return;
  pending = true;
  requestAnimationFrame(() => { pending = false; render(); });
}

function go(screen) {
  S.screen = screen;
  S.error = null;
  S.reached = Math.max(S.reached, SCREENS.indexOf(screen));
  const path = (info.demo ? '/demo/' : '/') + screen;
  if (location.pathname !== path) history.pushState(null, '', path);
  save();
  render();
  window.scrollTo(0, 0);
}

function componentNames() { return (S.report?.components || []).map(c => c.name); }
function databaseNames() { return (S.report?.databases || []).map(d => d.name); }
function dbMoves() { return S.dbMove || []; }
function keptComponents() { return S.keep.filter(k => componentNames().includes(k)); }

// planKeep is --keep for plan: kept components, and with --databases move, the databases that stay.
function planKeep() {
  const keep = keptComponents();
  if (dbMoves().length) for (const d of databaseNames()) if (!dbMoves().includes(d)) keep.push(d);
  return keep;
}

function analyzeInput(extra) {
  const input = { source: S.source.ref };
  const keep = keptComponents();
  if (keep.length) input.keep = keep;
  if (S.target.current_cost > 0) input.current_cost = Number(S.target.current_cost);
  if (S.env.file) input.env_file = S.env.file;
  return Object.assign(input, extra || {});
}

function planInput() {
  const t = S.target;
  const input = { source: S.source.ref, runtime: t.runtime || 'compose' };
  if (t.mode === 'new') {
    input.new = true;
    input.provider = t.provider;
    if (t.region) input.region = t.region;
    if (t.size) input.size = t.size;
    if (t.server) input.server = t.server;
  } else if (t.mode === 'host') {
    input.host = t.host;
    if (t.server) input.server = t.server;
  } else {
    input.server = t.server;
  }
  if (t.name) input.name = t.name;
  if (S.env.file) input.env_file = S.env.file;
  if (t.current_cost > 0) input.current_cost = Number(t.current_cost);
  if (dbMoves().length) input.databases = 'move';
  const keep = planKeep();
  if (keep.length) input.keep = keep;
  if (t.skip.length) input.skip = t.skip;
  return input;
}

/* ---------- actions ---------- */

async function doAnalyze(ref) {
  if (ref !== undefined) S.source.ref = ref;
  if (!S.source.ref) { S.error = { code: 'MISSING_INPUT', message: 'Enter a spec file, a repo folder or a reference such as do:<app>.' }; render(); return; }
  const { result, error } = await api('analyze', analyzeInput());
  if (error) { S.error = error; render(); return; }
  S.report = result.data;
  S.missing = result.data.missing_secrets || [];
  if (S.dbMove === null) S.dbMove = [];
  if (S.screen === 'source') go('analyze'); else { save(); render(); }
}

async function setToken(env, value) {
  const j = await post('/api/token', { env, value });
  if (j.ok === false) { S.error = j.error; return false; }
  S.source.tokenSet = j.set;
  return true;
}

async function listApps() {
  const src = platformSources().find(s => s.prefix === S.source.platform);
  const tok = document.getElementById('tok');
  if (tok && tok.value && src) {
    if (!(await setToken(src.token_env[0], tok.value))) { render(); return; }
    tok.value = '';
  }
  const { result, error } = await api('sources apps', { source: S.source.platform });
  if (error) { S.error = error; render(); return; }
  S.source.apps = result.data || [];
  save(); render();
}

async function doCheckEnv() {
  const el = document.getElementById('envpath');
  if (el) S.env.file = el.value.trim();
  if (!S.env.file) { S.error = { code: 'MISSING_INPUT', message: 'Enter the path of your env file.' }; render(); return; }
  const { result, error } = await api('analyze', analyzeInput({ env_file: S.env.file }));
  if (error) { S.error = error; render(); return; }
  S.error = null;
  S.report = result.data;
  S.missing = result.data.missing_secrets || [];
  save(); render();
}

async function doWriteEnv() {
  const path = document.getElementById('newpath')?.value.trim();
  const values = {};
  for (const el of document.querySelectorAll('input[data-secret]')) if (el.value) values[el.dataset.secret] = el.value;
  busy.envfile = true; render();
  let j;
  try { j = await post('/api/env-file', { path, values }); } finally { busy.envfile = false; }
  if (j.ok === false) { S.error = j.error; render(); return; }
  for (const el of document.querySelectorAll('input[data-secret]')) el.value = '';
  S.env = { mode: 'existing', file: j.path, keys: j.keys, written: true };
  await doCheckEnv();
}

async function doPlan() {
  S.planProgress = '';
  const { result, error } = await streaming(() => api('plan', planInput()));
  if (error) { S.error = error; render(); return; }
  S.plan = result.data.plan;
  S.planFile = result.data.plan_file;
  S.approved = false;
  S.readPlan = false;
  go('plan');
}

async function doApprove() {
  const { error } = await api('approve', { plan: S.planFile });
  if (error) { S.error = error; render(); return; }
  S.approved = true;
  go('deploy');
  doApply();
}

async function doApply() {
  S.run = { command: 'apply', status: 'running', events: [], error: null };
  render();
  const { result, error } = await streaming(() => api('apply', { plan: S.planFile }));
  if (error) { S.run.status = 'error'; S.run.error = error; save(); render(); return; }
  S.run.status = 'ok';
  S.outcome = result.data;
  save(); render();
}

async function doVerify() {
  const o = S.outcome || {};
  const { result, error } = await api('verify', { app: o.app || S.plan?.app, server: o.server || S.plan?.target?.server });
  if (error) { S.error = error; render(); return; }
  S.verify = result.data;
  save(); render();
}

async function doCutover() {
  if (!S.cutoverApproved) {
    const { error } = await api('approve', { plan: S.planFile, cutover: true });
    if (error) { S.error = error; render(); return; }
    S.cutoverApproved = true;
  }
  S.cutoverRun = { command: 'cutover', status: 'running', events: [], error: null };
  render();
  const { result, error } = await streaming(() => api('cutover', { plan: S.planFile }));
  if (error) { S.cutoverRun.status = 'error'; S.cutoverRun.error = error; save(); render(); return; }
  S.cutoverRun.status = 'ok';
  S.cutover = result.data;
  const sv = await api('savings', { plan: S.planFile });
  if (sv.result?.data?.share) S.share = sv.result.data.share;
  save(); render();
}

async function openServers() {
  S.panel = true;
  render();
  if (!S.servers) {
    const { result, error } = await api('servers list', {});
    S.servers = error ? [] : result.data || [];
    if (error) S.error = error;
    render();
  }
}

async function inspect(name) {
  const { result, error } = await api('servers inspect', { name });
  if (error) { S.error = error; render(); return; }
  S.serverDetails[name] = result.data;
  render();
}

function platformSources() {
  const seen = new Set();
  return (sources || []).filter(s => s.prefix && s.token_env?.length && !seen.has(s.prefix) && seen.add(s.prefix));
}

/* ---------- chrome ---------- */

function topBar() {
  const p = S.plan, r = S.report;
  const route = r ? h('span', { class: 'route' },
    h('b', {}, r.app), h('span', {}, kindName(r.source?.kind)),
    p ? [h('span', { class: 'arr' }, '→'), h('b', {}, p.target.server), h('span', {}, p.runtime)] : null) : null;
  const theme = document.documentElement.dataset.theme || (matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light');
  return h('header', { class: 'top' }, h('div', { class: 'top-in' },
    h('a', { class: 'brand', href: info.demo ? '/demo/source' : '/', 'aria-label': 'PaaSOut' }, logo(), 'PaaS', h('span', { class: 'out' }, 'Out')),
    h('span', { class: 'tag wide-only' }, 'migrate'),
    info.demo ? h('span', { class: 'tag demo', title: 'Example data: nothing runs and nothing changes' }, 'DEMO') : null,
    route,
    h('span', { class: 'sp' }),
    h('button', { class: 'btn-ghost', type: 'button', onclick: openServers }, h('span', { class: 'wide-only' }, 'Apps on my servers'), h('span', { class: 'narrow-only' }, 'Servers'), S.servers ? h('span', { class: 'n' }, String(S.servers.length)) : null),
    h('button', { class: 'btn-ghost', type: 'button', 'aria-label': 'Switch between light and dark', onclick: toggleTheme }, theme === 'light' ? 'Dark' : 'Light'),
  ));
}

function toggleTheme() {
  const cur = document.documentElement.dataset.theme || (matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light');
  const next = cur === 'dark' ? 'light' : 'dark';
  document.documentElement.dataset.theme = next;
  try { localStorage.setItem('paasout-theme', next); } catch (_) { /* private mode */ }
  render();
}

function stepper() {
  const cur = SCREENS.indexOf(S.screen);
  return h('nav', { class: 'steps', 'aria-label': 'Steps' }, h('ol', {}, STEPS.map(([id, label], i) => {
    const done = i < cur || (i <= S.reached && i !== cur);
    const cls = 'step' + (i === cur ? ' cur' : done ? ' done' : '');
    return h('li', {}, h('button', { class: cls, type: 'button', 'aria-current': i === cur ? 'step' : null, disabled: !done && i !== cur, onclick: done ? () => go(id) : null },
      h('span', { class: 'dot', 'aria-hidden': 'true' }, done ? '✓' : ''),
      h('span', { class: 'no' }, String(i + 1).padStart(2, '0')),
      h('span', { class: 'lbl' }, label)));
  })));
}

function rail() {
  const r = S.report, p = S.plan, t = S.target;
  const rows = [];
  const add = (k, v, mono) => v && rows.push(h('div', {}, h('dt', {}, k), h('dd', { class: mono ? 'm' : null }, v)));
  add('App', r?.app);
  add('From', r ? `${kindName(r.source?.kind)}${r.region ? ' · ' + r.region : ''}` : S.source.ref, !r);
  if (p) add('To', `${p.target.server}${p.target.new ? ` (new ${provName(p.target.provider)} ${p.target.size})` : p.target.host ? ` (${p.target.host})` : ''}`);
  else if (r) add('To', t.mode === 'new' ? `a new ${provName(t.provider)} server` : t.mode === 'host' ? t.host || 'a server over SSH' : t.server || 'one of your servers');
  if (r) add('Runtime', p?.runtime || t.runtime);
  const cur = p?.savings?.current?.monthly_usd || r?.current_cost?.monthly_usd || (t.current_cost > 0 ? Number(t.current_cost) : 0);
  if (cur && r) add('Today', `${usd(cur)}/month`);
  if (p?.savings) add('After', `${usd(p.savings.new_monthly_usd)}/month`);
  else if (p?.target?.monthly_usd) add('After', `${usd(p.target.monthly_usd)}/month for the server`);
  if (S.env.file) add('Env file', S.env.file.split('/').pop(), true);
  if (p) add('Plan', p.plan_id, true);
  if (p) add('Approval', S.approved ? 'approved by you' : 'not approved yet');
  if (S.cutover) add('Cutover', 'done: change DNS');
  return h('aside', { class: 'rail', 'aria-label': 'This migration' },
    h('h2', {}, 'This migration'),
    rows.length ? h('dl', { class: 'kv' }, rows) : h('p', { class: 'muted small' }, 'Pick an app to start.'),
    h('div', { class: 'safe' }, h('div', { class: 'label' }, 'Safe by default'), h('ul', {},
      h('li', {}, 'Reading and planning change nothing.'),
      h('li', {}, 'Nothing is created until you approve the plan.'),
      h('li', {}, 'The old app stays up until you switch DNS.'),
      h('li', {}, 'Secret values never reach this page.'))));
}

function errorBox(e, retry) {
  if (!e) return null;
  return h('div', { class: 'err', role: 'alert' },
    h('div', { class: 'c' }, e.code || 'ERROR'),
    h('div', { class: 'm' }, e.message),
    e.hint ? h('div', { class: 'h' }, h('b', {}, 'Fix'), e.hint) : null,
    e.retry_command ? h('div', { class: 'h then' }, h('b', {}, 'Then'), h('code', {}, e.retry_command)) : null,
    retry ? h('div', { class: 'row' }, h('button', { class: 'btn sm', type: 'button', onclick: retry }, 'Retry')) : null);
}

function head(n, eyebrow, title, lead) {
  return h('div', { class: 'head' },
    h('div', { class: 'eyebrow' }, `Step ${n} of 9${eyebrow ? ' · ' + eyebrow : ''}`),
    h('h1', {}, title),
    lead ? h('p', { class: 'lead' }, lead) : null);
}

function card(title, extra, ...body) {
  return h('section', { class: 'card' }, h('div', { class: 'ch' }, h('h2', {}, title), h('span', { class: 'sp' }), extra), body);
}

function loading(what) { return h('span', { class: 'loading' }, what); }

/* ---------- 1. Source ---------- */

function screenSource() {
  const mode = S.source.mode;
  const seg = h('div', { class: 'seg', role: 'group', 'aria-label': 'Where the app is' },
    h('button', { type: 'button', 'aria-pressed': String(mode === 'file'), onclick: () => { S.source.mode = 'file'; render(); } }, 'Spec file or repo'),
    h('button', { type: 'button', 'aria-pressed': String(mode === 'platform'), onclick: () => { S.source.mode = 'platform'; render(); } }, 'From a platform account'));
  let body;
  if (mode === 'file') {
    body = [
      h('section', { class: 'card' }, h('div', { class: 'cb stack' },
        h('label', { class: 'field' }, h('span', {}, 'Spec file, repo folder or reference'),
          h('div', { class: 'inline' },
            h('input', { id: 'src', type: 'text', class: 'mono', value: S.source.ref, placeholder: '.do/app.yaml   ~/code/shop   do:<app>', spellcheck: 'false', autocomplete: 'off',
              oninput: e => { S.source.ref = e.target.value; }, onkeydown: e => { if (e.key === 'Enter') doAnalyze(); } }),
            h('button', { class: 'btn primary', type: 'button', disabled: busy.analyze, onclick: () => doAnalyze() }, busy.analyze ? 'Reading...' : 'Analyze')),
          h('small', {}, 'Read-only: analyze reads the file and changes nothing anywhere.')))),
      card('What PaaSOut reads', h('span', { class: 'muted small' }, 'paasout sources'),
        sources ? h('table', { class: 'tbl resp' }, h('thead', {}, h('tr', {}, h('th', {}, 'Platform'), h('th', {}, 'Pass'))),
          h('tbody', {}, sources.map(s => h('tr', {}, h('td', {}, s.title), h('td', { class: 'm wide' }, s.refs.join('   ')))))) : h('div', { class: 'cb' }, loading('Loading'))),
    ];
  } else {
    const plats = platformSources();
    const src = plats.find(s => s.prefix === S.source.platform) || plats[0];
    body = [
      h('section', { class: 'card' }, h('div', { class: 'cb stack' },
        h('div', { class: 'grid2' },
          h('label', { class: 'field' }, h('span', {}, 'Platform'),
            h('select', { onchange: e => { S.source.platform = e.target.value; S.source.apps = []; S.source.tokenSet = false; render(); } },
              plats.map(s => h('option', { value: s.prefix, selected: s.prefix === S.source.platform ? 'selected' : null }, s.title.replace(/ \(API\)$/, ''))))),
          h('label', { class: 'field' }, h('span', {}, 'Token ', src ? h('code', { class: 'muted' }, src.token_env[0]) : null),
            h('input', { id: 'tok', type: 'password', autocomplete: 'off', placeholder: S.source.tokenSet ? 'set for this session' : 'paste a read-only token' }),
            h('small', {}, 'Set for this paasout process only: never saved, never shown again.'))),
        src?.token_help ? h('p', { class: 'muted small' }, src.token_help) : null,
        h('div', { class: 'row' }, h('button', { class: 'btn primary', type: 'button', disabled: busy['sources apps'], onclick: listApps }, busy['sources apps'] ? 'Listing...' : 'List apps'),
          S.source.tokenSet ? badge('ok', 'token set') : null))),
      S.source.apps?.length ? card('Apps in this account', h('span', { class: 'muted small' }, plural(S.source.apps.length, 'app')),
        h('table', { class: 'tbl resp' }, h('thead', {}, h('tr', {}, h('th', {}, 'App'), h('th', {}, 'Reference'), h('th', {}, ''))),
          h('tbody', {}, S.source.apps.map(a => h('tr', {},
            h('td', {}, h('b', {}, a.name), a.detail ? h('span', { class: 'sub' }, a.detail) : null),
            h('td', { class: 'm' }, a.ref),
            h('td', { class: 'r' }, h('button', { class: 'btn sm', type: 'button', onclick: () => doAnalyze(a.ref) }, 'Analyze →'))))))) : null,
    ];
  }
  return [head(1, 'read-only', 'Which app are we moving?', 'Point PaaSOut at the app’s spec file or repo, or list the apps in a platform account. Nothing changes until you approve a plan.'),
    h('div', {}, seg), errorBox(S.error), body];
}

/* ---------- 2. Analyze ---------- */

function screenAnalyze() {
  const r = S.report;
  if (!r) return [head(2, '', 'Analyze'), h('p', { class: 'muted' }, 'Pick an app first.')];
  const counts = r.counts || {};
  const moving = (r.placement || []).filter(p => p.type === 'component' && !S.keep.includes(p.name)).length;
  const comps = (r.placement || []).filter(p => p.type === 'component').length;
  const cost = r.current_cost;
  const stats = h('div', { class: 'grid3' },
    h('div', { class: 'stat' }, h('span', { class: 'label' }, 'Moving'), h('span', { class: 'v' }, `${moving} of ${comps}`), h('span', { class: 's' }, `components; ${plural(dbMoves().length, 'database')} too`)),
    h('div', { class: 'stat' }, h('span', { class: 'label' }, 'Secrets'), h('span', { class: 'v' }, String((r.secret_keys || []).length)), h('span', { class: 's' }, 'values to supply (names below)')),
    counts.blocker
      ? h('div', { class: 'stat' }, h('span', { class: 'label' }, 'Blockers'), h('span', { class: 'v st-bad' }, String(counts.blocker)), h('span', { class: 's' }, `to fix first; ${plural(counts.warning || 0, 'warning')}`))
      : h('div', { class: 'stat' }, h('span', { class: 'label' }, 'Warnings'), h('span', { class: 'v' }, String(counts.warning || 0)), h('span', { class: 's' }, `no blockers; ${counts.info || 0} handled for you`)),
    h('div', { class: 'stat' }, h('span', { class: 'label' }, 'Today'), h('span', { class: 'v' }, cost ? usd(cost.monthly_usd) : 'unknown'), h('span', { class: 's' }, cost ? `a month (${cost.basis}${cost.partial ? ', partial' : ''})` : 'enter your bill on Target')));

  const rows = (r.placement || []).map(p => {
    const isDB = p.type === 'database';
    const moves = isDB ? dbMoves().includes(p.name) : !S.keep.includes(p.name);
    const set = mv => {
      if (isDB) S.dbMove = mv ? [...new Set([...dbMoves(), p.name])] : dbMoves().filter(n => n !== p.name);
      else { S.keep = mv ? S.keep.filter(n => n !== p.name) : [...S.keep, p.name]; doAnalyze(); }
      save(); render();
    };
    const detail = isDB ? (moves ? 'recreated on the server; data copied and checked table by table' : 'stays where it is; the server connects to it') : p.detail;
    return h('tr', { class: moves ? null : 'kept' },
      h('td', { class: 'm' }, p.name),
      h('td', {}, badge(isDB ? 'info' : 'read', p.kind)),
      h('td', { class: 'wide' }, detail),
      h('td', { class: 'r' }, h('div', { class: 'seg sm', role: 'group', 'aria-label': `${p.name}: move or stay` },
        h('button', { type: 'button', class: 'mv', 'aria-pressed': String(moves), onclick: () => set(true) }, 'Move'),
        h('button', { type: 'button', 'aria-pressed': String(!moves), onclick: () => set(false) }, 'Stay'))));
  });

  const bySev = sev => (r.gotchas || []).filter(g => g.severity === sev);
  const finding = g => h('div', { class: 'find' }, badge(g.severity), h('div', { class: 't' }, g.title), h('div', { class: 'd' }, g.detail), g.fix ? h('div', { class: 'fix' }, h('b', {}, 'Fix'), g.fix) : null);
  const info = bySev('info');
  const missing = new Set(S.missing || r.missing_secrets || []);
  return [
    head(2, 'read-only', r.app, `${kindName(r.source?.kind)}${r.region ? ' in ' + r.region : ''}: ${plural((r.components || []).length, 'component')}, ~${gb(r.memory_mb)} RAM. A server for it alone needs about ${gb(r.suggested_server_memory_mb)}.`),
    errorBox(S.error), stats,
    card('What moves and what stays', h('span', { class: 'muted small' }, busy.analyze ? 'updating...' : 'file storage (Spaces, S3) always stays'),
      h('table', { class: 'tbl resp' }, h('thead', {}, h('tr', {}, h('th', {}, 'Part'), h('th', {}, 'Kind'), h('th', {}, 'What happens'), h('th', { class: 'r' }, ''))), h('tbody', {}, rows)),
      r.domains?.length ? h('div', { class: 'cb row small' }, h('span', { class: 'label' }, 'Domains'), h('span', { class: 'chips' }, r.domains.map(d => h('span', { class: 'chip' }, d)))) : null),
    card('Gotchas', h('span', { class: 'muted small' }, 'what the platform did silently'),
      h('div', { class: 'sev' }, [...bySev('blocker'), ...bySev('warning')].map(finding)),
      info.length ? h('details', { class: 'more' }, h('summary', {}, `${plural(info.length, 'more')} handled automatically or for your information`), h('div', { class: 'sev' }, info.map(finding))) : null),
    card('Secrets the app needs', h('span', { class: 'muted small' }, 'names only'),
      h('div', { class: 'cb stack' }, h('div', { class: 'chips' }, (r.secret_keys || []).map(k => h('span', { class: 'chip ' + (missing.has(k) ? 'missing' : 'have') }, k))),
        h('p', { class: 'muted small' }, 'You supply the values in an env file on the Secrets step. They go from that file to the server and never reach this page.'))),
    h('div', { class: 'actions-bar' },
      h('button', { class: 'btn primary', type: 'button', disabled: (counts.blocker || 0) > 0, onclick: () => { loadTargets(); go('target'); } }, 'Choose where it goes →'),
      (counts.blocker || 0) > 0 ? h('span', { class: 'muted small' }, 'Fix the blockers first, then analyze again.') : null),
  ];
}

/* ---------- 3. Target ---------- */

async function loadTargets() {
  if (!targets) {
    const { result } = await api('targets', {});
    targets = result?.data || { runtimes: [], providers: [] };
  }
  if (!S.servers) {
    const { result } = await api('servers list', {});
    S.servers = result?.data || [];
  }
  render();
}

function choice(pressed, onclick, title, desc, extra) {
  return h('button', { class: 'choice', type: 'button', 'aria-pressed': String(!!pressed), onclick }, h('span', { class: 't' }, title), desc ? h('span', { class: 'd' }, desc) : null, extra);
}

function screenTarget() {
  const t = S.target, r = S.report;
  if (!targets) loadTargets();
  const set = (k, v) => { t[k] = v; save(); render(); };
  const servers = S.servers || [];
  const provs = targets?.providers || [];
  const where = h('div', { class: 'choices' },
    choice(t.mode === 'new', () => set('mode', 'new'), 'A new server', 'PaaSOut creates it at a cloud provider, sized for the app'),
    choice(t.mode === 'host', () => set('mode', 'host'), 'A server you have', 'Any Linux server you can ssh into'),
    choice(t.mode === 'server', () => set('mode', 'server'), 'One of your PaaSOut servers', servers.length ? `${plural(servers.length, 'server')}, next to the apps already there` : 'None yet'));
  let detail;
  if (t.mode === 'new') {
    const need = r ? Math.max(r.suggested_server_memory_mb + 1024 * dbMoves().length, 2048) : 2048;
    detail = h('div', { class: 'stack' },
      h('div', { class: 'grid2' },
        h('label', { class: 'field' }, h('span', {}, 'Provider'), h('select', { onchange: e => set('provider', e.target.value) },
          (provs.length ? provs : [{ name: 'digitalocean', title: 'DigitalOcean' }]).map(p => h('option', { value: p.name, selected: p.name === t.provider ? 'selected' : null }, p.title)))),
        h('label', { class: 'field' }, h('span', {}, 'Region'), h('input', { type: 'text', class: 'mono', value: t.region, placeholder: 'nearest to the app', oninput: e => { t.region = e.target.value; save(); } })),
        h('label', { class: 'field' }, h('span', {}, 'Server name'), h('input', { type: 'text', class: 'mono', value: t.server, placeholder: 'apps-1', oninput: e => { t.server = e.target.value; save(); } }))),
      h('div', { class: 'field' }, h('span', {}, 'Size ', h('small', {}, `the app needs about ${gb(need)} with what moves`)),
        h('div', { class: 'choices' },
          choice(!t.size, () => set('size', ''), 'Cheapest that fits', 'PaaSOut picks the smallest shared-CPU size with room for the app and builds', h('span', { class: 'p' }, 'auto')),
          (S.sizes || []).map(z => choice(t.size === z.slug, () => set('size', z.slug), z.slug, `${gb(z.memory_mb)} RAM · ${z.vcpus} vCPU · ${z.disk_gb} GB disk`,
            [h('span', { class: 'p' }, `${usd(z.price_monthly_usd)}/month`), z.suggested ? h('span', { class: 'flag' }, badge('ok', 'fits')) : !z.fits ? h('span', { class: 'flag' }, badge('warning', 'tight')) : null])))));
  } else if (t.mode === 'host') {
    detail = h('div', { class: 'grid2' },
      h('label', { class: 'field' }, h('span', {}, 'SSH address'), h('input', { type: 'text', class: 'mono', value: t.host, placeholder: 'root@203.0.113.10', oninput: e => { t.host = e.target.value; save(); } }), h('small', {}, 'Your own SSH keys are used. PaaSOut inspects it read-only to plan.')),
      h('label', { class: 'field' }, h('span', {}, 'Save it as'), h('input', { type: 'text', class: 'mono', value: t.server, placeholder: 'apps-1', oninput: e => { t.server = e.target.value; save(); } })));
  } else {
    detail = servers.length ? h('div', { class: 'choices' }, servers.map(s => choice(t.server === s.name, () => set('server', s.name), s.name,
      `${s.provider}${s.region ? ' · ' + s.region : ''}${s.memory_mb ? ' · ' + gb(s.memory_mb) : ''}`, h('span', { class: 'p' }, (s.apps || []).join(', ') || 'no apps yet'))))
      : h('p', { class: 'muted' }, 'No servers yet: create one, or use a server you have.');
  }
  const rts = targets?.runtimes || [{ name: 'compose', title: 'Docker Compose + Caddy' }];
  return [
    head(3, '', 'Where does it go?', 'A new server, one you already run, or next to apps PaaSOut put on a server before. Planning inspects it read-only.'),
    errorBox(S.error),
    card('Server', null, h('div', { class: 'cb stack' }, where, detail)),
    card('Runtime', h('span', { class: 'muted small' }, 'what runs the app afterwards'), h('div', { class: 'cb' }, h('div', { class: 'choices' },
      rts.map(rt => choice(t.runtime === rt.name, () => set('runtime', rt.name), rt.title, rt.name === 'compose' ? 'Default. Plain files you can read; no dashboard' : null))))),
    h('div', { class: 'grid2' },
      card('Databases', h('a', { href: '#', onclick: e => { e.preventDefault(); go('analyze'); } }, 'change'), h('div', { class: 'cb' }, h('div', { class: 'chips' },
        databaseNames().map(d => h('span', { class: 'chip ' + (dbMoves().includes(d) ? 'have' : '') }, `${d}: ${dbMoves().includes(d) ? 'moves' : 'stays, attached'}`))),
        !databaseNames().length ? h('p', { class: 'muted small' }, 'No databases.') : null)),
      card('Today’s cost', null, h('div', { class: 'cb stack' }, h('label', { class: 'field' }, h('span', {}, 'What it costs per month now, in USD'),
        h('input', { type: 'number', min: '0', step: '1', value: t.current_cost || '', placeholder: r?.current_cost ? String(r.current_cost.monthly_usd) : 'from your bill', oninput: e => { t.current_cost = Number(e.target.value) || 0; save(); } }),
        h('small', {}, 'Only for the savings line. Leave it empty to use the platform’s published prices.'))))),
    card('What PaaSOut sets up on the server', h('span', { class: 'muted small' }, 'untick to leave one out (--skip)'), h('div', { class: 'cb grid2' },
      FEATURES.map(([id, title, desc]) => h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: !t.skip.includes(id), onchange: e => { t.skip = e.target.checked ? t.skip.filter(s => s !== id) : [...t.skip, id]; save(); } }),
        h('span', {}, h('b', {}, title), h('br'), h('span', { class: 'muted small' }, desc)))))),
    h('div', { class: 'actions-bar' }, h('button', { class: 'btn primary', type: 'button', onclick: () => go('secrets') }, 'Secrets →')),
  ];
}

/* ---------- 4. Secrets ---------- */

function screenSecrets() {
  const r = S.report;
  const keys = r?.secret_keys || [];
  const missing = S.missing || r?.missing_secrets || keys;
  const mode = S.env.mode || 'existing';
  const ready = S.env.file && missing.length === 0;
  const seg = h('div', { class: 'seg', role: 'group' },
    h('button', { type: 'button', 'aria-pressed': String(mode === 'existing'), onclick: () => { S.env.mode = 'existing'; render(); } }, 'Use an env file I have'),
    h('button', { type: 'button', 'aria-pressed': String(mode === 'new'), onclick: () => { S.env.mode = 'new'; render(); } }, 'Write a new env file'));
  const body = mode === 'existing'
    ? h('div', { class: 'cb stack' }, h('label', { class: 'field' }, h('span', {}, 'Env file'),
      h('div', { class: 'inline' }, h('input', { id: 'envpath', type: 'text', class: 'mono', value: S.env.file, placeholder: './shop.env', spellcheck: 'false', onkeydown: e => { if (e.key === 'Enter') doCheckEnv(); } }),
        h('button', { class: 'btn primary', type: 'button', disabled: busy.analyze, onclick: doCheckEnv }, busy.analyze ? 'Checking...' : 'Check it')),
      h('small', {}, 'One KEY=VALUE per line. Only its keys are read here, to see what’s missing.')))
    : h('div', { class: 'cb stack' },
      h('label', { class: 'field' }, h('span', {}, 'Save as a new file'), h('input', { id: 'newpath', type: 'text', class: 'mono', value: `./${r?.app || 'app'}.env`, spellcheck: 'false' }),
        h('small', {}, 'Created with permissions 0600. It never overwrites a file. Keep it out of git.')),
      h('div', { class: 'grid2' }, keys.map(k => h('label', { class: 'field' }, h('span', { class: 'mono' }, k),
        h('input', { type: 'password', 'data-secret': k, autocomplete: 'off', spellcheck: 'false', placeholder: missing.includes(k) ? 'value' : 'already set' })))),
      h('div', { class: 'row' }, h('button', { class: 'btn primary', type: 'button', disabled: busy.envfile, onclick: doWriteEnv }, busy.envfile ? 'Saving...' : 'Save the file'),
        h('span', { class: 'muted small' }, 'Values are written to the file and cleared from this page.')));
  return [
    head(4, '', 'Secrets', `${r?.app || 'The app'} needs ${plural(keys.length, 'value')} the platform kept for it. They go from a file on this machine straight to the server; this page only ever shows their names.`),
    errorBox(S.error),
    card('Values needed', h('span', { class: 'muted small' }, missing.length ? `${missing.length} missing` : 'all present'),
      h('div', { class: 'cb' }, h('div', { class: 'chips' }, keys.map(k => h('span', { class: 'chip ' + (missing.includes(k) ? 'missing' : 'have') }, (missing.includes(k) ? '' : '✓ ') + k))))),
    h('div', {}, seg),
    h('section', { class: 'card' }, body),
    ready ? h('div', { class: 'okbox' }, h('span', { class: 'tick' }, '✓'), h('span', {}, `All ${plural(keys.length, 'secret')} have values in `, h('code', {}, S.env.file), S.env.written ? ' (written just now, 0600)' : '', '.')) : null,
    h('div', { class: 'actions-bar' },
      h('button', { class: 'btn primary', type: 'button', disabled: busy.plan || !S.env.file, onclick: doPlan }, busy.plan ? 'Planning...' : 'Make the plan →'),
      busy.plan ? loading(S.planProgress || 'reading the target') : !S.env.file ? h('span', { class: 'muted small' }, 'Choose or write an env file first.') : missing.length ? h('span', { class: 'muted small' }, 'You can plan now; apply needs every value.') : null),
  ];
}

/* ---------- 5. Plan ---------- */

function moneyBand(s, target) {
  if (s?.current && s.monthly_savings_usd > 0) {
    const pct = Math.round(100 * s.monthly_savings_usd / s.current.monthly_usd);
    return h('div', { class: 'money' },
      h('div', {}, h('div', { class: 'l' }, 'Per month'), h('div', { class: 'big' }, h('span', { class: 'from' }, usd(s.current.monthly_usd)), ' → ', usd(s.new_monthly_usd), h('span', { class: 'per' }, '/mo'))),
      h('div', {}, h('div', { class: 'say' }, `About ${usd(Math.round(s.annual_savings_usd))} a year saved (${pct}% less).`), h('div', { class: 'basis' }, `Today: ${s.current.basis}. After: ${s.new_basis}.`)));
  }
  if (target?.monthly_usd) return h('div', { class: 'stat' }, h('span', { class: 'label' }, 'New cost'), h('span', { class: 'v' }, `${usd(target.monthly_usd)}/month`), h('span', { class: 's' }, 'for the new server. Add today’s cost on Target for the savings line.'));
  return null;
}

function capacity(c) {
  if (!c || !c.server_memory_mb) return null;
  const pct = v => `${Math.min(100, 100 * v / c.server_memory_mb)}%`;
  const bar = h('div', { class: 'cap', role: 'img', 'aria-label': `${c.this_app_memory_mb} MB for this app on ${c.server_memory_mb} MB` });
  for (const [cls, v] of [['app', c.this_app_memory_mb], ['oth', c.other_apps_memory_mb], ['sys', c.overhead_mb]]) {
    if (!v) continue;
    const i = h('i', { class: cls });
    i.style.width = pct(v);
    bar.append(i);
  }
  const used = c.this_app_memory_mb + c.other_apps_memory_mb + c.overhead_mb;
  return card('Capacity', c.fits ? badge('ok', 'fits') : badge('warning', 'tight'), h('div', { class: 'cb stack' },
    h('div', { class: 'row' }, h('b', {}, `${gb(used)} of ${gb(c.server_memory_mb)}`), h('span', { class: 'muted small' }, c.disk_free_gb ? `${c.disk_free_gb} GB disk` : '')),
    bar,
    h('div', { class: 'legend' }, h('span', {}, h('i', { class: 'cap-l app' }), `this app ${c.this_app_memory_mb} MB`),
      c.other_apps_memory_mb ? h('span', {}, `other apps ${c.other_apps_memory_mb} MB (${(c.other_apps || []).join(', ')})`) : null,
      h('span', {}, `system ~${c.overhead_mb} MB`))));
}

function screenPlan() {
  const p = S.plan;
  if (!p) return [head(5, '', 'The plan'), h('p', { class: 'muted' }, 'Make the plan on the Secrets step.')];
  const t = p.target;
  const blockers = (p.gotchas || []).filter(g => g.severity === 'blocker');
  const warnings = (p.gotchas || []).filter(g => g.severity === 'warning');
  const where = t.new ? `a new ${provName(t.provider)} server, ${t.server} (${t.size} in ${t.region})` : `${t.server} (${t.host})`;
  const missing = p.missing_secrets || [];
  const canApprove = !blockers.length && !missing.length;
  return [
    head(5, 'nothing has changed yet', 'The plan', `Move ${p.app} to ${where} with ${p.runtime}. Every change is listed here; the plan id changes if anything does.`),
    errorBox(S.error),
    moneyBand(p.savings, t),
    card('What happens, in order', h('span', { class: 'mono small muted' }, p.plan_id),
      h('ol', { class: 'acts' }, (p.actions || []).map(a => h('li', { class: a.effect === 'costs-money' ? 'money-act' : null },
        h('span', { class: 't' }, a.title), badge(a.effect), a.detail ? h('span', { class: 'd' }, a.detail) : null)))),
    h('div', { class: 'grid2' },
      capacity(p.capacity),
      card('What moves and what stays', null, h('table', { class: 'tbl' }, h('tbody', {}, (p.placement || []).map(pl => h('tr', { class: pl.moves ? null : 'kept' },
        h('td', { class: 'm' }, pl.name), h('td', {}, pl.moves ? badge('moves', 'moves') : badge('read', 'stays'))))))),
    ),
    blockers.length || warnings.length ? card('Before you approve', h('span', { class: 'muted small' }, `${plural(blockers.length, 'blocker')}, ${plural(warnings.length, 'warning')}`),
      h('div', { class: 'sev' }, [...blockers, ...warnings].map(g => h('div', { class: 'find' }, badge(g.severity), h('div', { class: 't' }, g.title), h('div', { class: 'd' }, g.detail), g.fix ? h('div', { class: 'fix' }, h('b', {}, 'Fix'), g.fix) : null)))) : null,
    missing.length ? errorBox({ code: 'MISSING_SECRETS', message: `${plural(missing.length, 'secret value')} missing: ${missing.join(', ')}`, hint: 'add them on the Secrets step, then make the plan again' }) : null,
    h('div', { class: 'actions-bar' },
      h('button', { class: 'btn go big', type: 'button', disabled: !canApprove, onclick: () => go('approve') }, 'Approve and apply →'),
      h('a', { class: 'btn', href: '/api/plan-file?path=' + encodeURIComponent(S.planFile), download: S.planFile.split('/').pop() }, 'Download plan file'),
      h('span', { class: 'muted small mono' }, S.planFile)),
  ];
}

/* ---------- 6. Approve ---------- */

function screenApprove() {
  const p = S.plan;
  if (!p) return [head(6, '', 'Approve'), h('p', { class: 'muted' }, 'Make a plan first.')];
  const paid = (p.actions || []).filter(a => a.effect === 'costs-money');
  const rest = (p.actions || []).filter(a => a.effect !== 'costs-money');
  return [
    head(6, 'your decision', 'Approve the plan', 'Read it once more. When you approve, PaaSOut carries out exactly this plan, and nothing else.'),
    errorBox(S.error),
    h('section', { class: 'approve' },
      h('div', { class: 'row' }, h('span', { class: 'label' }, 'You’re approving'), h('span', { class: 'id' }, p.plan_id), h('span', { class: 'sp' }), badge('approve', 'a person’s step')),
      h('ul', {},
        paid.map(a => h('li', {}, h('b', {}, a.title), ', billed by the provider from today.')),
        h('li', {}, `${plural(rest.length, 'more step')} on the server: `, rest.map(a => a.id).join(', '), '.'),
        h('li', {}, `The old app keeps running, untouched, until you cut over. Cutover asks you again.`)),
      h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: S.readPlan, onchange: e => { S.readPlan = e.target.checked; render(); } }),
        h('span', {}, `I’ve read ${p.plan_id} and want PaaSOut to carry it out now.`)),
      h('div', { class: 'row' }, h('button', { class: 'btn go big', type: 'button', disabled: !S.readPlan || busy.approve, onclick: doApprove }, busy.approve ? 'Approving...' : 'Approve and apply'),
        h('button', { class: 'btn', type: 'button', onclick: () => go('plan') }, 'Back to the plan'))),
    h('div', { class: 'note' }, h('span', { class: 'i' }, 'i'), h('span', {}, 'This records the same approval as ', h('code', {}, `paasout approve ${S.planFile}`),
      ', bound to this plan id: if anything changes, the id changes and needs a new approval. ', h('b', {}, 'Agents can’t approve'), ': only a person at this machine can.')),
  ];
}

/* ---------- 7. Deploy ---------- */

function stepStates(actions, run) {
  const seen = [];
  for (const ev of run?.events || []) if (ev.step && !seen.includes(ev.step)) seen.push(ev.step);
  const ids = actions.map(a => a.id);
  const seenIdx = seen.map(s => ids.indexOf(s)).filter(i => i >= 0);
  const last = seenIdx.length ? Math.max(...seenIdx) : -1;
  return actions.map((a, i) => {
    if (run?.status === 'ok') return 'done';
    if (i < last) return 'done';
    if (i === last) return run?.status === 'error' ? 'fail' : 'run';
    return 'todo';
  });
}

function terminal(label, run) {
  const evs = run?.events || [];
  const log = h('div', { class: 'log', role: 'log', 'aria-live': 'polite' }, evs.map(ev =>
    h('div', { class: 'ln ' + (ev.level || 'info') }, h('span', { class: 'ts' }, timeOf(ev.time)), h('span', { class: 'st' }, ev.step || ''), h('span', { class: 'msg' }, ev.message))));
  if (run?.status === 'error' && run.error) log.append(h('div', { class: 'ln err' }, h('span', { class: 'ts' }), h('span', { class: 'st' }, 'error'), h('span', { class: 'msg' }, run.error.message)));
  return h('div', { class: 'term' },
    h('div', { class: 'term-bar' }, h('span', { class: 'dots' }, h('i'), h('i'), h('i')), h('span', { class: 'lbl' }, label),
      run?.status === 'running' ? h('span', { class: 'live' }, 'live') : run?.status === 'ok' ? h('span', {}, 'done') : run?.status === 'error' ? h('span', {}, 'stopped') : null),
    log);
}

function screenDeploy() {
  const p = S.plan, run = S.run;
  if (!p) return [head(7, '', 'Deploy'), h('p', { class: 'muted' }, 'Approve a plan first.')];
  const actions = p.actions || [];
  const states = stepStates(actions, run);
  const done = states.filter(s => s === 'done').length;
  const title = run?.status === 'ok' ? `${p.app} is running` : run?.status === 'error' ? 'The deploy stopped' : `Deploying ${p.app}`;
  const bar = h('div', { class: 'bar' }, h('i'));
  bar.firstChild.style.width = `${Math.round(100 * done / Math.max(1, actions.length))}%`;
  const o = S.outcome;
  return [
    head(7, 'applying the approved plan', title, run?.status === 'error' ? 'Nothing is lost: fix what it says and retry. The approval still holds, and steps already done aren’t repeated.' : `Live from the server. The old app on ${kindName(S.report?.source?.kind || p.source?.kind)} is untouched.`),
    h('div', { class: 'row small muted' }, h('span', { class: 'mono' }, `${done}/${actions.length} steps`), h('span', { class: 'sp' }), run?.status === 'running' ? h('span', { class: 'live' }, 'running') : null),
    bar,
    run?.status === 'error' ? errorBox(run.error, doApply) : null,
    run?.status === 'ok' && o ? h('div', { class: 'okbox' }, h('span', { class: 'tick' }, '✓'),
      h('span', {}, h('b', {}, `${o.app} is running on ${o.server}`), ` (${o.address}). The old app is untouched.`), h('span', { class: 'sp' }),
      h('button', { class: 'btn go', type: 'button', onclick: () => { go('preview'); doVerify(); } }, 'Preview it →')) : null,
    h('div', { class: 'deploy' },
      h('section', { class: 'card' }, h('ol', { class: 'prog' }, actions.map((a, i) => h('li', { class: states[i] }, h('span', { class: 's', 'aria-hidden': 'true' }, states[i] === 'done' ? '✓' : states[i] === 'fail' ? '!' : ''), h('span', {}, a.title))))),
      terminal(`apply · ${S.planFile}`, run)),
  ];
}

/* ---------- 8. Preview ---------- */

function screenPreview() {
  const o = S.outcome, v = S.verify;
  if (!o) return [head(8, '', 'Preview'), h('p', { class: 'muted' }, 'Deploy first.')];
  const checks = v?.checks || [];
  const ok = checks.length && checks.every(c => !c.error && c.status < 500);
  return [
    head(8, 'only you know this address', 'Try it before anyone else does', 'The app runs on the server with a copy of your data. Your domain still points at the old platform, so customers see nothing yet.'),
    errorBox(S.error),
    h('div', { class: 'url' }, h('span', { class: 'label' }, 'Preview'), h('a', { href: o.preview_url, target: '_blank', rel: 'noopener noreferrer' }, o.preview_url), h('span', { class: 'sp' }),
      h('a', { class: 'btn sm', href: o.preview_url, target: '_blank', rel: 'noopener noreferrer' }, 'Open ↗'),
      h('button', { class: 'btn sm', type: 'button', disabled: busy.verify, onclick: doVerify }, busy.verify ? 'Checking...' : 'Check again')),
    h('div', { class: 'grid2' },
      card('HTTP checks', v ? (ok ? badge('ok', 'all pass') : badge('error', 'failing')) : busy.verify ? loading('checking') : null,
        h('table', { class: 'tbl' }, h('tbody', {}, checks.map(c => h('tr', {},
          h('td', {}, c.error ? h('span', { class: 'st-bad' }, 'FAIL') : h('span', { class: c.status < 400 ? 'st-ok' : 'st-bad' }, String(c.status))),
          h('td', { class: 'm' }, c.url.replace(/^https:\/\/[^/]+/, '') || '/', c.error ? h('span', { class: 'sub' }, c.error) : null),
          h('td', { class: 'r m muted' }, c.ms ? `${c.ms} ms` : '')))))),
      card('Containers', h('span', { class: 'muted small' }, v?.runtime || ''), h('table', { class: 'tbl' }, h('tbody', {}, (v?.containers || []).map(c => {
        const [name, ...rest] = c.split(' ');
        return h('tr', {}, h('td', { class: 'm' }, name), h('td', { class: 'muted small' }, rest.join(' ')));
      }))))),
    v?.dns?.length ? card('DNS', h('span', { class: 'muted small' }, 'switched at cutover'), h('table', { class: 'tbl' }, h('tbody', {}, v.dns.map(d => h('tr', {},
      h('td', { class: 'm' }, d.domain), h('td', { class: 'm muted' }, (d.addresses || []).join(', ')),
      h('td', { class: 'r' }, d.points_here ? h('span', { class: 'st-ok' }, 'points here') : h('span', { class: 'st-wait' }, 'still the old platform'))))))) : null,
    card('Test it, then cut over', null, h('div', { class: 'cb' }, h('ol', { class: 'todo' },
      [['Click through the main pages on the preview URL, and sign in.', ''], ['Check the data looks right: the deploy log has each table’s row count.', ''],
        ['Lower your domain’s DNS TTL to 300 seconds, ideally a day ahead.', ''], ['Stop the old app’s writes (maintenance mode, or scale it to zero). Then cut over.', '']]
        .map(([t], i) => h('li', {}, h('span', { class: 'n' }, String(i + 1).padStart(2, '0')), h('span', {}, t)))))),
    h('div', { class: 'actions-bar' }, h('button', { class: 'btn primary', type: 'button', onclick: () => go('cutover') }, 'Go to cutover →'),
      h('span', { class: 'muted small' }, 'No rush: the old app keeps serving until you switch.')),
  ];
}

/* ---------- 9. Cutover ---------- */

function screenCutover() {
  const p = S.plan, c = S.cutover;
  if (!p) return [head(9, '', 'Cutover'), h('p', { class: 'muted' }, 'Deploy first.')];
  if (!c) {
    const running = S.cutoverRun?.status === 'running';
    return [
      head(9, 'its own approval', 'Cut over', 'A final copy replaces the server’s test data with the old database’s, checks every table’s row count, and restarts the app. Then you change DNS.'),
      errorBox(S.error), S.cutoverRun?.status === 'error' ? errorBox(S.cutoverRun.error, doCutover) : null,
      h('section', { class: 'approve' },
        h('div', { class: 'row' }, h('span', { class: 'label' }, 'Cutover of'), h('span', { class: 'id' }, p.app), h('span', { class: 'muted small' }, `on ${p.target.server}`), h('span', { class: 'sp' }), badge('destructive', 'replaces the server’s data')),
        h('ul', {}, (p.data_copies || []).map(d => h('li', {}, 'Final copy of ', h('b', {}, d.database), ` (${d.engine}) from `, h('code', {}, d.from), '.')),
          !(p.data_copies || []).length ? h('li', {}, 'No data to copy: it restarts the app and lists the DNS records.') : null,
          h('li', {}, 'It refuses to finish if any table’s row count differs.')),
        h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: S.oldStopped, onchange: e => { S.oldStopped = e.target.checked; render(); } }),
          h('span', {}, 'The old app has stopped writing to its database (maintenance mode, or scaled to zero).')),
        h('div', { class: 'row' }, h('button', { class: 'btn go big', type: 'button', disabled: !S.oldStopped || running || busy.approve, onclick: doCutover }, running ? 'Cutting over...' : 'Approve cutover and run it'))),
      h('div', { class: 'note' }, h('span', { class: 'i' }, 'i'), h('span', {}, 'This records the same approval as ', h('code', {}, `paasout approve ${S.planFile} --cutover`), ', bound to the server, the data sources and the env file.')),
      S.cutoverRun ? terminal(`cutover · ${S.planFile}`, S.cutoverRun) : null,
    ];
  }
  const share = S.share;
  return [
    head(9, 'done on the server', `${c.app} is ready on ${c.server}`, 'The final copy matched table by table and the app restarted. Change these DNS records and it’s live.'),
    errorBox(S.error),
    p.savings ? moneyBand(p.savings) : null,
    share ? h('div', { class: 'share' }, h('code', {}, share), h('button', { type: 'button', onclick: () => copy(share) }, 'Copy')) : null,
    card('Change these DNS records', h('button', { class: 'btn sm', type: 'button', disabled: busy.verify, onclick: doVerify }, busy.verify ? 'Checking...' : 'Check DNS'),
      h('table', { class: 'tbl resp' }, h('thead', {}, h('tr', {}, h('th', {}, 'Domain'), h('th', {}, 'Set to'), h('th', {}, 'Was'), h('th', {}, ''))),
        h('tbody', {}, (c.dns || []).map(d => h('tr', {},
          h('td', { class: 'm wide' }, d.domain),
          h('td', { class: 'm' }, `${d.type} ${d.value}`),
          h('td', { class: 'm muted' }, d.previous || (d.current || []).join(', ') || '-'),
          h('td', { class: 'r' }, d.points_here ? h('span', { class: 'st-ok' }, 'done') : h('button', { class: 'btn sm', type: 'button', onclick: () => copy(d.value) }, 'Copy'))))))),
    card('Final data copy', badge('ok', 'every table matches'), h('table', { class: 'tbl' },
      h('thead', {}, h('tr', {}, h('th', {}, 'Database'), h('th', {}, 'From'), h('th', { class: 'r' }, 'Tables'), h('th', { class: 'r' }, 'Rows'))),
      h('tbody', {}, (c.data || []).map(d => h('tr', {}, h('td', { class: 'm' }, d.database, h('span', { class: 'sub' }, d.engine)), h('td', { class: 'm muted' }, d.from),
        h('td', { class: 'r m' }, String(d.tables)), h('td', { class: 'r m' }, num(d.rows))))))),
    card('If you need to go back', null, h('div', { class: 'cb' }, h('p', { class: 'small' }, c.rollback))),
  ];
}

/* ---------- servers panel ---------- */

function serversPanel() {
  if (!S.panel) return null;
  const close = () => { S.panel = false; render(); };
  const list = S.servers;
  return [h('div', { class: 'scrim', onclick: close }),
    h('aside', { class: 'panel', 'aria-label': 'Apps on my servers', role: 'dialog' },
      h('div', { class: 'ph' }, h('h2', {}, 'Apps on my servers'), h('span', { class: 'muted small' }, 'read-only'), h('span', { class: 'sp' }), h('button', { class: 'icon-btn', type: 'button', 'aria-label': 'Close', onclick: close }, '×')),
      h('div', { class: 'pb' },
        !list ? loading('Loading servers') : !list.length ? h('p', { class: 'muted' }, 'No servers yet. The first plan with a new server creates one.') : list.map(s => {
          const d = S.serverDetails[s.name];
          const apps = d?.apps || (s.apps || []).map(a => ({ app: a }));
          return h('div', { class: 'srv' },
            h('div', { class: 'sh' }, h('b', {}, s.name), h('span', { class: 'muted small' }, provName(s.provider)), h('span', { class: 'sp' })),
            h('div', { class: 'meta' }, [s.host, s.region, s.size, s.memory_mb ? gb(s.memory_mb) : ''].filter(Boolean).join(' · ')),
            d ? h('div', { class: 'meta' }, `${d.os} · ${gb(d.memory_available_mb)} free · ${d.disk_free_gb} GB disk · Docker ${d.docker || 'none'}`) : null,
            h('div', { class: 'apps' }, apps.length ? apps.map(a => h('div', { class: 'app' }, h('b', {}, a.app), a.domains?.length ? h('span', { class: 'muted small' }, a.domains.join(', ')) : null, a.memory_mb ? h('span', { class: 'mem' }, `${a.memory_mb} MB`) : null)) : h('span', { class: 'muted small' }, 'No apps yet'),
              !d ? h('div', { class: 'row' }, h('button', { class: 'btn sm', type: 'button', disabled: busy['servers inspect'], onclick: () => inspect(s.name) }, 'Inspect')) : null));
        })))];
}

/* ---------- render ---------- */

const SCREEN_FNS = { source: screenSource, analyze: screenAnalyze, target: screenTarget, secrets: screenSecrets, plan: screenPlan, approve: screenApprove, deploy: screenDeploy, preview: screenPreview, cutover: screenCutover };

function render() {
  const active = document.activeElement;
  const focusId = active?.id, sel = active && 'selectionStart' in active ? [active.selectionStart, active.selectionEnd] : null;
  const logs = [...document.querySelectorAll('.log')].map(l => l.scrollHeight - l.scrollTop - l.clientHeight < 40);
  const frag = [topBar(), stepper(), h('div', { class: 'shell' }, h('main', { id: 'main' }, h('div', { class: 'screen' }, (SCREEN_FNS[S.screen] || screenSource)())), rail()), serversPanel()];
  $app.replaceChildren(...frag.flat().filter(Boolean));
  document.title = `PaaSOut · ${STEPS.find(s => s[0] === S.screen)?.[1] || ''}${info.demo ? ' (demo)' : ''}`;
  document.querySelectorAll('.log').forEach((l, i) => { if (logs[i] !== false) l.scrollTop = l.scrollHeight; });
  if (focusId) {
    const el = document.getElementById(focusId);
    if (el && el !== document.activeElement) { el.focus(); if (sel && el.setSelectionRange) try { el.setSelectionRange(...sel); } catch (_) { /* not a text input */ } }
  }
}

async function start() {
  try { const t = localStorage.getItem('paasout-theme'); if (t) document.documentElement.dataset.theme = t; } catch (_) { /* private mode */ }
  try { info = await (await fetch('/api/info')).json(); } catch (_) { /* rendered as offline below */ }
  const path = location.pathname.replace(/\/+$/, '');
  const demoScreen = path.startsWith('/demo/') ? path.slice(6) : '';
  if (info.demo && demoScreen) {
    const st = await (await fetch('/api/demo/state?screen=' + encodeURIComponent(demoScreen))).json();
    if (st.error) { S.error = st.error; } else {
      Object.assign(S, st);
      // A variant such as deploy-error or secrets-ready is a state of its step's screen.
      S.screen = demoScreen === 'servers' ? 'plan' : SCREENS.find(s => demoScreen === s || demoScreen.startsWith(s + '-')) || 'source';
      if (S.dbMove === null || S.dbMove === undefined) {
        const keep = S.keep || [];
        S.dbMove = S.target?.databases === 'move' ? (S.report?.databases || []).map(d => d.name).filter(n => !keep.includes(n)) : [];
      }
      if (S.env && !S.env.mode) S.env.mode = 'existing';
      S.reached = SCREENS.indexOf(S.screen);
    }
  } else {
    try { const saved = JSON.parse(sessionStorage.getItem('paasout-ui') || 'null'); if (saved) S = Object.assign(fresh(), saved); } catch (_) { /* start fresh */ }
    const want = path.slice(1);
    if (SCREENS.includes(want) && SCREENS.indexOf(want) <= S.reached) S.screen = want;
    if (info.demo && !S.source.ref) S.source.ref = 'acme-shop/.do/app.yaml';
  }
  render();
  api('sources', {}).then(({ result }) => { sources = result?.data || []; render(); });
  if (S.screen === 'target') loadTargets();
  window.addEventListener('popstate', () => {
    const want = location.pathname.replace(/^\/(demo\/)?/, '');
    if (SCREENS.includes(want)) { S.screen = want; render(); }
  });
}

start();
