// paasout ui: one page, nine steps. Every button runs a registry command through
// POST /api/run/<command> (the same Run the CLI and the MCP server call); progress arrives over
// GET /api/events while a command runs. Secret values are typed only into the env-file form and
// the token field, and are never sent back to this page.

const STEPS = [
  ['source', 'Source'], ['analyze', 'Analyze'], ['target', 'Target'], ['secrets', 'Secrets'], ['plan', 'Plan'],
  ['approve', 'Approve'], ['deploy', 'Deploy'], ['preview', 'Preview'], ['cutover', 'Cutover'],
];
const SCREENS = STEPS.map(s => s[0]);
const KINDS = {
  'digitalocean-app-platform': 'App Platform', heroku: 'Heroku', render: 'Render', railway: 'Railway',
  'fly-io': 'Fly.io', vercel: 'Vercel', netlify: 'Netlify', compose: 'Docker Compose',
};
const PROVIDERS = { digitalocean: 'DigitalOcean', hetzner: 'Hetzner', vultr: 'Vultr', linode: 'Linode', lightsail: 'Lightsail', scaleway: 'Scaleway', ssh: 'SSH' };
// Platform names for the source groups, by the first word of a source's registered name.
const PLATFORMS = { compose: 'Docker Compose', digitalocean: 'DigitalOcean', fly: 'Fly.io', heroku: 'Heroku', railway: 'Railway', render: 'Render', vercel: 'Vercel', netlify: 'Netlify' };
const FEATURES = [
  ['backups', 'Nightly database backups', 'Dumps each database on the server, 7 days kept'],
  ['deploy-on-push', 'Deploy on push', 'Redeploys when the branch moves, as the platform did'],
  ['volumes', 'Persistent volumes', 'Keeps data directories across deploys'],
  ['security-updates', 'Security updates', 'Automatic updates and key-only SSH on new servers'],
];
const $app = document.getElementById('app');

let info = { demo: false };
// Demo only: ?shot hides the DEMO label, for marketing screenshots of the example data.
let shot = false;
let S = fresh();
let busy = {};
let sources = null;
let targets = null;
let toastTimer = 0;

function fresh() {
  return {
    screen: 'source', reached: 0,
    source: { mode: 'file', ref: '', platform: 'do', apps: [], tokenSet: false, read: false },
    report: null, keep: [], dbMove: null,
    target: { mode: 'new', provider: 'hetzner', region: '', size: '', host: '', server: '', name: '', runtime: 'compose', skip: [], current_cost: 0 },
    sizes: [], sizesFor: '', sizesError: null, provTokens: {},
    env: { mode: 'existing', file: '', keys: [], written: false }, missing: null,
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
const provName = p => PROVIDERS[p] || p;
const plural = (n, one, many) => `${n} ${n === 1 ? one : many || one + 's'}`;
const num = n => Number(n).toLocaleString('en-US');
const pad = i => String(i).padStart(2, '0');
const timeOf = t => { const d = new Date(t); return isNaN(d) ? '' : d.toTimeString().slice(0, 8); };
const cap1 = s => s.charAt(0).toUpperCase() + s.slice(1);

function badge(kind, text) { return h('span', { class: `badge b-${kind}` }, text || EFFECTS[kind] || kind); }
// EFFECTS are the plan actions' effects in words (the badge class keeps the effect's id).
const EFFECTS = { read: 'read-only', local: 'on this machine', create: 'creates', 'costs-money': 'costs money', destructive: 'replaces data', approve: 'needs you' };
const rtName = n => (targets?.runtimes || []).find(r => r.name === n)?.title || (n === 'compose' ? 'Docker Compose + Caddy' : n);
function spinner() { return h('span', { class: 'spin', 'aria-hidden': 'true' }); }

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
  try { await navigator.clipboard.writeText(text); toast('Copied'); } catch (_) { toast('Couldn’t copy: select the text and copy it instead'); }
}

/* ---------- sources: groups and detection, from `paasout sources` ---------- */

// sourceGroups turns the registered sources into the "click to fill" groups: one per platform,
// one method per source, each reference form as a chip and its note as a hint.
function sourceGroups() {
  const groups = [];
  for (const s of sources || []) {
    const key = s.name.split('-')[0];
    const platform = PLATFORMS[key] || s.title;
    let g = groups.find(x => x.platform === platform);
    if (!g) groups.push(g = { platform, methods: [] });
    let label = LABELS[s.name] || s.title.replace(/^(DigitalOcean App Platform|Docker Compose file|Fly\.io|Heroku|Railway|Render|Vercel)\s*/, '');
    if (/^\(.*\)$/.test(label)) label = label.slice(1, -1);
    const examples = [], hints = [];
    for (const ref of s.refs) {
      const [, code, note] = ref.match(/^(\S+)(?:\s+(.*))?$/) || [null, ref, ''];
      examples.push(code);
      if (note) {
        const n = note.replace(/^\((.*)\)$/, '$1');
        hints.push(code === 'path/to/repo' ? `A repo path ${n}.` : /^(finds|saved)/.test(n) ? `${code} ${n}.` : `${code}: ${n}.`);
      }
    }
    if (s.token_env?.length) hints.push(`Token: ${s.token_env.join(' or ')}, read-only.`);
    g.methods.push({ label: cap1(label), examples, hint: hints.join(' ') });
  }
  return groups;
}

const LABELS = { 'digitalocean-api': 'App Platform API', 'digitalocean-spec': 'App spec file' };

// SPEC_FILES maps a file name to the source that reads it (internal/sources).
const SPEC_FILES = [
  [/(^|\/)\.do\/(app\.ya?ml|deploy\.template\.yaml)$|(^|\/)app\.ya?ml$/, 'digitalocean-spec'],
  [/(^|\/)(docker-)?compose\.ya?ml$/, 'compose-file'],
  [/(^|\/)fly\.toml$/, 'fly-toml'],
  [/(^|\/)railway\.(json|toml)$/, 'railway-config'],
  [/(^|\/)render\.ya?ml$/, 'render-blueprint'],
  [/(^|\/)vercel\.json$/, 'vercel-json'],
  [/(^|\/)(app\.json|Procfile|heroku\.yml)$/, 'heroku-repo'],
];

// detect names the source that will read v, as the CLI resolves it: an API prefix, a spec file
// by name, or a folder (the first spec file in it).
function detect(v) {
  v = (v || '').trim();
  if (!v) return { text: 'Enter a file, folder or reference', state: '' };
  const byName = n => (sources || []).find(s => s.name === n);
  const pre = v.match(/^([a-z]+):/);
  if (pre && !/^[a-z]:[\\/]/i.test(v)) {
    const s = (sources || []).find(x => x.prefix === pre[1]);
    return s ? { text: s.title, state: 'on' } : { text: `PaaSOut doesn’t read ${pre[1]}: references. Pick a form from the list below.`, state: 'bad' };
  }
  for (const [re, name] of SPEC_FILES) if (re.test(v)) return { text: byName(name)?.title || name, state: 'on' };
  return { text: 'Repo folder: PaaSOut reads the first spec file in it', state: 'on' };
}

function pick(code) {
  S.source.ref = code;
  S.source.read = false;
  render();
  const el = document.getElementById('src');
  if (!el) return;
  el.focus();
  const i = code.indexOf('<');
  if (i >= 0) el.setSelectionRange(i, code.indexOf('>', i) + 1);
}

function platformSources() {
  const seen = new Set();
  return (sources || []).filter(s => s.prefix && s.token_env?.length && !seen.has(s.prefix) && seen.add(s.prefix));
}

/* ---------- API ---------- */

async function post(url, body) {
  const r = await fetch(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body || {}), credentials: 'same-origin' });
  if (r.status === 403) throw new Error('This page is no longer signed in. Open the address that `paasout ui` printed in your terminal.');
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
    return { error: { code: 'UI_OFFLINE', message: e.message.includes('signed in') ? e.message : 'This page lost touch with PaaSOut. Check that `paasout ui` is still running in your terminal, then try again.' } };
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

function next(screen, label) {
  const i = SCREENS.indexOf(screen);
  return label || `Continue to ${pad(i + 1)} ${STEPS[i][1]} →`;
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
  if (!S.source.ref.trim()) return;
  const { result, error } = await api('analyze', analyzeInput());
  if (error) { S.error = error; S.source.read = false; render(); return; }
  S.error = null;
  S.report = result.data;
  S.missing = result.data.missing_secrets || [];
  if (S.dbMove === null) S.dbMove = [];
  S.source.read = true;
  save(); render();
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
  S.error = null;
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
  // Another plan (another app, or anything changed): the last one's deploy and cutover aren't its.
  if (S.plan?.plan_id !== result.data.plan.plan_id) {
    Object.assign(S, { run: null, outcome: null, verify: null, oldStopped: false, cutoverApproved: false, cutoverRun: null, cutover: null, share: '' });
  }
  S.plan = result.data.plan;
  S.planFile = result.data.plan_file;
  S.approved = false;
  S.readPlan = false;
  go('plan');
}

async function doApprove() {
  const { error } = await api('approve', { plan: S.planFile, plan_id: S.plan.plan_id });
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
    const { error } = await api('approve', { plan: S.planFile, plan_id: S.plan.plan_id, cutover: true });
    if (error) { S.error = error; render(); return; }
    S.cutoverApproved = true;
  }
  S.cutoverRun = { command: 'cutover', status: 'running', events: [], error: null };
  render();
  const { result, error } = await streaming(() => api('cutover', { plan: S.planFile }));
  // The approval no longer matches (the server, data sources or env file changed): the next
  // click approves again.
  if (error?.code === 'NEEDS_APPROVAL') S.cutoverApproved = false;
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

// newServerNeed is the RAM plan sizes a new server for: the report's suggestion, at least 2 GB.
function newServerNeed() {
  return Math.max(S.report?.suggested_server_memory_mb || 0, 2048);
}

// loadSizes fills the Target step's size choices from `targets sizes` (live only: the demo
// brings its own), once per provider, region and need. Without the provider's token it
// answers an error, and the token fields say what to set.
async function loadSizes() {
  const t = S.target, need = newServerNeed();
  const key = `${t.provider}|${t.region}|${need}`;
  if (info.demo || t.mode !== 'new' || busy['targets sizes'] || S.sizesFor === key) return;
  S.sizesFor = key;
  const { result, error } = await api('targets sizes', { provider: t.provider, region: t.region, near: S.report?.region || '', memory_mb: need });
  if (S.sizesFor !== key) return; // the choice changed meanwhile
  S.sizes = error ? [] : result.data.sizes || [];
  S.sizesError = error || null;
  save(); render();
}

// setProviderTokens sends the provider token fields' values to this paasout process (never
// back to the page), clears them, and reloads the sizes with them.
async function setProviderTokens() {
  for (const el of document.querySelectorAll('input[data-provider-token]')) {
    if (!el.value) continue;
    const env = el.dataset.providerToken;
    let j;
    try { j = await post('/api/token', { env, value: el.value }); } catch (e) { j = { ok: false, error: { code: 'UI_OFFLINE', message: e.message } }; }
    el.value = '';
    if (j.ok === false) { S.error = j.error; render(); return; }
    S.provTokens[env] = j.set;
  }
  S.error = null;
  S.sizesFor = '';
  save(); render();
}

/* ---------- chrome ---------- */

function topBar() {
  const dark = currentTheme() === 'dark';
  return h('header', { class: 'top' },
    h('a', { class: 'brand', href: info.demo ? '/demo/source' : '/', 'aria-label': 'PaaSOut' }, logo(), 'PaaS', h('span', { class: 'out' }, 'Out')),
    h('span', { class: 'chip-tag wide-only' }, 'migrate'),
    info.demo && !shot ? h('span', { class: 'chip-demo', title: 'Example data: nothing runs on a server and nothing changes' }, 'DEMO') : null,
    h('div', { class: 'top-actions' },
      h('button', { class: 'pill', type: 'button', onclick: openServers }, h('span', { class: 'wide-only' }, 'Apps on my servers'), h('span', { class: 'narrow-only' }, 'Servers'),
        S.servers ? h('span', { class: 'n' }, String(S.servers.length)) : null),
      h('button', { class: 'pill', type: 'button', 'aria-label': dark ? 'Light mode' : 'Dark mode', onclick: toggleTheme }, dark ? 'Light' : 'Dark')));
}

function currentTheme() {
  return document.documentElement.dataset.theme || (matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light');
}

function toggleTheme() {
  const next = currentTheme() === 'dark' ? 'light' : 'dark';
  document.documentElement.dataset.theme = next;
  try { localStorage.setItem('paasout-theme', next); } catch (_) { /* private mode */ }
  render();
}

function stepper() {
  const cur = SCREENS.indexOf(S.screen);
  const list = h('ol', { class: 'steps', 'aria-label': 'Steps' }, STEPS.map(([id, label], i) => {
    const done = i !== cur && i <= S.reached;
    const cls = 'step' + (i === cur ? ' cur' : done ? ' done' : '');
    return h('li', {}, h('button', { class: cls, type: 'button', 'aria-current': i === cur ? 'step' : null, 'aria-label': `${pad(i + 1)} ${label}`, disabled: !done && i !== cur, onclick: done ? () => go(id) : null },
      h('span', { class: 'bar' }), h('span', { class: 'lab' }, h('span', { class: 'no' }, pad(i + 1)), h('span', { class: 'lbl' }, label))));
  }));
  const now = h('div', { class: 'steps-now', 'aria-hidden': 'true' }, h('span', { class: 'no' }, pad(cur + 1)), h('span', {}, STEPS[cur][1]));
  return [list, now];
}

function sidebar() {
  const r = S.report, p = S.plan, t = S.target;
  const facts = [];
  const add = (k, v, cls) => { if (v) facts.push(h('dt', {}, k), h('dd', { class: cls || null }, v)); };
  add('From', S.source.mode === 'platform' && !r ? `${platformSources().find(s => s.prefix === S.source.platform)?.title.replace(/ \(.*\)$/, '') || ''} account` : (r ? `${r.app} on ${kindName(r.source?.kind)}${r.region ? ' · ' + r.region : ''}` : S.source.ref.trim() || 'Not set'), r ? null : 'm');
  if (p) add('To', `${p.target.server}: ${p.target.new ? `new ${provName(p.target.provider)} ${p.target.size}` : p.target.host}`);
  else if (r && S.reached >= 2) add('To', t.mode === 'new' ? `a new ${provName(t.provider)} server` : t.mode === 'host' ? t.host || 'a server over SSH' : t.server || 'next to an app you’ve moved');
  else add('To', 'Chosen in step 03', 'soft');
  if (r && S.reached >= 2) add('Runtime', rtName(p?.runtime || t.runtime));
  const cur = p?.savings?.current?.monthly_usd || (t.current_cost > 0 && S.reached >= 2 ? Number(t.current_cost) : 0) || r?.current_cost?.monthly_usd;
  const partial = !p?.savings && !(t.current_cost > 0 && S.reached >= 2) && r?.current_cost?.partial;
  if (cur) add('Today', `${usd(cur)}/month${partial ? ', containers only' : ''}`);
  if (p?.savings) add('After', `${usd(p.savings.new_monthly_usd)}/month`);
  else if (p?.target?.monthly_usd) add('After', `${usd(p.target.monthly_usd)}/month`);
  if (S.env.file && S.reached >= 3) add('Env file', S.env.file.split('/').pop(), 'm');
  if (p) add('Plan id', p.plan_id, 'm');
  if (p) add('Approval', S.approved ? 'Approved by you' : 'Not approved yet', S.approved ? null : 'soft');
  if (S.cutover) add('Cutover', 'Done. Next: change DNS');
  return h('aside', { class: 'side', 'aria-label': 'This migration' },
    h('div', {}, h('h2', {}, 'THIS MIGRATION'), h('dl', { class: 'facts' }, facts)),
    h('div', {}, h('h2', { class: 'soft' }, 'SAFE BY DEFAULT'), h('div', { class: 'safe' },
      ['Reading and planning change nothing.', 'Nothing is created until you approve the plan.', 'The old app stays up until you switch DNS.', 'Secret values never reach this page.']
        .map(t => [h('i', { 'aria-hidden': 'true' }), h('span', {}, t)]))));
}

function errorBox(e, retry, retryLabel) {
  if (!e) return null;
  return h('div', { class: 'err', role: 'alert' },
    h('div', { class: 'c' }, e.code || 'ERROR'),
    h('div', { class: 'm' }, e.message),
    e.hint ? h('div', { class: 'h' }, h('b', {}, 'FIX'), e.hint) : null,
    e.retry_command ? h('div', { class: 'h' }, h('b', {}, 'THEN RUN'), h('code', {}, e.retry_command)) : null,
    retry ? h('div', {}, h('button', { class: 'btn sm', type: 'button', onclick: retry }, retryLabel || 'Retry')) : null);
}

function head(n, eyebrow, title, lead) {
  return h('div', { class: 'head' },
    h('div', { class: 'kicker' }, `Step ${n} of 9${eyebrow ? ' · ' + eyebrow : ''}`),
    // Names such as acme-shop or apps-1 don't break at their hyphen.
    h('h1', {}, title.split(/(\S+-\S+)/).map((part, i) => i % 2 ? h('span', { class: 'nw' }, part) : part)),
    lead ? h('p', { class: 'lead' }, lead) : null);
}

// card is a design card; each part is a sec(...) or any node.
function card(...parts) { return h('section', { class: 'card' }, parts); }
function sec(kicker, extra, ...body) {
  return h('div', { class: 'sec' }, kicker ? h('div', { class: 'sec-h' }, h('div', { class: 'kicker' }, kicker), extra) : null, body);
}
function loading(what) { return h('span', { class: 'loading' }, what); }
function primary(label, onclick, opts = {}) {
  return h('button', { class: 'btn' + (opts.cls ? ' ' + opts.cls : ''), type: 'button', disabled: opts.disabled || opts.busy, onclick },
    opts.busy ? spinner() : null, h('span', {}, opts.busy ? opts.busyLabel || label : label));
}

/* ---------- 1. Source ---------- */

function screenSource() {
  const mode = S.source.mode;
  const tabs = h('div', { class: 'tabs', role: 'tablist' },
    h('button', { class: 'tab', type: 'button', role: 'tab', 'aria-selected': String(mode === 'file'), onclick: () => { S.source.mode = 'file'; render(); } }, 'Spec file or repo'),
    h('button', { class: 'tab', type: 'button', role: 'tab', 'aria-selected': String(mode === 'platform'), onclick: () => { S.source.mode = 'platform'; render(); } }, 'From a platform account'));
  let body;
  if (mode === 'file') {
    const det = detect(S.source.ref);
    const r = S.report;
    body = [
      h('div', { class: 'card-b' },
        h('label', { class: 'label', for: 'src' }, 'Spec file, repo folder or app reference'),
        h('div', { class: 'inline' },
          h('input', { id: 'src', type: 'text', class: 'mono big', value: S.source.ref, placeholder: 'path/to/repo', spellcheck: 'false', autocomplete: 'off',
            oninput: e => { S.source.ref = e.target.value; S.source.read = false; updateDetect(); }, onkeydown: e => { if (e.key === 'Enter') doAnalyze(); } }),
          primary(busy.analyze ? 'Reading' : 'Analyze', () => doAnalyze(), { busy: busy.analyze, busyLabel: 'Reading', disabled: !S.source.ref.trim() })),
        h('div', { class: 'detect' }, h('span', { class: 'd ' + det.state, id: 'det' }, h('i'), h('span', {}, det.text)), h('span', {}, 'Read-only: analyzing reads the app and changes nothing anywhere.')),
        errorBox(S.error),
        S.source.read && r ? h('div', { class: 'strip ok' }, h('span', {}, 'Read ', h('code', {}, S.source.ref), `: ${r.app}, ${plural((r.components || []).length, 'component')}. Nothing was changed.`),
          h('button', { class: 'link', type: 'button', onclick: () => go('analyze') }, next('analyze'))) : null),
      h('div', { class: 'sec' },
        h('div', { class: 'sec-h' }, h('div', { class: 'kicker' }, 'What PaaSOut reads · click to fill'), h('code', {}, 'paasout sources')),
        sources ? sourceGroups().map(g => h('div', { class: 'grp' }, h('div', { class: 'name' }, g.platform), h('div', { class: 'body' },
          g.methods.map(m => h('div', { class: 'method' }, h('div', { class: 'ml' }, m.label),
            h('div', { class: 'ex' }, m.examples.map(code => h('button', { class: 'exb', type: 'button', title: 'Fill the field with ' + code, onclick: () => pick(code) }, code))),
            m.hint ? h('div', { class: 'hint' }, m.hint) : null))))) : loading('Loading')),
    ];
  } else {
    const plats = platformSources();
    const src = plats.find(s => s.prefix === S.source.platform) || plats[0];
    body = [
      h('div', { class: 'card-b' },
        h('div', { class: 'label' }, 'Platform'),
        h('div', { class: 'inline' }, plats.map(s => h('button', { class: 'opt', type: 'button', 'aria-pressed': String(s.prefix === src?.prefix),
          onclick: () => { S.source.platform = s.prefix; S.source.apps = []; S.source.tokenSet = false; render(); } }, PLATFORMS[s.name.split('-')[0]] || s.title))),
        src ? h('label', { class: 'field' }, h('span', { class: 'label' }, 'Token ', h('code', { class: 'muted' }, src.token_env.join(' or '))),
          h('div', { class: 'inline' }, h('input', { id: 'tok', type: 'password', autocomplete: 'off', placeholder: S.source.tokenSet ? 'set until you stop paasout ui' : 'paste a read-only token' }),
            primary(busy['sources apps'] ? 'Listing' : 'List apps', listApps, { busy: busy['sources apps'], busyLabel: 'Listing' })),
          h('small', {}, (src.token_help ? src.token_help.replace(/,? then export [A-Z_]+=\.\.\.$/, '.') + ' ' : '') + 'Kept in memory until you stop paasout ui: never saved, never shown again.')) : null,
        h('div', { class: 'detect' }, S.source.tokenSet ? h('span', { class: 'd on' }, h('i'), h('span', {}, 'Token set until you stop paasout ui')) : null, h('span', {}, 'Read-only: listing apps changes nothing anywhere.')),
        errorBox(S.error)),
      S.source.apps?.length ? sec('Apps in this account', h('code', {}, `paasout sources apps ${S.source.platform}`),
        h('div', { class: 'list' }, S.source.apps.map(a => h('div', { class: 'li' },
          h('span', { class: 'nm' }, a.name, a.detail ? h('span', { class: 'sub' }, a.detail) : null),
          h('span', { class: 'tx mono small' }, a.ref),
          h('span', { class: 'r' }, h('button', { class: 'btn ghost sm', type: 'button', onclick: () => { S.source.mode = 'file'; doAnalyze(a.ref); } }, 'Analyze →')))))) : null,
    ];
  }
  return [head(1, 'read-only', 'Which app are we moving?', 'Point PaaSOut at the app’s spec file or repo, or list the apps in a platform account. Nothing changes until you approve a plan.'),
    card(tabs, body)];
}

// updateDetect refreshes the detection line and button as the person types, without
// re-rendering the field they're typing in.
function updateDetect() {
  const det = detect(S.source.ref);
  const el = document.getElementById('det');
  if (el) { el.className = 'd ' + det.state; el.lastChild.textContent = det.text; }
  const btn = document.querySelector('#src + .btn');
  if (btn) btn.disabled = !S.source.ref.trim() || busy.analyze;
  document.querySelector('.strip.ok')?.remove();
}

/* ---------- 2. Analyze ---------- */

function finding(g) {
  return h('div', { class: 'li' }, badge(g.severity), h('div', { class: 'tx' }, h('b', {}, g.title), h('span', { class: 'sub' }, g.detail), g.fix ? h('div', { class: 'fix' }, h('b', {}, 'FIX'), g.fix) : null));
}

function screenAnalyze() {
  const r = S.report;
  if (!r) return [head(2, '', 'Analyze'), h('p', { class: 'muted' }, 'Pick an app on step 01 first.')];
  const counts = r.counts || {};
  const moving = (r.placement || []).filter(p => p.type === 'component' && !S.keep.includes(p.name)).length;
  const comps = (r.placement || []).filter(p => p.type === 'component').length;
  const cost = r.current_cost;
  const stats = h('div', { class: 'grid3' },
    h('div', { class: 'stat' }, h('span', { class: 'kicker' }, 'Moving'), h('span', { class: 'v' }, `${moving} of ${comps}`), h('span', { class: 's' }, dbMoves().length ? `components, plus ${plural(dbMoves().length, 'database')}` : 'components; databases stay')),
    h('div', { class: 'stat' }, h('span', { class: 'kicker' }, 'Secrets'), h('span', { class: 'v' }, String((r.secret_keys || []).length)), h('span', { class: 's' }, 'values you add on step 04')),
    counts.blocker
      ? h('div', { class: 'stat' }, h('span', { class: 'kicker' }, 'Blockers'), h('span', { class: 'v st-bad' }, String(counts.blocker)), h('span', { class: 's' }, `to fix first; ${plural(counts.warning || 0, 'warning')}`))
      : h('div', { class: 'stat' }, h('span', { class: 'kicker' }, 'Warnings'), h('span', { class: 'v' }, String(counts.warning || 0)), h('span', { class: 's' }, `no blockers; ${counts.info || 0} more handled for you`)),
    h('div', { class: 'stat' }, h('span', { class: 'kicker' }, 'Today'), h('span', { class: 'v' }, cost ? usd(cost.monthly_usd) : 'unknown'),
      h('span', { class: 's' }, cost ? `per month: ${cost.basis}${cost.partial ? ', not counting databases or storage' : ''}` : 'add your bill on step 03')));

  const rows = (r.placement || []).map(p => {
    const isDB = p.type === 'database';
    const moves = isDB ? dbMoves().includes(p.name) : !S.keep.includes(p.name);
    const set = mv => {
      if (isDB) S.dbMove = mv ? [...new Set([...dbMoves(), p.name])] : dbMoves().filter(n => n !== p.name);
      else { S.keep = mv ? S.keep.filter(n => n !== p.name) : [...S.keep, p.name]; doAnalyze(); }
      save(); render();
    };
    const detail = isDB ? (moves ? 'Recreated on the server; data copied and checked table by table' : 'Stays where it is; the server connects to it') : cap1(p.detail);
    return h('div', { class: 'li' + (moves ? '' : ' kept') },
      h('span', { class: 'nm' }, p.name, h('span', { class: 'sub' }, isDB ? `${p.kind} database` : p.kind.replace('_', ' '))),
      h('span', { class: 'tx' }, detail),
      h('span', { class: 'r' }, h('span', { class: 'seg', role: 'group', 'aria-label': `${p.name}: move or stay` },
        h('button', { type: 'button', class: 'mv', 'aria-pressed': String(moves), onclick: () => set(true) }, 'Move'),
        h('button', { type: 'button', 'aria-pressed': String(!moves), onclick: () => set(false) }, 'Stay'))));
  });
  const bySev = sev => (r.gotchas || []).filter(g => g.severity === sev);
  const info = bySev('info');
  const missing = new Set(S.missing || r.missing_secrets || []);
  return [
    head(2, 'read-only', 'What moves, and what needs you?', `${r.app} on ${kindName(r.source?.kind)}${r.region ? ' in ' + r.region : ''}: ${plural((r.components || []).length, 'component')}, about ${gb(r.memory_mb)} of RAM. A server for it alone needs about ${gb(r.suggested_server_memory_mb)}.`),
    errorBox(S.error), stats,
    card(sec('What moves and what stays · click to change', h('code', {}, busy.analyze ? 'updating' : '--keep, --databases move'),
      h('div', { class: 'list' }, rows),
      r.domains?.length ? h('div', { class: 'hint' }, 'Domains: ', r.domains.join(', '), '. File storage such as Spaces always stays where it is.') : null)),
    card(sec('Gotchas · what the platform did silently', h('code', {}, `${counts.blocker || 0} blocker, ${counts.warning || 0} warning`),
      h('div', { class: 'list finds' }, [...bySev('blocker'), ...bySev('warning')].map(finding)),
      info.length ? h('details', { class: 'more' }, h('summary', {}, `${plural(info.length, 'more')} handled automatically or for your information`), h('div', { class: 'list finds' }, info.map(finding))) : null)),
    card(sec('Secrets the app needs · names only', null,
      h('div', { class: 'chips' }, (r.secret_keys || []).map(k => h('span', { class: 'kchip ' + (missing.has(k) ? 'missing' : 'have') }, k))),
      h('div', { class: 'hint' }, 'You add the values in an env file on step 04. They go from that file to the server and never reach this page.'))),
    h('div', { class: 'actions' },
      primary(next('target'), () => { loadTargets(); go('target'); }, { disabled: (counts.blocker || 0) > 0 }),
      (counts.blocker || 0) > 0 ? h('span', { class: 'muted small' }, 'Fix the blockers, then analyze the app again on step 01.') : null),
  ];
}

/* ---------- 3. Target ---------- */

function choice(pressed, onclick, title, desc, extra) {
  return h('button', { class: 'choice', type: 'button', 'aria-pressed': String(!!pressed), onclick }, h('span', { class: 't' }, title), desc ? h('span', { class: 'd' }, desc) : null, extra);
}

// shownSizes keeps the size list short: the largest too-small size, then the cheapest that fit
// (the first of them is plan's pick), plus the chosen one.
function shownSizes(list, chosen) {
  const first = list.findIndex(z => z.fits);
  const from = first < 0 ? Math.max(0, list.length - 3) : Math.max(0, first - 1);
  const out = list.slice(from, from + 5);
  const pick = list.find(z => z.slug === chosen);
  if (pick && !out.includes(pick)) out.push(pick);
  return out;
}

function screenTarget() {
  const t = S.target, r = S.report;
  if (!targets) loadTargets();
  const set = (k, v) => { t[k] = v; save(); render(); };
  const servers = S.servers || [];
  const provs = targets?.providers || [];
  const where = h('div', { class: 'choices' },
    choice(t.mode === 'new', () => set('mode', 'new'), 'A new server', 'PaaSOut creates it at a cloud provider, sized for the app'),
    choice(t.mode === 'host', () => set('mode', 'host'), 'A server you already run', 'Any Linux server you can reach over SSH'),
    choice(t.mode === 'server', () => set('mode', 'server'), 'Next to an app you’ve moved', servers.length
      ? servers.map(s => `${s.name} · ${(s.apps || []).join(', ') || 'no apps yet'}`).join('; ')
      : 'None yet: after your first move, its server shows up here'));
  let detail;
  if (t.mode === 'new') {
    const need = newServerNeed();
    const prov = provs.find(p => p.name === t.provider);
    // Alternatives need one of them; a provider that needs every one (an id and a secret) gets a field each.
    const envs = prov ? (prov.token_all_required ? prov.token_env : prov.token_env.slice(0, 1)) : [];
    // Sizes listed means the token works: it was exported before `paasout ui` (or set by the demo).
    const sizesOK = info.demo || (!!S.sizesFor && !S.sizesError && !busy['targets sizes']);
    setTimeout(loadSizes);
    detail = [
      h('div', { class: 'grid3' },
        h('label', { class: 'field' }, h('span', { class: 'label' }, 'Provider'), h('select', { onchange: e => { t.size = ''; set('provider', e.target.value); } },
          (provs.length ? provs : [{ name: 'hetzner', title: 'Hetzner Cloud' }]).map(p => h('option', { value: p.name, selected: p.name === t.provider ? 'selected' : null }, p.title)))),
        h('label', { class: 'field' }, h('span', { class: 'label' }, 'Region'), h('input', { type: 'text', class: 'mono', value: t.region, placeholder: 'nearest to the app', oninput: e => { t.region = e.target.value; save(); }, onchange: () => render() })),
        h('label', { class: 'field' }, h('span', { class: 'label' }, 'Server name'), h('input', { type: 'text', class: 'mono', value: t.server, placeholder: 'apps-1', oninput: e => { t.server = e.target.value; save(); } }))),
      envs.length ? h('div', { class: 'field' }, h('span', { class: 'label' }, `${prov.title} ${envs.length > 1 ? 'credentials' : 'token'} `, h('code', { class: 'muted' }, prov.token_env.join(prov.token_all_required ? ' and ' : ' or '))),
        h('div', { class: 'inline' }, envs.map(env => h('input', { id: 'ptok-' + env, type: 'password', 'data-provider-token': env, 'aria-label': env, autocomplete: 'off', spellcheck: 'false',
          placeholder: S.provTokens[env] ? 'set until you stop paasout ui' : sizesOK ? 'set in your environment' : envs.length > 1 ? env : 'paste a token',
          onkeydown: e => { if (e.key === 'Enter') setProviderTokens(); } })),
          primary('Set', setProviderTokens)),
        h('small', {}, (prov.token_help ? prov.token_help.replace(/,? then export [A-Z_]+=\.\.\.$/, '.') + ' ' : '') + 'Kept in memory until you stop paasout ui: never saved, never shown again. Planning only reads sizes and prices; the server is created, and billed, only after you approve the plan.')) : null,
      h('div', { class: 'field' }, h('span', { class: 'label' }, 'Size'), h('small', {}, `The app needs about ${gb(need)}, with room for builds.`,
        busy['targets sizes'] ? ' Reading sizes…' : S.sizesError ? ` Sizes show here once the token is set (${S.sizesError.message}).` : '')),
      h('div', { class: 'choices' },
        choice(!t.size, () => set('size', ''), 'Cheapest that fits', 'PaaSOut picks the smallest shared-CPU size with room for the app and its builds', h('span', { class: 'p' }, 'auto')),
        shownSizes(S.sizes || [], t.size).map(z => choice(t.size === z.slug, () => set('size', z.slug), z.slug, `${gb(z.memory_mb)} RAM · ${z.vcpus} vCPU · ${z.disk_gb} GB disk`,
          [h('span', { class: 'p' }, `${usd(z.price_monthly_usd)}/month`), z.suggested ? h('span', { class: 'flag' }, badge('ok', 'PaaSOut’s pick')) : !z.fits ? h('span', { class: 'flag' }, badge('warning', 'too small')) : null]))),
    ];
  } else if (t.mode === 'host') {
    detail = h('div', { class: 'grid2' },
      h('label', { class: 'field' }, h('span', { class: 'label' }, 'SSH address'), h('input', { type: 'text', class: 'mono', value: t.host, placeholder: 'root@203.0.113.10', oninput: e => { t.host = e.target.value; save(); } }), h('small', {}, 'PaaSOut connects with your own SSH keys. Planning only looks; it changes nothing on the server.')),
      h('label', { class: 'field' }, h('span', { class: 'label' }, 'Name it'), h('input', { type: 'text', class: 'mono', value: t.server, placeholder: 'apps-1', oninput: e => { t.server = e.target.value; save(); } })));
  } else {
    detail = servers.length ? h('div', { class: 'choices' }, servers.map(s => choice(t.server === s.name, () => set('server', s.name), s.name,
      `${provName(s.provider)}${s.region ? ' · ' + s.region : ''}${s.memory_mb ? ' · ' + gb(s.memory_mb) : ''}`, h('span', { class: 'p' }, (s.apps || []).join(', ') || 'No apps yet'))))
      : h('p', { class: 'muted' }, 'None yet: after your first move, its server shows up here. For now, choose a new server or one you already run.');
  }
  const rts = targets?.runtimes || [{ name: 'compose', title: 'Docker Compose + Caddy' }];
  return [
    head(3, 'read-only', 'Where does it go?', 'A new server, one you already run, or next to an app you’ve moved before. Choosing changes nothing: planning only looks.'),
    errorBox(S.error),
    card(sec('Server', h('code', {}, '--new, --host, --server'), h('div', { class: 'stack' }, where, detail))),
    card(sec('Runtime · what runs the app afterwards', h('code', {}, '--runtime'), h('div', { class: 'choices' },
      rts.map(rt => choice(t.runtime === rt.name, () => set('runtime', rt.name), rt.title, rt.name === 'compose' ? 'The default: plain files you can read, no dashboard to run' : null))))),
    h('div', { class: 'grid2' },
      card(sec('Databases', h('a', { href: '#', onclick: e => { e.preventDefault(); go('analyze'); } }, 'Change on step 02'), h('div', { class: 'chips' },
        databaseNames().map(d => h('span', { class: 'kchip ' + (dbMoves().includes(d) ? 'have' : '') }, `${d}: ${dbMoves().includes(d) ? 'moves' : 'stays'}`))),
        !databaseNames().length ? h('p', { class: 'muted small' }, 'No databases.') : null)),
      card(sec('Today’s cost', h('code', {}, '--current-cost'), h('label', { class: 'field' }, h('span', { class: 'label' }, 'Your monthly bill, in USD'),
        h('input', { type: 'number', min: '0', step: '0.01', value: t.current_cost || '', placeholder: r?.current_cost ? String(r.current_cost.monthly_usd) : 'from your bill', oninput: e => { t.current_cost = Number(e.target.value) || 0; save(); } }),
        h('small', {}, 'Used only to show what you save. Leave out what stays where it is, such as Spaces.'))))),
    card(sec('What PaaSOut sets up on the server · untick to skip', h('code', {}, '--skip'), h('div', { class: 'grid2' },
      FEATURES.map(([id, title, desc]) => h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: !t.skip.includes(id), onchange: e => { t.skip = e.target.checked ? t.skip.filter(s => s !== id) : [...t.skip, id]; save(); } }),
        h('span', {}, h('b', {}, title), h('br'), h('span', { class: 'muted small' }, desc))))))),
    h('div', { class: 'actions' }, primary(next('secrets'), () => go('secrets'))),
  ];
}

/* ---------- 4. Secrets ---------- */

function screenSecrets() {
  const r = S.report;
  const keys = r?.secret_keys || [];
  const missing = S.missing || r?.missing_secrets || keys;
  const mode = S.env.mode || 'existing';
  const ready = S.env.file && missing.length === 0;
  const tabs = h('div', { class: 'tabs', role: 'tablist' },
    h('button', { class: 'tab', type: 'button', role: 'tab', 'aria-selected': String(mode === 'existing'), onclick: () => { S.env.mode = 'existing'; render(); } }, 'Use an env file I have'),
    h('button', { class: 'tab', type: 'button', role: 'tab', 'aria-selected': String(mode === 'new'), onclick: () => { S.env.mode = 'new'; render(); } }, 'Write a new env file'));
  const body = mode === 'existing'
    ? h('div', { class: 'card-b' }, h('label', { class: 'label', for: 'envpath' }, 'Env file'),
      h('div', { class: 'inline' }, h('input', { id: 'envpath', type: 'text', class: 'mono big', value: S.env.file, placeholder: './shop.env', spellcheck: 'false', onkeydown: e => { if (e.key === 'Enter') doCheckEnv(); } }),
        primary('Check the file', doCheckEnv, { busy: busy.analyze, busyLabel: 'Checking' })),
      h('div', { class: 'detect' }, h('span', {}, 'One KEY=VALUE per line. This page reads only the names, to see what’s missing.')))
    : h('div', { class: 'card-b' },
      h('label', { class: 'field' }, h('span', { class: 'label' }, 'Save as a new file'), h('input', { id: 'newpath', type: 'text', class: 'mono', value: `./${r?.app || 'app'}.env`, spellcheck: 'false' }),
        h('small', {}, 'Only you can read it (permissions 0600). It never overwrites a file. Keep it out of git.')),
      h('div', { class: 'grid2' }, keys.map(k => h('label', { class: 'field' }, h('span', { class: 'label mono' }, k),
        h('input', { type: 'password', 'data-secret': k, autocomplete: 'off', spellcheck: 'false', placeholder: missing.includes(k) ? 'value' : 'already set' })))),
      h('div', { class: 'row' }, primary('Save the file', doWriteEnv, { busy: busy.envfile, busyLabel: 'Saving' }),
        h('span', { class: 'muted small' }, 'The values go into the file, then this page clears them.')));
  return [
    head(4, '', 'Where do the secret values come from?', `${r?.app || 'The app'} needs ${plural(keys.length, 'secret value')} that the platform kept for it. They go from a file on this machine straight to the server; this page only ever shows their names.`),
    errorBox(S.error),
    card(sec('Values needed · names only', h('code', {}, missing.length ? `${missing.length} missing` : 'all present'),
      h('div', { class: 'chips' }, keys.map(k => h('span', { class: 'kchip ' + (missing.includes(k) ? 'missing' : 'have') }, (missing.includes(k) ? '' : '✓ ') + k))))),
    card(tabs, body,
      ready ? h('div', { class: 'sec' }, h('div', { class: 'strip ok' }, h('span', {}, `All ${plural(keys.length, 'value')} are in `, h('code', {}, S.env.file.split('/').pop()), S.env.written ? ' (0600). Nothing is missing.' : '. Nothing is missing.'))) : null),
    h('div', { class: 'actions' },
      primary('Make the plan', doPlan, { busy: busy.plan, busyLabel: 'Planning', disabled: !S.env.file }),
      busy.plan ? h('span', { class: 'muted small' }, S.planProgress || 'Reading the server and prices') : !S.env.file ? h('span', { class: 'muted small' }, 'Choose or write an env file first.') : missing.length ? h('span', { class: 'muted small' }, 'You can plan now, but every value must be in the file before the deploy.') : h('span', { class: 'muted small' }, 'Planning reads prices and changes nothing.')),
  ];
}

/* ---------- 5. Plan ---------- */

function moneyBand(s, target) {
  if (s?.current && s.monthly_savings_usd > 0) {
    const pct = Math.round(100 * s.monthly_savings_usd / s.current.monthly_usd);
    return h('div', { class: 'money' },
      h('div', {}, h('div', { class: 'kicker' }, 'Per month'), h('div', { class: 'big' }, h('span', { class: 'from' }, usd(s.current.monthly_usd)), h('span', { class: 'arr' }, '→'), usd(s.new_monthly_usd), h('span', { class: 'per' }, '/month'))),
      h('div', {}, h('div', { class: 'say' }, `About ${usd(Math.round(s.annual_savings_usd))} a year saved (${pct}% less).`), h('div', { class: 'basis' }, `Today: ${s.current.basis}. After: ${s.new_basis}.`)));
  }
  if (target?.monthly_usd) return h('div', { class: 'stat' }, h('span', { class: 'kicker' }, 'New cost'), h('span', { class: 'v' }, `${usd(target.monthly_usd)}/month`), h('span', { class: 's' }, 'for the new server. Add today’s bill on step 03 to see what you save.'));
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
  return card(sec('Capacity', c.fits ? badge('ok', 'fits') : badge('warning', 'tight'),
    h('div', { class: 'stack' },
      h('div', { class: 'row' }, h('b', {}, `${gb(used)} of ${gb(c.server_memory_mb)}`), h('span', { class: 'muted small' }, c.disk_free_gb ? `${c.disk_free_gb} GB disk` : '')),
      bar,
      h('div', { class: 'legend' }, h('span', {}, h('i', { class: 'app' }), `this app ${c.this_app_memory_mb} MB`),
        c.other_apps_memory_mb ? h('span', {}, h('i', { class: 'oth' }), `other apps ${c.other_apps_memory_mb} MB`) : null,
        h('span', {}, h('i', { class: 'sys' }), `system ~${c.overhead_mb} MB`)))));
}

function screenPlan() {
  const p = S.plan;
  if (!p) return [head(5, '', 'Plan'), h('p', { class: 'muted' }, 'Make the plan on step 04 first.')];
  const t = p.target;
  const blockers = (p.gotchas || []).filter(g => g.severity === 'blocker');
  const warnings = (p.gotchas || []).filter(g => g.severity === 'warning');
  const where = t.new ? `a new ${provName(t.provider)} server, ${t.server} (${t.size} in ${t.region})` : `${t.server} (${t.host})`;
  const missing = p.missing_secrets || [];
  const canApprove = !blockers.length && !missing.length;
  return [
    head(5, 'nothing has changed yet', 'Here’s the plan. Does it look right?', `Move ${p.app} to ${where}, run by ${rtName(p.runtime)}. Every change is listed below. If anything changes, the plan gets a new id.`),
    errorBox(S.error),
    moneyBand(p.savings, t),
    card(sec('What happens, in order', h('code', {}, p.plan_id),
      h('ol', { class: 'acts' }, (p.actions || []).map(a => h('li', {},
        h('span', { class: 't' }, a.title), badge(a.effect), a.detail ? h('span', { class: 'd' }, a.detail) : null))))),
    h('div', { class: 'grid2' },
      capacity(p.capacity),
      card(sec('What moves and what stays', null, h('div', { class: 'list' }, (p.placement || []).map(pl => h('div', { class: 'li' + (pl.moves ? '' : ' kept') },
        h('span', { class: 'nm' }, pl.name), h('span', { class: 'tx small' }, pl.type === 'database' ? `${pl.kind} database` : pl.kind.replace('_', ' ')),
        h('span', { class: 'r' }, pl.moves ? badge('moves', 'moves') : badge('read', 'stays')))))))),
    blockers.length || warnings.length ? card(sec('Before you approve', h('code', {}, `${plural(blockers.length, 'blocker')}, ${plural(warnings.length, 'warning')}`),
      h('div', { class: 'list finds' }, [...blockers, ...warnings].map(finding)))) : null,
    missing.length ? errorBox({ code: 'MISSING_SECRETS', message: `${plural(missing.length, 'secret value')} missing: ${missing.join(', ')}`, hint: 'add them to the env file on step 04, then make the plan again' }) : null,
    h('div', { class: 'actions' },
      primary('Review and approve →', () => go('approve'), { cls: 'go lg', disabled: !canApprove }),
      h('a', { class: 'btn ghost', href: '/api/plan-file?path=' + encodeURIComponent(S.planFile), download: S.planFile.split('/').pop() }, 'Download plan file'),
      h('code', { class: 'muted small' }, S.planFile)),
  ];
}

/* ---------- 6. Approve ---------- */

function screenApprove() {
  const p = S.plan;
  if (!p) return [head(6, '', 'Approve'), h('p', { class: 'muted' }, 'Make the plan on step 04 first.')];
  const paid = (p.actions || []).filter(a => a.effect === 'costs-money');
  const rest = (p.actions || []).filter(a => a.effect !== 'costs-money');
  return [
    head(6, 'your decision', 'Do you approve this plan?', 'When you approve, PaaSOut starts carrying out exactly this plan, and nothing else.'),
    errorBox(S.error),
    h('section', { class: 'decide' },
      h('div', { class: 'row' }, h('span', { class: 'kicker' }, 'You’re approving'), h('span', { class: 'id' }, p.plan_id), h('span', { class: 'sp' }), badge('approve', 'a person’s step')),
      h('ul', {},
        paid.map(a => h('li', {}, h('b', {}, a.title), '. Your provider bills it from the moment it’s created.')),
        h('li', {}, `${plural(rest.length, 'more step')} to set up the server and deploy the app, as listed on the plan (step 05).`),
        h('li', {}, 'The old app keeps running, untouched, until you cut over. Cutover asks you again.')),
      h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: S.readPlan, onchange: e => { S.readPlan = e.target.checked; render(); } }),
        h('span', {}, `I’ve read ${p.plan_id} and want PaaSOut to carry it out now.`)),
      h('div', { class: 'actions' }, primary('Approve and apply', doApprove, { cls: 'go lg', disabled: !S.readPlan, busy: busy.approve, busyLabel: 'Approving' }),
        h('button', { class: 'btn ghost', type: 'button', onclick: () => go('plan') }, 'Back to the plan'))),
    h('div', { class: 'note' }, h('span', {}, 'This records the same approval as ', h('code', {}, `paasout approve ${S.planFile}`),
      ', for this plan id only: if anything changes, the plan gets a new id and needs a new approval. ', h('b', {}, 'Agents can’t approve'), ': only a person at this machine can.')),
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
      run?.status === 'running' ? h('span', { class: 'live' }, 'LIVE') : run?.status === 'ok' ? h('span', {}, 'done') : run?.status === 'error' ? h('span', {}, 'stopped') : null),
    log);
}

function screenDeploy() {
  const p = S.plan, run = S.run;
  if (!p) return [head(7, '', 'Deploy'), h('p', { class: 'muted' }, 'Approve the plan on step 06 first.')];
  const actions = p.actions || [];
  const states = stepStates(actions, run);
  const done = states.filter(s => s === 'done').length;
  const title = run?.status === 'ok' ? `${p.app} is running on ${p.target.server}` : run?.status === 'error' ? 'The deploy stopped. Nothing is lost.' : `Deploying ${p.app}…`;
  const meter = h('div', { class: 'meter' }, h('i'));
  meter.firstChild.style.width = `${Math.round(100 * done / Math.max(1, actions.length))}%`;
  const o = S.outcome;
  return [
    head(7, 'applying the approved plan', title, run?.status === 'error' ? 'Fix what it says, then retry. The approval still holds, and steps already done aren’t repeated.' : `Live from the server. The old app on ${kindName(S.report?.source?.kind || p.source?.kind)} is untouched.`),
    h('div', { class: 'stack' }, h('div', { class: 'row' }, h('span', { class: 'kicker' }, `${done} of ${actions.length} steps`), h('span', { class: 'sp' }), run?.status === 'running' ? h('span', { class: 'live' }, 'RUNNING') : null), meter),
    run?.status === 'error' ? errorBox(run.error, doApply, 'Retry the deploy') : null,
    run?.status === 'ok' && o ? h('div', { class: 'strip ok' }, h('span', {}, h('b', {}, `${o.app} is running on ${o.server}`), ` (${o.address}). The old app is untouched.`),
      h('button', { class: 'link', type: 'button', onclick: () => { go('preview'); doVerify(); } }, next('preview'))) : null,
    h('div', { class: 'deploy' },
      card(h('ol', { class: 'prog' }, actions.map((a, i) => h('li', { class: states[i] }, h('span', { class: 's', 'aria-hidden': 'true' }, states[i] === 'done' ? '✓' : states[i] === 'fail' ? '!' : ''), h('span', {}, a.title))))),
      terminal(`apply · ${S.planFile}`, run)),
  ];
}

/* ---------- 8. Preview ---------- */

function screenPreview() {
  const o = S.outcome, v = S.verify;
  if (!o) return [head(8, '', 'Preview'), h('p', { class: 'muted' }, 'Deploy the app on step 07 first.')];
  const checks = v?.checks || [];
  const ok = checks.length && checks.every(c => !c.error && c.status < 500);
  return [
    head(8, 'only you know this address', 'Does it work? Try it before anyone else does.', 'The app runs on the server with a copy of your data. Your domain still points at the old platform, so customers see nothing yet.'),
    errorBox(S.error),
    card(sec('Preview URL', h('code', {}, 'paasout verify'),
      h('div', { class: 'url' }, h('a', { class: 'big', href: o.preview_url, target: '_blank', rel: 'noopener noreferrer' }, o.preview_url), h('span', { class: 'sp' }),
        h('a', { class: 'btn ghost sm', href: o.preview_url, target: '_blank', rel: 'noopener noreferrer', 'aria-label': 'Open the preview in a new tab' }, 'Open ↗'),
        primary('Check again', doVerify, { cls: 'sm', busy: busy.verify, busyLabel: 'Checking' })))),
    h('div', { class: 'grid2' },
      card(sec('HTTP checks', v ? (ok ? badge('ok', 'all pass') : badge('error', 'failing')) : busy.verify ? loading('checking') : null,
        h('div', { class: 'list' }, checks.map(c => h('div', { class: 'li' },
          h('span', { class: 'nm' }, c.error ? h('span', { class: 'st-bad' }, 'FAIL') : h('span', { class: c.status < 400 ? 'st-ok' : 'st-bad' }, String(c.status))),
          h('span', { class: 'tx mono small' }, c.url.replace(/^https:\/\/[^/]+/, '') || '/', c.error ? h('span', { class: 'sub' }, c.error) : null),
          h('span', { class: 'r m muted' }, c.ms ? `${c.ms} ms` : '')))))),
      card(sec('Containers', h('code', {}, v?.runtime || ''), h('div', { class: 'list' }, (v?.containers || []).map(c => {
        const [name, ...rest] = c.split(' ');
        return h('div', { class: 'li' }, h('span', { class: 'nm' }, name), h('span', { class: 'tx muted small' }, rest.join(' ')));
      }))))),
    v?.dns?.length ? card(sec('DNS · you switch it after cutover', null, h('div', { class: 'list' }, v.dns.map(d => h('div', { class: 'li' },
      h('span', { class: 'nm' }, d.domain), h('span', { class: 'tx mono small muted' }, (d.addresses || []).join(', ')),
      h('span', { class: 'r' }, d.points_here ? h('span', { class: 'st-ok' }, 'points here') : h('span', { class: 'st-wait' }, 'still the old platform'))))))) : null,
    card(sec('Test it, then cut over', null, h('ol', { class: 'todo' },
      ['Click through the main pages on the preview URL, and sign in.', 'Check the data looks right: the deploy log has each table’s row count.',
        'Lower your domain’s DNS TTL to 300 seconds, ideally a day ahead.', 'Stop the old app’s writes (maintenance mode, or scale it to zero). Then cut over.']
        .map((t, i) => h('li', {}, h('span', { class: 'n' }, pad(i + 1)), h('span', {}, t)))))),
    h('div', { class: 'actions' }, primary(next('cutover'), () => go('cutover')),
      h('span', { class: 'muted small' }, 'No rush: the old app keeps serving until you switch.')),
  ];
}

/* ---------- 9. Cutover ---------- */

function screenCutover() {
  const p = S.plan, c = S.cutover;
  if (!p) return [head(9, '', 'Cutover'), h('p', { class: 'muted' }, 'Deploy the app on step 07 first.')];
  if (!c) {
    const running = S.cutoverRun?.status === 'running';
    return [
      head(9, 'its own approval', running ? 'Cutting over…' : 'Ready to cut over?', 'A final copy replaces the server’s test data with the old database’s, checks every table’s row count, and restarts the app. Then you change DNS.'),
      errorBox(S.error), S.cutoverRun?.status === 'error' ? errorBox(S.cutoverRun.error, doCutover, 'Retry the cutover') : null,
      h('section', { class: 'decide' },
        h('div', { class: 'row' }, h('span', { class: 'kicker' }, 'Cutover of'), h('span', { class: 'id' }, p.app), h('span', { class: 'muted small' }, `on ${p.target.server}`), h('span', { class: 'sp' }), badge('destructive', 'replaces the server’s data')),
        h('ul', {}, (p.data_copies || []).map(d => h('li', {}, 'Final copy of ', h('b', {}, d.database), ` (${d.engine}) from `, h('code', {}, d.from), '.')),
          !(p.data_copies || []).length ? h('li', {}, 'No data to copy: it restarts the app and lists the DNS records.') : null,
          h('li', {}, 'It refuses to finish if any table’s row count differs.')),
        h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: S.oldStopped, disabled: running, onchange: e => { S.oldStopped = e.target.checked; render(); } }),
          h('span', {}, 'The old app has stopped writing to its database (maintenance mode, or scaled to zero).')),
        h('div', { class: 'actions' }, primary('Approve cutover and run it', doCutover, { cls: 'go lg', disabled: !S.oldStopped, busy: running || busy.approve, busyLabel: 'Cutting over' }))),
      h('div', { class: 'note' }, h('span', {}, 'This records the same approval as ', h('code', {}, `paasout approve ${S.planFile} --cutover`), ', for this server, these data sources and this env file only: if one of them changes, it asks you again.')),
      S.cutoverRun ? terminal(`cutover · ${S.planFile}`, S.cutoverRun) : null,
    ];
  }
  return [
    head(9, 'done on the server', `${c.app} is ready on ${c.server}. Switch DNS to go live.`, 'The final copy matched table by table and the app restarted. Change these records at your DNS provider.'),
    errorBox(S.error),
    p.savings ? moneyBand(p.savings) : null,
    S.share ? h('div', { class: 'share' }, h('code', {}, S.share), h('button', { type: 'button', onclick: () => copy(S.share) }, 'Copy text')) : null,
    card(sec('Change these DNS records', primary('Check DNS', doVerify, { cls: 'sm', busy: busy.verify, busyLabel: 'Checking' }),
      h('div', { class: 'list' }, (c.dns || []).map(d => h('div', { class: 'li' },
        h('span', { class: 'nm' }, d.domain),
        h('span', { class: 'tx' }, h('span', { class: 'mono' }, `${d.type} ${d.value}`), h('span', { class: 'sub' }, 'was ', d.previous || (d.current || []).join(', ') || 'unknown')),
        h('span', { class: 'r' }, d.points_here ? h('span', { class: 'st-ok' }, 'done') : h('button', { class: 'btn ghost sm', type: 'button', 'aria-label': `Copy value for ${d.domain}`, onclick: () => copy(d.value) }, 'Copy value'))))))),
    card(sec('Final data copy', badge('ok', 'every table matches'), h('div', { class: 'list' }, (c.data || []).map(d => h('div', { class: 'li' },
      h('span', { class: 'nm' }, d.database, h('span', { class: 'sub' }, d.engine)), h('span', { class: 'tx mono small muted' }, d.from),
      h('span', { class: 'r m' }, `${d.tables} tables · ${num(d.rows)} rows`)))))),
    card(sec('If you need to go back', h('code', {}, 'paasout docs cutover'), h('p', { class: 'small' }, c.rollback))),
  ];
}

/* ---------- servers panel ---------- */

function serversPanel() {
  if (!S.panel) return null;
  const close = () => { S.panel = false; render(); };
  const list = S.servers;
  return [h('div', { class: 'scrim', onclick: close }),
    h('aside', { class: 'panel', 'aria-label': 'Apps on my servers', role: 'dialog' },
      h('div', { class: 'ph' }, h('h2', {}, 'Apps on my servers'), h('span', { class: 'kicker' }, 'read-only'), h('span', { class: 'sp' }), h('button', { class: 'icon-btn', type: 'button', 'aria-label': 'Close', onclick: close }, '×')),
      h('div', { class: 'pb' },
        !list ? loading('Loading servers') : !list.length ? h('p', { class: 'muted' }, 'None yet. After your first move, its server and apps show up here.') : list.map(s => {
          const d = S.serverDetails[s.name];
          const apps = d?.apps || (s.apps || []).map(a => ({ app: a }));
          return h('div', { class: 'srv' },
            h('div', { class: 'sh' }, h('b', {}, s.name), h('span', { class: 'muted small' }, provName(s.provider))),
            h('div', { class: 'meta' }, [s.host, s.region, s.size, s.memory_mb ? gb(s.memory_mb) : ''].filter(Boolean).join(' · ')),
            d ? h('div', { class: 'meta' }, `${d.os} · ${gb(d.memory_available_mb)} free · ${d.disk_free_gb} GB disk · Docker ${d.docker || 'none'}`) : null,
            h('div', { class: 'apps' }, apps.length ? apps.map(a => h('div', { class: 'app' }, h('b', {}, a.app), a.domains?.length ? h('span', { class: 'muted small' }, a.domains.join(', ')) : null, a.memory_mb ? h('span', { class: 'mem' }, `${a.memory_mb} MB`) : null)) : h('span', { class: 'muted small' }, 'No apps yet'),
              !d ? h('div', { class: 'row' }, h('button', { class: 'btn ghost sm', type: 'button', disabled: busy['servers inspect'], onclick: () => inspect(s.name), 'aria-label': `Inspect ${s.name}` }, 'Inspect')) : null));
        })))];
}

/* ---------- render ---------- */

const SCREEN_FNS = { source: screenSource, analyze: screenAnalyze, target: screenTarget, secrets: screenSecrets, plan: screenPlan, approve: screenApprove, deploy: screenDeploy, preview: screenPreview, cutover: screenCutover };

function render() {
  const active = document.activeElement;
  const focusId = active?.id, sel = active && 'selectionStart' in active ? [active.selectionStart, active.selectionEnd] : null;
  const logs = [...document.querySelectorAll('.log')].map(l => l.scrollHeight - l.scrollTop - l.clientHeight < 40);
  const frag = [topBar(), stepper(), h('div', { class: 'page' }, h('main', { id: 'main' }, (SCREEN_FNS[S.screen] || screenSource)()), sidebar()), serversPanel()];
  $app.replaceChildren(...frag.flat().filter(Boolean));
  document.title = `PaaSOut · ${STEPS.find(s => s[0] === S.screen)?.[1] || ''}${info.demo ? ' (demo)' : ''}`;
  document.querySelectorAll('.log').forEach((l, i) => { if (logs[i] !== false) l.scrollTop = l.scrollHeight; });
  if (focusId) {
    const el = document.getElementById(focusId);
    if (el && el !== document.activeElement) { el.focus(); if (sel && el.setSelectionRange) try { el.setSelectionRange(...sel); } catch (_) { /* not a text input */ } }
  }
}

async function start() {
  const q = new URLSearchParams(location.search);
  let theme = q.get('theme');
  try { theme = theme || localStorage.getItem('paasout-theme'); } catch (_) { /* private mode */ }
  if (theme !== 'light' && theme !== 'dark') theme = matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
  document.documentElement.dataset.theme = theme;
  try { info = await (await fetch('/api/info')).json(); } catch (_) { /* rendered as offline below */ }
  shot = info.demo && q.has('shot');
  const path = location.pathname.replace(/\/+$/, '');
  const demoScreen = path.startsWith('/demo/') ? path.slice(6) : '';
  const loadSources = api('sources', {}).then(({ result }) => { sources = result?.data || []; });
  if (info.demo && demoScreen) {
    const st = await (await fetch('/api/demo/state?screen=' + encodeURIComponent(demoScreen))).json();
    if (st.error) { S.error = st.error; } else {
      Object.assign(S, st);
      // A variant such as deploy-error or secrets-ready is a state of its step's screen.
      S.screen = demoScreen === 'servers' ? 'plan' : SCREENS.find(s => demoScreen === s || demoScreen.startsWith(s + '-')) || 'source';
      S.source = Object.assign(fresh().source, st.source);
      S.env = Object.assign(fresh().env, st.env || {});
      S.reached = SCREENS.indexOf(S.screen);
    }
  } else {
    try { const saved = JSON.parse(sessionStorage.getItem('paasout-ui') || 'null'); if (saved) S = Object.assign(fresh(), saved); } catch (_) { /* start fresh */ }
    const want = path.slice(1);
    if (SCREENS.includes(want) && SCREENS.indexOf(want) <= S.reached) S.screen = want;
  }
  await loadSources;
  render();
  if (S.screen === 'target') loadTargets();
  window.addEventListener('popstate', () => {
    const want = location.pathname.replace(/^\/(demo\/)?/, '');
    if (SCREENS.includes(want)) { S.screen = want; render(); }
  });
}

start();
