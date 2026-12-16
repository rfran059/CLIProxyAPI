'use strict';
// Browser-behaviour regression harness for the Model Transparency dashboard.
// Runs the real changelog.js against a minimal DOM/fetch stub and resolves
// DELAYED responses after Forget / 401 to prove the UI stays locked and the
// management key is never re-persisted after the session is invalidated.
const fs = require('fs');
const path = require('path');
const vm = require('vm');
const scriptPath = process.argv[2] || path.join(__dirname, '..', 'web', 'changelog.js');
const code = fs.readFileSync(scriptPath, 'utf8');
const KEY = 'cpa.model-transparency.management-key';
const GENKEY = KEY + '.storage-gen';

function makeStorage(initial) {
  const map = Object.assign({}, initial || {});
  const subscribers = [];
  let autoEvents = false;
  let deferEvents = false;
  const eventQueue = [];
  const notify = (key, oldValue, newValue) => {
    if (!autoEvents) return;
    const ev = { key, oldValue, newValue };
    if (deferEvents) { eventQueue.push(ev); return; }
    for (const fn of subscribers.slice()) fn(ev);
  };
  return {
    map,
    cleared: false,
    subscribers,
    get autoEvents() { return autoEvents; },
    set autoEvents(v) { autoEvents = !!v; },
    get deferEvents() { return deferEvents; },
    set deferEvents(v) { deferEvents = !!v; },
    deliverEvents() {
      const q = eventQueue.splice(0);
      for (const ev of q) for (const fn of subscribers.slice()) fn(ev);
    },
    get length() { return Object.keys(map).length; },
    key(i) { const keys = Object.keys(map); return i >= 0 && i < keys.length ? keys[i] : null; },
    getItem(k) { k = String(k); return Object.prototype.hasOwnProperty.call(map, k) ? map[k] : null; },
    setItem(k, v) {
      k = String(k); v = String(v);
      const old = Object.prototype.hasOwnProperty.call(map, k) ? map[k] : null;
      map[k] = v;
      if (old !== v) notify(k, old, v);
    },
    removeItem(k) {
      k = String(k);
      if (Object.prototype.hasOwnProperty.call(map, k)) {
        const old = map[k];
        delete map[k];
        notify(k, old, null);
      }
    },
    clear() {
      this.cleared = true;
      const keys = Object.keys(map);
      for (const k of keys) delete map[k];
      if (keys.length && autoEvents) {
        const ev = { key: null, oldValue: null, newValue: null };
        if (deferEvents) eventQueue.push(ev);
        else for (const fn of subscribers.slice()) fn(ev);
      }
    },
  };
}

function makeEl(id) {
  const el = {
    id, hidden: false, textContent: '', value: '', className: '', disabled: false,
    checked: false, dataset: {}, attrs: {}, children: [], listeners: {}, lang: '',
    classList: {
      contains(c) { return String(el.className).split(/\s+/).includes(c); },
      add() {}, remove() {}, toggle() {},
    },
    addEventListener(type, fn) { (el.listeners[type] || (el.listeners[type] = [])).push(fn); },
    setAttribute(k, v) { el.attrs[k] = String(v); },
    getAttribute(k) { return el.attrs[k] === undefined ? null : el.attrs[k]; },
    append(...nodes) { el.children.push(...nodes); },
    appendChild(n) { el.children.push(n); return n; },
    replaceChildren(...nodes) { el.children = nodes; },
    insertRow() { const row = makeEl('row'); el.children.push(row); return row; },
    insertCell() { const cell = makeEl('cell'); el.children.push(cell); return cell; },
    createTHead() { return { insertRow() { return makeEl('thead-row'); } }; },
    createTBody() { return { insertRow() { return makeEl('tbody-row'); } }; },
    querySelector() { return makeEl('q'); },
    focus() {},
    click() { for (const fn of (el.listeners.click || [])) fn({ preventDefault() {} }); },
  };
  return el;
}

function makeLockState() {
  const queue = [];
  const held = [];
  let paused = false;
  let rejectAll = false;
  let holdAfter = false;
  return {
    queue,
    request(name, fn) {
      return new Promise((resolve, reject) => {
        if (rejectAll) { reject(new Error('credential lock rejected')); return; }
        const run = () => {
          try {
            Promise.resolve(fn()).then((v) => {
              if (holdAfter) held.push(() => resolve(v));
              else resolve(v);
            }, reject);
          } catch (err) { reject(err); }
        };
        if (paused) queue.push(run); else run();
      });
    },
    pause() { paused = true; },
    resume() { paused = false; while (queue.length) queue.shift()(); },
    reject(v) { rejectAll = !!v; },
    holdAfter(v) { holdAfter = !!v; },
    releaseHeld() { holdAfter = false; while (held.length) held.shift()(); },
  };
}
function boot(initialStorage, sharedStorage, initialSession, options) {
  const opts = options || {};
  const registry = {};
  const docListeners = {};
  const winListeners = {};
  const document = {
    documentElement: makeEl('html'),
    title: '',
    hidden: false,
    getElementById(id) {
      if (!registry[id]) registry[id] = makeEl(id);
      return registry[id];
    },
    createElement(tag) { return makeEl(tag); },
    querySelectorAll() { return []; },
    addEventListener(type, fn) { (docListeners[type] || (docListeners[type] = [])).push(fn); },
  };
  const window = {
    addEventListener(type, fn) { (winListeners[type] || (winListeners[type] = [])).push(fn); },
    setInterval() { return 0; },
    matchMedia() { return { matches: false, addEventListener() {} }; },
    confirm() { return true; },
  };
  const localStorage = sharedStorage || makeStorage(initialStorage);
  if (!localStorage.getItem(GENKEY) && localStorage.getItem(KEY) !== null && (!sharedStorage || !sharedStorage.cleared) && opts.seedGeneration !== false) {
    localStorage.setItem(GENKEY, JSON.stringify({ id: 'gen-token' }));
  }
  const sessionStorage = makeStorage(initialSession || {});
  const pending = [];
  const fetch = (url, opts) => new Promise((resolve) => pending.push({ url, opts, resolve }));
  if (sharedStorage) {
    if (!sharedStorage.__lockState) sharedStorage.__lockState = makeLockState();
  }
  const lockState = sharedStorage ? sharedStorage.__lockState : makeLockState();
  const navigator = {
    languages: ['en'], language: 'en',
    locks: opts.noLocks ? null : { request(name, fn) { return lockState.request(name, fn); } },
  };
  const sandbox = {
    console, document, window, localStorage, sessionStorage, fetch, navigator,
    setTimeout, clearTimeout, URL, URLSearchParams, Intl, JSON, Promise,
  };
  sandbox.globalThis = sandbox;
  vm.runInNewContext(code, sandbox, { filename: scriptPath });
  if (localStorage && Array.isArray(localStorage.subscribers)) {
    localStorage.subscribers.push((ev) => {
      for (const fn of (winListeners.storage || [])) fn(ev);
    });
  }
  return {
    registry, window, winListeners, document, localStorage, sessionStorage, pending, navigator,
    lockQueue: lockState.queue,
    pauseLocks() { lockState.pause(); },
    resumeLocks() { lockState.resume(); },
    rejectLocks(v) { lockState.reject(v); },
    holdLockResolutions(v) { lockState.holdAfter(v); },
    releaseLockResolutions() { lockState.releaseHeld(); },
  };
}

const tick = () => new Promise((resolve) => setImmediate(resolve));
async function flush() { for (let i = 0; i < 8; i++) await tick(); }
function respond(req, status, body) {
  if (!req) throw new Error('respond called with no request');
  req.done = true;
  req.resolve({ ok: status >= 200 && status < 300, status, json: async () => body });
}
function assert(cond, msg) { if (!cond) { console.error('ASSERT FAILED:', msg); process.exit(1); } }
function parseRecord(raw) {
  if (raw == null) return null;
  if (raw[0] === '{') {
    try { const o = JSON.parse(raw); if (o && typeof o.key === 'string') return { key: o.key, gen: o.gen || '', unlockStartedAt: o.unlockStartedAt || 0, writtenAt: o.writtenAt || 0, storageGeneration: typeof o.storageGeneration === 'string' ? o.storageGeneration : '', legacy: false }; } catch {}
  }
  return { key: raw, gen: '', unlockStartedAt: 0, writtenAt: 0, legacy: true };
}
function keyOf(store) { const r = parseRecord(store.getItem(KEY)); return r ? r.key : null; }
function recOf(store) { return parseRecord(store.getItem(KEY)); }
function recordJsonGen(key, gen, start, storageGen) { return JSON.stringify({ key, gen, unlockStartedAt: start, writtenAt: start, storageGeneration: storageGen }); }
function recordJson(key, gen, start) { return recordJsonGen(key, gen, start, 'gen-token'); }

async function scenarioForgetThenDelayedSuccess() {
  const env = boot({});
  env.registry.remember.checked = true; // explicit opt-in
  env.registry.key.value = 'secret-one';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  assert(env.pending.length >= 1, 'history request should be in flight');
  assert(env.localStorage.getItem(KEY) === null, 'key not saved before first success');
  env.registry.forget.listeners.click[0]({});
  // Now the delayed successful history response arrives with the old key.
  respond(env.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(env.localStorage.getItem(KEY) === null, 'delayed success after Forget must NOT re-save the key');
  assert(env.registry.unlock.hidden === false, 'UI must stay locked after Forget');
  assert(env.registry.controls.hidden === true, 'controls must stay hidden after Forget');
  assert(env.registry.remember.checked === false, 'remember checkbox must stay cleared');
}

async function scenario401ThenLateDashboardAndLanguage() {
  const env = boot({ [KEY]: 'secret-two', [KEY + '.dummy']: '' });
  await flush();
  assert(keyOf(env.localStorage) === 'secret-two' || env.pending.length >= 3, 'initial load should start');
  assert(env.pending.length >= 3, 'history + status + config requests should be in flight');
  // A transient boot-time 401 locks the UI but must not erase the remembered
  // device credential; explicit Forget/Logout is the deletion path.
  respond(env.pending[0], 401, { ok: false });
  await flush();
  assert(env.localStorage.getItem(KEY) !== null, 'transient 401 must preserve the persisted key');
  assert(env.registry.unlock.hidden === false, 'UI must lock on 401');
  assert(env.registry.controls.hidden === true, 'controls must hide on 401');
  // Late status + config responses from the old generation must not render.
  respond(env.pending[1], 200, {
    ok: true, plugin: 'model-transparency', version: '0.1.0', started_at: '2026-12-15T00:00:00Z',
    config: { mode: 'missing' }, last_run: { written: true, changed_fields: 4, providers: [] },
  });
  respond(env.pending[2], 200, { ok: true, config: { mode: 'missing', providers: ['P1'] } });
  await flush();
  assert(env.registry.unlock.hidden === false, 'late dashboard responses must not unlock');
  assert(env.registry.controls.hidden === true, 'late responses must not show controls');
  assert(env.registry.overview.hidden === true, 'late status must not render protected overview');
  assert(env.registry.config.hidden === true, 'late config must not render protected config');
  assert(env.registry['plugin-meta'].textContent === '', 'protected metadata must stay cleared');
  // A language change must not resurrect protected data.
  env.localStorage.setItem('cli-proxy-language', 'en');
  for (const fn of (env.winListeners.storage || [])) fn({ key: 'cli-proxy-language' });
  await flush();
  assert(env.registry.config.hidden === true, 'language change must not render protected config');
  assert(env.registry.overview.hidden === true, 'language change must not render protected overview');
  // A full reload after the transient 401 restores the preserved credential
  // without asking for key re-entry.
  const reload = boot(null, env.localStorage, null, { seedGeneration: false });
  await flush();
  assert(reload.registry.unlock.hidden === true, 'reload after transient 401 restores the remembered key');
  const reloadHist = reload.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!reloadHist, 'restored session dispatches authenticated history');
  assert(reloadHist.opts && reloadHist.opts.headers && reloadHist.opts.headers['X-Management-Key'] === 'secret-two', 'reload uses the exact remembered management key');
  respond(reloadHist, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(reload.registry.unlock.hidden === true, 'reload remains unlocked after successful history response');
  assert(reload.registry.controls.hidden === false, 'reload dashboard controls remain visible after successful response');
  assert(reload.registry.remember.checked === true, 'validated restore selects Remember only after lock-protected session validation');
}

async function scenarioOld401DoesNotLockNewSession() {
  const env = boot({});
  env.registry.remember.checked = true;
  env.registry.key.value = 'old-key';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(env.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const oldStatus = env.pending.find((p) => p.url.endsWith('/status'));
  assert(!!oldStatus, 'old status request should be in flight');
  // Invalidate old session, then unlock with a NEW key.
  env.registry.forget.listeners.click[0]({});
  env.registry.remember.checked = true;
  env.registry.key.value = 'new-key';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const newHistory = env.pending.find((p) => p.url.includes('/changelog') && p !== env.pending[0] && p !== oldStatus && p.opts && !p.done);
  const historyReqs = env.pending.filter((p) => p.url.includes('/changelog'));
  const latestHistory = historyReqs[historyReqs.length - 1];
  respond(latestHistory, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(env.registry.unlock.hidden === true, 'new session should be unlocked');
  assert(keyOf(env.localStorage) === 'new-key', 'new key should persist (explicit opt-in)');
  // The OLD status request now returns 401: must NOT lock the new session.
  respond(oldStatus, 401, { ok: false });
  await flush();
  assert(env.registry.unlock.hidden === true, 'old 401 must not lock the new session');
  assert(env.registry.controls.hidden === false, 'new session controls must stay visible');
  assert(keyOf(env.localStorage) === 'new-key', 'new key must remain persisted after old 401');
  void newHistory;
}

async function scenarioTwoTabsForgetAndInFlightRefresh() {
  const shared = makeStorage({});
  const tabA = boot(null, shared);
  tabA.registry.remember.checked = true;
  tabA.registry.key.value = 'shared-key';
  tabA.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(tabA.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(keyOf(shared) === 'shared-key', 'tab A should persist after explicit opt-in');
  const tabB = boot(null, shared);
  await flush();
  assert(tabB.pending.length >= 3, 'tab B should auto-load using stored key');
  // Tab A forgets the key: storage removed; browser delivers a storage event to tab B.
  tabA.registry.forget.listeners.click[0]({});
  assert(shared.getItem(KEY) === null, 'Forget must clear shared storage');
  for (const fn of (tabB.winListeners.storage || [])) fn({ key: KEY, newValue: null });
  await flush();
  assert(tabB.registry.unlock.hidden === false, 'tab B must lock on shared key removal');
  assert(tabB.registry.controls.hidden === true, 'tab B controls must hide');
  // Tab B's in-flight background history refresh finishes AFTER the shared removal.
  respond(tabB.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(shared.getItem(KEY) === null, 'in-flight refresh must NOT re-save the removed key');
  assert(tabB.registry.unlock.hidden === false, 'tab B must stay locked after late refresh');
  assert(tabB.registry.controls.hidden === true, 'tab B controls must stay hidden');
}

async function scenarioLegacySessionKeyCleared() {
  const env = boot({}, null, { 'model-transparency.management-key': 'legacy-key' });
  await flush();
  assert(env.sessionStorage.getItem('model-transparency.management-key') === null, 'legacy sessionStorage key must be removed at startup');
  assert(env.localStorage.getItem(KEY) === null, 'legacy key must NOT be migrated into localStorage');
  env.registry.forget.listeners.click[0]({});
  await flush();
  assert(env.sessionStorage.getItem('model-transparency.management-key') === null, 'Forget must leave no legacy sessionStorage key');
  assert(env.localStorage.getItem(KEY) === null, 'Forget must leave no localStorage key');
}

async function scenarioPendingUnlockCrossTabInvalidation() {
  const shared = makeStorage({});
  const tabB = boot(null, shared);
  tabB.registry.remember.checked = true;
  tabB.registry.key.value = 'pending-key';
  tabB.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  assert(tabB.pending.length >= 1, 'pending unlock history request should be in flight');
  // Another tab performs Forget (non-secret revocation marker event) while
  // managementKey is still empty in this tab (pending unlock).
  for (const fn of (tabB.winListeners.storage || [])) fn({ key: KEY + '.revoked', newValue: JSON.stringify({ removedGen: 'cross-tab', at: Date.now() + 10000 }) });
  await flush();
  assert(tabB.registry.unlock.hidden === false, 'revocation marker must invalidate a pending unlock');
  respond(tabB.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(shared.getItem(KEY) === null, 'delayed pending-unlock success must not persist after shared removal');
  assert(tabB.registry.unlock.hidden === false, 'pending-unlock tab must stay locked');
}

async function scenarioOld401DoesNotDeleteNewerSharedKey() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'old-key');
  const env = boot(null, shared);
  await flush();
  const oldStatus = env.pending.find((p) => p.url.endsWith('/status'));
  assert(!!oldStatus, 'old status request should be in flight');
  // Another tab writes a newer key; storage event has NOT been delivered yet.
  shared.setItem(KEY, 'new-key-from-other-tab');
  respond(oldStatus, 401, { ok: false });
  await flush();
  assert(keyOf(shared) === 'new-key-from-other-tab', 'old-key 401 must not delete a newer shared key');
}

function textOf(node) {
  if (!node) return '';
  let out = String(node.textContent || '');
  for (const child of (node.children || [])) out += ' ' + textOf(child);
  return out;
}
function configInput(env, key) {
  for (const row of (env.registry['config-view'].children || [])) {
    const th = (row.children || [])[0];
    const code = th && (th.children || [])[0];
    if (code && code.textContent === key) {
      const cell = (row.children || [])[1];
      return cell && (cell.children || [])[0];
    }
  }
  return null;
}
function fireInput(node) {
  for (const fn of (node.listeners.input || [])) fn({});
  for (const fn of (node.listeners.change || [])) fn({});
}

async function scenarioActionReportAuthoritativeAndMalformed() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'action-key');
  const env = boot(null, shared);
  await flush();
  respond(env.pending.find((p) => p.url.includes('/changelog')), 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const oldStatus = env.pending.find((p) => p.url.endsWith('/status') && !p.done);
  const initialConfig = env.pending.find((p) => p.url.endsWith('/config') && !p.done && (!p.opts || p.opts.method !== 'POST'));
  assert(!!oldStatus && !!initialConfig, 'initial dashboard requests should be in flight');
  // Start Preview (action) BEFORE the older status resolves.
  env.registry.preview.listeners.click[0]({});
  await flush();
  const previewReq = env.pending.find((p) => p.url.endsWith('/preview'));
  assert(!!previewReq, 'preview request should be in flight');
  // A status snapshot started DURING the action must also not replace it.
  env.registry.refresh.listeners.click[0]({});
  await flush();
  const histReqs = env.pending.filter((p) => p.url.includes('/changelog'));
  respond(histReqs[histReqs.length - 1], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const duringStatus = env.pending.find((p) => p.url.endsWith('/status') && !p.done && p !== oldStatus);
  const duringConfig = env.pending.find((p) => p.url.endsWith('/config') && !p.done && p !== initialConfig && (!p.opts || p.opts.method !== 'POST'));
  assert(!!duringStatus && !!duringConfig, 'dashboard requests during action should be in flight');
  respond(previewReq, 200, { ok: true, dry_run: true, written: false, changed_fields: 3, duration_ms: 7, providers: [] });
  await flush();
  assert(textOf(env.registry.stats).includes('3'), 'preview report must show changed_fields=3');
  // Language change must keep the action report (authoritative state).
  env.localStorage.setItem('cli-proxy-language', 'zh-CN');
  for (const fn of (env.winListeners.storage || [])) fn({ key: 'cli-proxy-language' });
  await flush();
  assert(textOf(env.registry.stats).includes('3'), 'language change must preserve action report');
  env.localStorage.setItem('cli-proxy-language', 'en');
  for (const fn of (env.winListeners.storage || [])) fn({ key: 'cli-proxy-language' });
  await flush();
  // Older status + paired config response arrive later within same auth
  // generation: must not overwrite the newer action report.
  respond(oldStatus, 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: { written: true, changed_fields: 99, providers: [] } });
  respond(initialConfig, 200, { ok: true, config: {}, editable: { mode: 'missing', timeout_seconds: 20 } });
  await flush();
  respond(duringStatus, 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: { written: true, changed_fields: 77, providers: [] } });
  respond(duringConfig, 200, { ok: true, config: {}, editable: { mode: 'missing', timeout_seconds: 22 } });
  await flush();
  assert(textOf(env.registry.stats).includes('3') && !textOf(env.registry.stats).includes('99') && !textOf(env.registry.stats).includes('77'), 'late/during status must not overwrite action report (paired configs resolved)');
  // Parseable-but-invalid 2xx payloads must report failure, not completion.
  for (const badBody of [{}, { ok: false }, [], { ok: true, changed_fields: 3, providers: [] }, { ok: true, changed_fields: 'x', providers: [] }]) {
    env.registry.preview.listeners.click[0]({});
    await flush();
    const req = env.pending[env.pending.length - 1];
    respond(req, 200, badBody);
    await flush();
    const n = env.registry['action-note'].textContent;
    assert(n.includes('failed'), 'invalid 2xx action payload must show failure: ' + JSON.stringify(badBody) + ' got: ' + n);
  }
  // A 2xx action with an unreadable body must report failure, not completion.
  env.registry.preview.listeners.click[0]({});
  await flush();
  const badPreview = env.pending[env.pending.length - 1];
  badPreview.resolve({ ok: true, status: 200, json: async () => { throw new Error('bad json'); } });
  await flush();
  const note = env.registry['action-note'].textContent;
  assert(note.includes('failed'), 'malformed 2xx action body must show failure, got: ' + note);
}

async function scenarioConfigEditing() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'cfg-key');
  const env = boot(null, shared);
  await flush();
  respond(env.pending.find((p) => p.url.includes('/changelog')), 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  respond(env.pending.find((p) => p.url.endsWith('/status')), 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: null });
  respond(env.pending.find((p) => p.url.endsWith('/config') && (!p.opts || p.opts.method !== 'POST')), 200, {
    ok: true, config: {}, editable: { providers: ['ACME, Inc', 'Other'], mode: 'missing', fields: ['display-name'], timeout_seconds: 20 },
  });
  await flush();
  assert(env.registry.config.hidden === false, 'config section should render');
  const providersInput = configInput(env, 'providers');
  assert(providersInput.value === 'ACME\\, Inc, Other', 'comma-containing provider must be escaped in editor, got: ' + providersInput.value);
  fireInput(providersInput); // operator interaction without change must not dirty providers
  const timeoutInput = configInput(env, 'timeout_seconds');
  assert(!!timeoutInput, 'editable timeout input should exist');
  timeoutInput.value = '25';
  fireInput(timeoutInput);
  env.registry['config-save'].listeners.click[0]({});
  await flush();
  const post = env.pending.find((p) => p.url.endsWith('/config') && p.opts && p.opts.method === 'POST');
  assert(!!post, 'config save should POST /config');
  const sent = JSON.parse(post.opts.body);
  assert(sent.config.timeout_seconds === 25 && Object.keys(sent.config).length === 1 && sent.config.providers === undefined, 'only the modified setting should be persisted (providers omitted): ' + post.opts.body);
  respond(post, 200, { ok: true, config: {}, editable: { providers: ['ACME, Inc', 'Other'], mode: 'missing', fields: ['display-name'], timeout_seconds: 25 } });
  await flush();
  assert(env.registry['config-note'].textContent.includes('saved'), 'config save should report saved');
}

async function scenarioConfigSaveAcrossForgetAndDrafts() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'cfg2-key');
  const env = boot(null, shared);
  await flush();
  respond(env.pending.find((p) => p.url.includes('/changelog')), 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  respond(env.pending.find((p) => p.url.endsWith('/status')), 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: null });
  respond(env.pending.find((p) => p.url.endsWith('/config') && (!p.opts || p.opts.method !== 'POST')), 200, {
    ok: true, config: {}, editable: { mode: 'missing', timeout_seconds: 20 },
  });
  await flush();
  // Unsaved draft survives language change and a delayed refresh GET.
  const input = configInput(env, 'timeout_seconds');
  input.value = '31';
  fireInput(input);
  env.localStorage.setItem('cli-proxy-language', 'zh-CN');
  for (const fn of (env.winListeners.storage || [])) fn({ key: 'cli-proxy-language' });
  await flush();
  assert(configInput(env, 'timeout_seconds').value === '31', 'language change must preserve unsaved draft');
  env.localStorage.setItem('cli-proxy-language', 'en');
  for (const fn of (env.winListeners.storage || [])) fn({ key: 'cli-proxy-language' });
  await flush();
  env.registry.refresh.listeners.click[0]({});
  await flush();
  const staleHistory = env.pending.find((p) => p.url.includes('/changelog') && !p.done);
  const staleStatus = env.pending.find((p) => p.url.endsWith('/status') && !p.done);
  const staleGet = env.pending.find((p) => p.url.endsWith('/config') && !p.done && (!p.opts || p.opts.method !== 'POST'));
  respond(staleHistory, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  respond(staleStatus, 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: null });
  respond(staleGet, 200, { ok: true, config: {}, editable: { mode: 'missing', timeout_seconds: 20 } });
  await flush();
  assert(configInput(env, 'timeout_seconds').value === '31', 'refresh must preserve unsaved draft');
  // Save, then a refresh load started DURING the save (carrying old config
  // 20) resolves after POST success: saved value must stay visible.
  env.registry['config-save'].listeners.click[0]({});
  await flush();
  const post = env.pending.find((p) => p.url.endsWith('/config') && !p.done && p.opts && p.opts.method === 'POST');
  env.registry.refresh.listeners.click[0]({});
  await flush();
  const histDuringSave = env.pending.filter((p) => p.url.includes('/changelog') && !p.done);
  respond(histDuringSave[histDuringSave.length - 1], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const statusDuringSave = env.pending.filter((p) => p.url.endsWith('/status') && !p.done).pop();
  const configDuringSave = env.pending.filter((p) => p.url.endsWith('/config') && !p.done && (!p.opts || p.opts.method !== 'POST')).pop();
  respond(post, 200, { ok: true, config: {}, editable: { mode: 'missing', timeout_seconds: 31 } });
  await flush();
  assert(configInput(env, 'timeout_seconds').value === '31', 'saved value should render');
  respond(statusDuringSave, 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: null });
  respond(configDuringSave, 200, { ok: true, config: {}, editable: { mode: 'missing', timeout_seconds: 20 } });
  await flush();
  assert(configInput(env, 'timeout_seconds').value === '31', 'in-flight pre-save refresh must not overwrite saved value');
  // Delayed POST response body across Forget/re-unlock must not render old config
  // and must leave Save usable; new session config must stay visible and a fresh
  // save must succeed.
  const input2 = configInput(env, 'timeout_seconds');
  input2.value = '42';
  fireInput(input2);
  env.registry['config-save'].listeners.click[0]({});
  await flush();
  const delayedPost = env.pending.find((p) => p.url.endsWith('/config') && !p.done && p.opts && p.opts.method === 'POST' && p !== post);
  let resolveBody;
  const bodyPromise = new Promise((resolve) => { resolveBody = resolve; });
  delayedPost.resolve({ ok: true, status: 200, json: () => bodyPromise });
  await flush();
  assert(configInput(env, 'timeout_seconds').disabled === true, 'settings controls must be disabled while save is in flight');
  // Language changes and refresh rebuild controls while the save is pending:
  // rebuilt inputs must stay disabled and keep the draft until POST settles.
  env.localStorage.setItem('cli-proxy-language', 'zh-CN');
  for (const fn of (env.winListeners.storage || [])) fn({ key: 'cli-proxy-language' });
  await flush();
  assert(configInput(env, 'timeout_seconds').disabled === true, 'rebuilt controls after language change must remain disabled during save');
  assert(configInput(env, 'timeout_seconds').value === '42', 'draft must survive language rebuild during save');
  env.localStorage.setItem('cli-proxy-language', 'en');
  for (const fn of (env.winListeners.storage || [])) fn({ key: 'cli-proxy-language' });
  await flush();
  assert(configInput(env, 'timeout_seconds').disabled === true, 'rebuilt controls after second language change must remain disabled');
  env.registry.refresh.listeners.click[0]({});
  await flush();
  const histSave = env.pending.filter((p) => p.url.includes('/changelog') && !p.done).pop();
  respond(histSave, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const statusSave = env.pending.filter((p) => p.url.endsWith('/status') && !p.done).pop();
  const configSaveGet = env.pending.filter((p) => p.url.endsWith('/config') && !p.done && (!p.opts || p.opts.method !== 'POST')).pop();
  respond(statusSave, 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: null });
  respond(configSaveGet, 200, { ok: true, config: {}, editable: { mode: 'missing', timeout_seconds: 55 } });
  await flush();
  assert(configInput(env, 'timeout_seconds').disabled === true, 'refreshed controls must remain disabled until save finishes');
  assert(configInput(env, 'timeout_seconds').value === '55', 'refreshed server value must win over stale draft (no silent rebase)');
  env.registry.forget.listeners.click[0]({});
  env.registry.remember.checked = true;
  env.registry.key.value = 'new-session-key';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const hist = env.pending.filter((p) => p.url.includes('/changelog') && !p.done);
  respond(hist[hist.length - 1], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const newStatus = env.pending.filter((p) => p.url.endsWith('/status') && !p.done).pop();
  const newConfig = env.pending.filter((p) => p.url.endsWith('/config') && !p.done && (!p.opts || p.opts.method !== 'POST')).pop();
  respond(newStatus, 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: null });
  respond(newConfig, 200, { ok: true, config: {}, editable: { mode: 'missing', timeout_seconds: 55 } });
  await flush();
  assert(env.registry.config.hidden === false && configInput(env, 'timeout_seconds').value === '55', 'new session config must render');
  assert(configInput(env, 'timeout_seconds').disabled === false, 'new session controls must be enabled');
  resolveBody({ ok: true, config: {}, editable: { mode: 'missing', timeout_seconds: 42 } });
  await flush();
  assert(configInput(env, 'timeout_seconds').value === '55', 'old POST body must not overwrite new session config');
  assert(env.registry['config-save'].disabled === false, 'save button must be usable in new session');
  const input3 = configInput(env, 'timeout_seconds');
  input3.value = '56';
  fireInput(input3);
  env.registry['config-save'].listeners.click[0]({});
  await flush();
  const freshPost = env.pending.find((p) => p.url.endsWith('/config') && !p.done && p.opts && p.opts.method === 'POST' && p !== delayedPost && p !== post);
  assert(!!freshPost, 'fresh save should POST after re-unlock');
  respond(freshPost, 200, { ok: true, config: {}, editable: { mode: 'missing', timeout_seconds: 56 } });
  await flush();
  assert(configInput(env, 'timeout_seconds').value === '56' && env.registry['config-note'].textContent.includes('saved'), 'fresh save after re-unlock must work');
}

async function scenarioDelayedRevocationHonored() {
  const shared = makeStorage({});
  const tab = boot(null, shared);
  tab.registry.remember.checked = true;
  tab.registry.key.value = 'restored-key';
  tab.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(tab.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(keyOf(shared) === 'restored-key', 'unlock should persist opted-in key');
  // A revocation happened in another tab BEFORE this response, but its storage
  // event is delivered only now (newValue=null). It must be honored, not
  // ignored because storage currently holds our just-restored value.
  const oldRaw = shared.getItem(KEY);
  shared.removeItem(KEY);
  for (const fn of (tab.winListeners.storage || [])) fn({ key: KEY, oldValue: oldRaw, newValue: null });
  await flush();
  assert(shared.getItem(KEY) === null, 'delayed revocation event must remove the restored key');
  assert(tab.registry.unlock.hidden === false, 'revoked tab must stay locked');
}

async function scenarioDelayedRevocationNewerCredentialPreserved() {
  const shared = makeStorage({});
  shared.setItem(KEY + '.revoked', JSON.stringify({ removedGen: 'old-gen', at: Date.now() - 10000 }));
  const tab = boot(null, shared);
  tab.registry.remember.checked = true;
  tab.registry.key.value = 'new-key';
  tab.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(tab.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(keyOf(shared) === 'new-key', 'newer explicit unlock should persist');
  // Delayed removal event for the OLD key arrives after a newer explicit
  // unlock: it must not erase or lock the newer session.
  for (const fn of (tab.winListeners.storage || [])) fn({ key: KEY, newValue: null });
  await flush();
  assert(keyOf(shared) === 'new-key', 'delayed old-key removal must preserve newer explicit credential');
  assert(tab.registry.unlock.hidden === true, 'newer explicit session must stay unlocked');
}

async function scenarioDelayedRevocationStaleRestoration() {
  const shared = makeStorage({});
  const tab = boot(null, shared);
  tab.registry.remember.checked = true;
  tab.registry.key.value = 'stale-pending-key';
  tab.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  // Revocation marker timestamped AFTER this pending unlock started (so its
  // restoration is stale even though it saved later).
  shared.setItem(KEY + '.revoked', JSON.stringify({ removedGen: 'some-other-gen', at: Date.now() + 60000 }));
  respond(tab.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  // Revocation marker is visible in shared storage (even though its storage
  // event is delayed): pending persistence must honor it and stay locked.
  assert(shared.getItem(KEY) === null, 'stale pending unlock must not restore key when revocation marker is visible');
  assert(tab.registry.unlock.hidden === false, 'stale pending unlock must lock before delayed event');
  for (const fn of (tab.winListeners.storage || [])) fn({ key: KEY, newValue: null });
  await flush();
  assert(shared.getItem(KEY) === null, 'delayed removal event must not resurrect key');
  assert(tab.registry.unlock.hidden === false, 'session must remain locked');
}

function storageDump(store) {
  const out = {};
  for (let i = 0; i < store.length; i++) {
    const k = store.key(i);
    out[k] = store.getItem(k);
  }
  return out;
}
async function scenarioForgetStorageCleanliness() {
  // Remembered unlock: metadata stores a non-secret generation only, Forget
  // removes every dashboard storage entry (no raw key, no marker residue).
  const shared = makeStorage({});
  const env = boot(null, shared);
  env.registry.remember.checked = true;
  env.registry.key.value = 'remembered-secret-key';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(env.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(keyOf(shared) === 'remembered-secret-key', 'remembered key stored');
  const rec = recOf(shared);
  assert(rec && rec.gen && rec.legacy === false && shared.getItem(KEY + '.meta') === null, 'credential key+generation must be one record with no separate metadata: ' + shared.getItem(KEY));
  env.registry.forget.listeners.click[0]({});
  await flush();
  const rememberedDump = storageDump(shared);
  assert(!(KEY in rememberedDump) && !((KEY + '.meta') in rememberedDump), 'remembered Forget must remove credential and metadata: ' + JSON.stringify(rememberedDump));
  assert(!JSON.stringify(rememberedDump).includes('remembered-secret-key'), 'Forget must leave no raw credential in storage');
  const tomb = JSON.parse(rememberedDump[KEY + '.revoked']);
  assert(typeof tomb.at === 'number' && !('removedKey' in tomb) && !JSON.stringify(tomb).includes('remembered-secret-key'), 'revocation tombstone must be non-secret generation only: ' + JSON.stringify(tomb));
  assert(env.registry.status.textContent.includes('forgotten'), 'Forget should report forgotten');
  // Session-only unlock with marker write failure: no raw key persisted, all
  // deletions still attempted independently, marker failure leaves nothing.
  const shared2 = makeStorage({});
  const env2 = boot(null, shared2);
  env2.registry.remember.checked = false;
  env2.registry.key.value = 'session-only-secret';
  env2.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(env2.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(shared2.length === 0, 'session-only unlock must not persist storage entries');
  const origSet = shared2.setItem;
  shared2.setItem = (k, v) => {
    if (String(k) === KEY + '.revoked') throw new Error('marker write failed');
    return origSet(k, v);
  };
  env2.registry.forget.listeners.click[0]({});
  await flush();
  const fallbackDump = storageDump(shared2);
  assert(!(KEY in fallbackDump) && !((KEY + '.meta') in fallbackDump), 'session-only Forget with primary marker failure must remove credential entries');
  assert(fallbackDump[KEY + '.revoked.alt'] !== undefined, 'primary tombstone failure should use fallback tombstone');
  assert(!JSON.stringify(fallbackDump).includes('session-only-secret'), 'raw key must never be persisted by Forget');
  assert(env2.registry.status.textContent.includes('forgotten'), 'fallback tombstone confirms revocation');
  // Credential removal failure must be reported (not silently called forgotten).
  const shared3 = makeStorage({});
  const env3 = boot(null, shared3);
  env3.registry.remember.checked = true;
  env3.registry.key.value = 'undeletable-secret';
  env3.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(env3.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const origRemove = shared3.removeItem;
  shared3.removeItem = (k) => {
    if (String(k) === KEY) throw new Error('storage removal failed');
    return origRemove(k);
  };
  env3.registry.forget.listeners.click[0]({});
  await flush();
  const failureText = env3.registry.status.textContent.toLowerCase();
  assert(failureText.includes('could not clear') || failureText.includes('无法清除'), 'Forget must report failure when credential cannot be cleared, got: ' + env3.registry.status.textContent);
}

async function scenarioForgetSessionOnlyInvalidatesPendingUnlock() {
  const shared = makeStorage({});
  const tabA = boot(null, shared);
  const tabB = boot(null, shared);
  tabB.registry.remember.checked = true;
  tabB.registry.key.value = 'pending-key-b';
  tabB.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  // Tab A session-only unlock (Remember unchecked, nothing persisted).
  tabA.registry.remember.checked = false;
  tabA.registry.key.value = 'session-key-a';
  tabA.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(tabA.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(shared.getItem(KEY) === null && shared.getItem(KEY + '.meta') === null && !JSON.stringify(shared.map).includes('session-key-a') && !JSON.stringify(shared.map).includes('pending-key-b'), 'session-only tab A must not persist credential entries: ' + JSON.stringify(shared.map));
  shared.autoEvents = true; // real browsers emit storage events only on actual changes
  tabA.registry.forget.listeners.click[0]({});
  await flush();
  const forgetDump = storageDump(shared);
  assert(!(KEY in forgetDump) && !((KEY + '.meta') in forgetDump), 'Forget with no saved key must remove credential entries: ' + JSON.stringify(forgetDump));
  assert(!JSON.stringify(forgetDump).includes('session-key-a'), 'Forget must not persist raw key');
  assert(forgetDump[KEY + '.revoked'] !== undefined, 'non-secret revocation tombstone should coordinate cross-tab invalidation');
  // Tab B delayed response now resolves; its pending unlock must have been
  // invalidated by the revocation event and must not persist a key.
  respond(tabB.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(shared.getItem(KEY) === null && !((KEY + '.meta') in storageDump(shared)), 'pending unlock must not persist after another tab Forget with no saved key: ' + JSON.stringify(storageDump(shared)));
  assert(tabB.registry.unlock.hidden === false, 'pending-unlock tab must stay locked after revocation');
}

async function scenarioForgetQueuedEventsPendingUnlock() {
  const shared = makeStorage({});
  const tabA = boot(null, shared);
  const tabB = boot(null, shared);
  tabB.registry.remember.checked = true;
  tabB.registry.key.value = 'pending-key-queued';
  tabB.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  tabA.registry.remember.checked = false;
  tabA.registry.key.value = 'session-key-queued';
  tabA.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(tabA.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  shared.autoEvents = true;
  shared.deferEvents = true; // queue storage events: deliver only when explicitly told
  tabA.registry.forget.listeners.click[0]({});
  await flush();
  // Events are queued, NOT delivered; the persisted non-secret tombstone is
  // still synchronously visible so a pending unlock cannot commit after Forget.
  assert(shared.getItem(KEY) === null && !((KEY + '.meta') in storageDump(shared)), 'Forget must remove credential before event delivery');
  respond(tabB.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(shared.getItem(KEY) === null && !((KEY + '.meta') in storageDump(shared)), 'pre-Forget pending unlock must not commit before queued events deliver');
  assert(tabB.registry.unlock.hidden === false, 'pending unlock tab must stay locked');
  shared.deliverEvents();
  await flush();
  assert(shared.getItem(KEY) === null, 'queued events delivered: no credential restored');
  const fresh = boot(null, shared);
  await flush();
  assert(fresh.registry.unlock.hidden === false, 'fresh page cannot recover the credential');
  assert(shared.getItem(KEY) === null, 'storage has no credential after fresh load');
}

async function scenarioDelayedMarkerDoesNotEraseNewerGeneration() {
  const shared = makeStorage({});
  // Old remembered credential removed by another tab, but its marker event is
  // delayed until after another tab saves a newer generation.
  const cleared = { removedGen: 'gen-old', at: 200 };
  const newer = boot(null, shared);
  newer.registry.remember.checked = true;
  newer.registry.key.value = 'newer-gen-key';
  newer.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(newer.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const meta = recOf(shared);
  assert(keyOf(shared) === 'newer-gen-key' && meta.gen !== 'gen-old' && meta.unlockStartedAt > 200, 'newer generation stored');
  // Delayed revocation marker event for old generation must not erase newer one.
  for (const fn of (newer.winListeners.storage || [])) fn({ key: KEY + '.revoked', newValue: JSON.stringify(cleared) });
  await flush();
  assert(keyOf(shared) === 'newer-gen-key', 'delayed old-generation marker must preserve newer credential');
  assert(newer.registry.unlock.hidden === true, 'newer session must remain unlocked');
}

async function scenarioForgetTombstoneWriteFullyFailsTwoTabs() {
  const shared = makeStorage({});
  const tabA = boot(null, shared);
  const tabB = boot(null, shared);
  tabB.registry.remember.checked = true;
  tabB.registry.key.value = 'pending-unconfirmed';
  tabB.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  tabA.registry.remember.checked = false;
  tabA.registry.key.value = 'session-unconfirmed';
  tabA.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(tabA.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const origSet = shared.setItem;
  shared.setItem = (k, v) => {
    if (String(k).includes('.revoked')) throw new Error('tombstone storage unavailable');
    return origSet(k, v);
  };
  shared.autoEvents = true;
  tabA.registry.forget.listeners.click[0]({});
  await flush();
  const failText = tabA.registry.status.textContent.toLowerCase();
  assert(failText.includes('could not clear') || failText.includes('无法清除'), 'failed tombstone write must report unconfirmed cross-tab revocation, got: ' + tabA.registry.status.textContent);
  shared.setItem = origSet;
  respond(tabB.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  // With no tombstone at all, the delayed Remember-enabled unlock cannot be
  // invalidated; the initiator already reported that cross-tab invalidation
  // could not be confirmed.
  assert(keyOf(shared) === 'pending-unconfirmed', 'without tombstone delayed unlock may persist (reported as unconfirmed)');
}

async function scenarioStartupTombstoneInvalidatesSaved() {
  const shared = makeStorage({});
  shared.setItem(KEY, recordJson('stale-saved-key', 'gen-stale', 100));
  shared.setItem(KEY + '.revoked', JSON.stringify({ removedGen: 'gen-stale', at: 200 }));
  const env = boot(null, shared);
  await flush();
  assert(shared.getItem(KEY) === null, 'startup must remove credential invalidated by tombstone');
  assert(shared.getItem(KEY) === null, 'startup must remove tombstoned credential record');
  assert(env.registry.unlock.hidden === false, 'stale tombstoned saved key must not unlock page');
  assert(env.pending.length === 0, 'startup must not issue authenticated requests for tombstoned credential');
  // Newer remembered generation after tombstone is valid and loads.
  shared.setItem(KEY, recordJson('fresh-key', 'gen-fresh', 300));
  const fresh = boot(null, shared);
  await flush();
  assert(fresh.registry.unlock.hidden === true, 'newer generation after tombstone should unlock');
  assert(fresh.pending.length > 0, 'valid saved credential should start requests');
}

async function scenarioSerializedCommitRespectsFakeLock() {
  // Origin-wide lock stub shared by both tabs. Order 1: Forget acquires first.
  const shared = makeStorage({});
  const tabA = boot(null, shared);
  const tabB = boot(null, shared);
  tabB.registry.remember.checked = true;
  tabB.registry.key.value = 'pending-serialized';
  tabB.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  tabA.registry.remember.checked = false;
  tabA.registry.key.value = 'session-serialized';
  tabA.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(tabA.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  tabB.pauseLocks();
  tabA.registry.forget.listeners.click[0]({});
  await flush();
  respond(tabB.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(tabB.lockQueue.length === 2, 'both Forget and pending Remember commit must be queued behind the held origin lock, queued=' + tabB.lockQueue.length);
  tabB.resumeLocks();
  await flush();
  assert(keyOf(shared) === null, 'serialized order Forget->commit must not persist key');
  assert(tabB.registry.unlock.hidden === false, 'pending tab must lock when commit sees tombstone');
  const fresh1 = boot(null, shared);
  await flush();
  assert(fresh1.registry.unlock.hidden === false && fresh1.pending.length === 0, 'fresh page before events cannot recover revoked key');
  // Order 2: pending Remember commits first, Forget runs second.
  const shared2 = makeStorage({});
  const tabC = boot(null, shared2);
  const tabD = boot(null, shared2);
  tabD.registry.remember.checked = true;
  tabD.registry.key.value = 'pending-commit-first';
  tabD.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  tabC.registry.remember.checked = false;
  tabC.registry.key.value = 'session-forget-second';
  tabC.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(tabC.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  tabD.pauseLocks();
  respond(tabD.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  tabC.registry.forget.listeners.click[0]({});
  await flush();
  assert(tabD.lockQueue.length === 2, 'both commit and Forget must queue behind held origin lock in reverse order, queued=' + tabD.lockQueue.length);
  tabD.resumeLocks();
  await flush();
  assert(keyOf(shared2) === null, 'commit->Forget order ends with no key');
  const fresh2 = boot(null, shared2);
  await flush();
  assert(fresh2.registry.unlock.hidden === false && fresh2.pending.length === 0, 'fresh page after reversed order cannot recover key');
}

async function scenarioFallbackTombstoneBlocksPendingUnlock() {
  const shared = makeStorage({});
  const tabA = boot(null, shared);
  const tabB = boot(null, shared);
  tabB.registry.remember.checked = true;
  tabB.registry.key.value = 'pending-fallback';
  tabB.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  tabA.registry.remember.checked = false;
  tabA.registry.key.value = 'session-fallback';
  tabA.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(tabA.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const origSet = shared.setItem;
  shared.setItem = (k, v) => {
    if (String(k) === KEY + '.revoked') throw new Error('primary tombstone unavailable');
    return origSet(k, v);
  };
  shared.autoEvents = false; // storage events not delivered at all
  tabA.registry.forget.listeners.click[0]({});
  await flush();
  assert(shared.getItem(KEY + '.revoked.alt') !== undefined, 'fallback tombstone should be written');
  respond(tabB.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(shared.getItem(KEY) === null, 'fallback tombstone must block pending commit before events');
  assert(tabB.registry.unlock.hidden === false, 'pending tab must lock via fallback tombstone');
  const fresh = boot(null, shared);
  await flush();
  assert(fresh.registry.unlock.hidden === false, 'fresh page must honor fallback tombstone');
}

async function scenarioDelayed401IdenticalKeyNewerGeneration() {
  const shared = makeStorage({});
  shared.setItem(KEY, recordJson('same-key', 'gen-one', 100));
  const oldTab = boot(null, shared);
  await flush();
  const oldStatus = oldTab.pending.find((p) => p.url.endsWith('/status') && !p.done);
  assert(!!oldStatus, 'old tab status request should be in flight');
  // Another tab explicitly saves the SAME raw key string with a newer generation.
  shared.setItem(KEY, recordJson('same-key', 'gen-two', 200));
  respond(oldStatus, 401, { ok: false });
  await flush();
  assert(keyOf(shared) === 'same-key', 'old 401 must not delete newer generation with same key string');
  const meta = recOf(shared);
  assert(meta && meta.gen === 'gen-two', 'newer metadata generation must be preserved');
  assert(oldTab.registry.unlock.hidden === false, 'old tab should lock itself without deleting shared credential');
}

async function scenarioDraftRefreshServerWins() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'draft-key');
  const env = boot(null, shared);
  await flush();
  respond(env.pending.find((p) => p.url.includes('/changelog')), 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  respond(env.pending.find((p) => p.url.endsWith('/status') && !p.done), 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: null });
  respond(env.pending.find((p) => p.url.endsWith('/config') && !p.done && (!p.opts || p.opts.method !== 'POST')), 200, {
    ok: true, config: {}, editable: { providers: ['A'], timeout_seconds: 20 },
  });
  await flush();
  // Unchanged providers input event must not create a draft.
  const prov = configInput(env, 'providers');
  fireInput(prov);
  // Genuine timeout draft.
  const timeout = configInput(env, 'timeout_seconds');
  timeout.value = '25';
  fireInput(timeout);
  // Refresh delivers newer server values for both fields.
  env.registry.refresh.listeners.click[0]({});
  await flush();
  respond(env.pending.filter((p) => p.url.includes('/changelog') && !p.done).pop(), 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  respond(env.pending.filter((p) => p.url.endsWith('/status') && !p.done).pop(), 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: null });
  respond(env.pending.filter((p) => p.url.endsWith('/config') && !p.done && (!p.opts || p.opts.method !== 'POST')).pop(), 200, {
    ok: true, config: {}, editable: { providers: ['B'], timeout_seconds: 30 },
  });
  await flush();
  assert(configInput(env, 'providers').value === 'B', 'refreshed providers must be visible, got: ' + configInput(env, 'providers').value);
  assert(configInput(env, 'timeout_seconds').value === '30', 'server refreshed timeout should replace stale draft, got: ' + configInput(env, 'timeout_seconds').value);
  const t2 = configInput(env, 'timeout_seconds');
  t2.value = '31';
  fireInput(t2);
  env.registry['config-save'].listeners.click[0]({});
  await flush();
  const post = env.pending.find((p) => p.url.endsWith('/config') && !p.done && p.opts && p.opts.method === 'POST');
  assert(!!post, 'save should POST');
  const sent = JSON.parse(post.opts.body);
  assert(sent.config.timeout_seconds === 31 && Object.keys(sent.config).length === 1 && sent.config.providers === undefined, 'refreshed providers must be absent from timeout-only POST: ' + post.opts.body);
  respond(post, 200, { ok: true, config: {}, editable: { providers: ['B'], timeout_seconds: 31 } });
  await flush();
  assert(configInput(env, 'providers').value === 'B', 'refreshed providers must remain visible after save');
}

async function scenarioForgetHeldAndRejectedLockZeroRequests() {
  // Held lock: Forget clears UI/key synchronously; zero authenticated requests.
  const shared = makeStorage({});
  const env = boot(null, shared);
  env.registry.remember.checked = false;
  env.registry.key.value = 'held-session-key';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(env.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const beforePending = env.pending.length;
  env.pauseLocks();
  env.registry.forget.listeners.click[0]({});
  await flush();
  assert(env.registry.unlock.hidden === false && env.registry.controls.hidden === true, 'Forget must clear authenticated controls synchronously while lock held');
  assert(env.registry['config'].hidden === true && env.registry['history-section'].hidden === true, 'protected sections must hide synchronously');
  env.registry.refresh.listeners.click[0]({});
  env.registry.preview.listeners.click[0]({});
  env.registry['sync-now'].listeners.click[0]({});
  env.registry['config-save'].listeners.click[0]({});
  await flush();
  assert(env.pending.length === beforePending, 'zero new authenticated requests after Forget while lock held, delta=' + (env.pending.length - beforePending));
  env.resumeLocks();
  await flush();
  assert(keyOf(shared) === null, 'resumed held lock leaves no credential');
  assert(env.registry.unlock.hidden === false, 'held-lock Forget remains locked');
  // Rejected lock: local cleanup already happened; report unconfirmed, stay locked, zero requests.
  const shared2 = makeStorage({});
  const env2 = boot(null, shared2);
  env2.registry.remember.checked = false;
  env2.registry.key.value = 'rejected-lock-session';
  env2.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(env2.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const before2 = env2.pending.length;
  env2.rejectLocks(true);
  env2.registry.forget.listeners.click[0]({});
  await flush();
  assert(env2.registry.unlock.hidden === false && env2.registry.controls.hidden === true, 'rejected-lock Forget must stay locked');
  env2.registry.refresh.listeners.click[0]({});
  env2.registry.preview.listeners.click[0]({});
  await flush();
  assert(env2.pending.length === before2, 'rejected-lock Forget must trigger zero authenticated requests');
  const t = env2.registry.status.textContent.toLowerCase();
  assert(t.includes('could not clear') || t.includes('无法清除'), 'rejected lock must report shared revocation unconfirmed, got: ' + env2.registry.status.textContent);
}

async function scenarioFailedRememberWriteThen401AndFreshPage() {
  const shared = makeStorage({});
  const env = boot(null, shared);
  const origSet = shared.setItem;
  shared.setItem = (k, v) => {
    if (String(k) === KEY) throw new Error('quota exceeded');
    return origSet(k, v);
  };
  env.registry.remember.checked = true;
  env.registry.key.value = 'not-persisted-secret';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(env.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(shared.getItem(KEY) === null, 'failed Remember write must not leave raw key or record');
  assert(env.registry.remember.checked === false, 'Remember must not be reported when persistence write failed');
  assert(env.registry.unlock.hidden === true, 'failed-persistence session stays usable in memory');
  const statusReq = env.pending.find((p) => p.url.endsWith('/status') && !p.done);
  assert(!!statusReq, 'status request should be pending after failed Remember session');
  respond(statusReq, 401, { ok: false });
  await flush();
  assert(env.registry.unlock.hidden === false, '401 locks failed-persistence session');
  const fresh = boot(null, shared);
  await flush();
  assert(fresh.registry.unlock.hidden === false && fresh.pending.length === 0, 'fresh page cannot load failed Remember credential');
}

async function scenarioNoLocksFailClosedNoPersistence() {
  const shared = makeStorage({});
  const env = boot(null, shared, null, { noLocks: true });
  env.registry.remember.checked = true;
  env.registry.key.value = 'nolock-secret';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(env.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(shared.getItem(KEY) === null && keyOf(shared) === null, 'without cross-tab locks no credential may be persisted');
  assert(env.registry.remember.checked === false, 'Remember must clear when locking unavailable (fail-closed)');
  assert(env.registry.unlock.hidden === true, 'session may continue in memory without persistence');
  env.registry.forget.listeners.click[0]({});
  await flush();
  assert(shared.getItem(KEY) === null, 'Forget without locks leaves no credential');
  const fresh = boot(null, shared);
  await flush();
  assert(fresh.registry.unlock.hidden === false && fresh.pending.length === 0, 'fresh page has no persisted session');
}

async function scenarioOverlappingDashboardStaleRejected() {
  const shared = makeStorage({});
  shared.setItem(KEY, recordJson('overlap-key', 'gen-overlap', 100));
  const env = boot(null, shared);
  await flush();
  const oldStatus = env.pending.find((p) => p.url.endsWith('/status') && !p.done);
  const oldConfig = env.pending.find((p) => p.url.endsWith('/config') && !p.done && (!p.opts || p.opts.method !== 'POST'));
  assert(!!oldStatus && !!oldConfig, 'initial dashboard requests should be pending');
  env.registry.refresh.listeners.click[0]({});
  await flush();
  const newStatus = env.pending.filter((p) => p.url.endsWith('/status') && !p.done && p !== oldStatus).pop();
  const newConfig = env.pending.filter((p) => p.url.endsWith('/config') && !p.done && p !== oldConfig && (!p.opts || p.opts.method !== 'POST')).pop();
  assert(!!newStatus && !!newConfig, 'newer dashboard requests should be pending');
  respond(newStatus, 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: { written: false, changed_fields: 2, providers: [] } });
  respond(newConfig, 200, { ok: true, config: {}, editable: { providers: ['B'], timeout_seconds: 20 } });
  await flush();
  assert(configInput(env, 'providers').value === 'B' && configInput(env, 'timeout_seconds').value === '20', 'newer dashboard values should render');
  const t = configInput(env, 'timeout_seconds');
  t.value = '25';
  fireInput(t);
  respond(oldStatus, 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: { written: true, changed_fields: 10, providers: [] } });
  respond(oldConfig, 200, { ok: true, config: {}, editable: { providers: ['A'], timeout_seconds: 10 } });
  await flush();
  assert(configInput(env, 'providers').value === 'B', 'older config response must be rejected, providers stale');
  assert(configInput(env, 'timeout_seconds').value === '25', 'older config response must not discard draft made against newer values');
}

async function scenarioStartupRequiresLockForRestoreAndMigration() {
  const seeds = [recordJson('existing-json-key', 'gen-existing', 100), 'legacy-raw-key'];
  for (const seed of seeds) {
    const shared = makeStorage({});
    shared.setItem(KEY, seed);
    shared.setItem(KEY + '.meta', JSON.stringify({ gen: 'obsolete-meta', unlockStartedAt: 50 }));
    const env = boot(null, shared, null, { noLocks: true });
    await flush();
    assert(env.registry.unlock.hidden === false && env.registry.controls.hidden === true, 'startup without locks must stay locked for seed ' + seed);
    assert(env.pending.length === 0, 'startup without locks must issue zero authenticated requests for seed ' + seed);
    assert(shared.getItem(KEY) === seed, 'startup without locks must not rewrite/migrate record for seed ' + seed);
    assert(shared.getItem(KEY + '.meta') !== null, 'startup without locks must not touch legacy metadata for seed ' + seed);
  }
  const shared2 = makeStorage({});
  shared2.__lockState = makeLockState();
  shared2.__lockState.reject(true);
  shared2.setItem(KEY, recordJson('rejected-lock-key', 'gen-reject', 100));
  const env2 = boot(null, shared2);
  await flush();
  assert(env2.registry.unlock.hidden === false && env2.pending.length === 0, 'rejected startup lock must stay locked with zero requests');
  assert(keyOf(shared2) === 'rejected-lock-key', 'rejected startup lock must not delete record');
}

async function scenarioDelayed401CleanupQueuedBehindNewerCommit() {
  const shared = makeStorage({});
  shared.setItem(KEY, recordJson('same-key', 'gen-old', 100));
  const tabA = boot(null, shared);
  await flush();
  const oldStatus = tabA.pending.find((p) => p.url.endsWith('/status') && !p.done);
  assert(!!oldStatus, 'old tab status request in flight');
  // Remove old record so tab B starts locked, then queue a newer Remember commit.
  // A delayed 401 only locks the old tab; transient auth failures no longer queue shared deletion.
  shared.removeItem(KEY);
  const tabB = boot(null, shared);
  await flush();
  tabB.registry.remember.checked = true;
  tabB.registry.key.value = 'same-key';
  tabB.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  tabB.pauseLocks();
  respond(tabB.pending[tabB.pending.length - 1], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  respond(oldStatus, 401, { ok: false });
  await flush();
  assert(tabB.lockQueue.length === 1, 'newer Remember commit queues; transient 401 does not queue shared deletion, queued=' + tabB.lockQueue.length);
  tabB.resumeLocks();
  await flush();
  const rec = recOf(shared);
  assert(rec && rec.key === 'same-key' && rec.gen !== 'gen-old', '401 lock must not erase newer commit');
  assert(tabA.registry.unlock.hidden === false, 'old tab locks itself');
  assert(tabB.registry.unlock.hidden === true, 'newer commit tab stays unlocked');
}

async function scenarioStorageEventGenerationAware() {
  // Delayed removal event for old generation must not delete newer same-key record.
  const shared = makeStorage({});
  shared.setItem(KEY, recordJson('same-key', 'gen-one', 100));
  const tabA = boot(null, shared);
  await flush();
  shared.setItem(KEY, recordJson('same-key', 'gen-two', 200));
  const oldRaw = recordJson('same-key', 'gen-one', 100);
  for (const fn of (tabA.winListeners.storage || [])) fn({ key: KEY, oldValue: oldRaw, newValue: null });
  await flush();
  assert(recOf(shared).gen === 'gen-two' && keyOf(shared) === 'same-key', 'delayed removal of old generation must preserve newer record');
  assert(tabA.registry.unlock.hidden === false, 'old generation receiving tab should lock');
  // Replacement event carries serialized record; parses generation and locks receiving tab without deleting record.
  const shared2 = makeStorage({});
  shared2.setItem(KEY, recordJson('same-key', 'gen-one', 100));
  const tabC = boot(null, shared2);
  await flush();
  const newRaw = recordJson('same-key', 'gen-two', 200);
  shared2.setItem(KEY, newRaw);
  for (const fn of (tabC.winListeners.storage || [])) fn({ key: KEY, oldValue: recordJson('same-key', 'gen-one', 100), newValue: newRaw });
  await flush();
  assert(recOf(shared2).gen === 'gen-two' && keyOf(shared2) === 'same-key', 'replacement event must not delete newer record');
  assert(tabC.registry.unlock.hidden === false, 'replacement generation locks old tab');
}

async function scenarioExplicitUnlockParsedRecordAndNewerGeneration() {
  // Explicit unlock with existing same-key record already stored. Startup lock
  // rejects once so the page starts locked while the record remains in storage.
  const shared = makeStorage({});
  shared.__lockState = makeLockState();
  shared.__lockState.reject(true);
  shared.setItem(KEY, recordJson('same-key', 'gen-existing', 100));
  const env = boot(null, shared);
  await flush();
  assert(env.registry.unlock.hidden === false && keyOf(shared) === 'same-key', 'startup lock rejection leaves page locked with record intact');
  env.rejectLocks(false);
  env.registry.remember.checked = true;
  env.registry.key.value = 'same-key';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(env.pending[env.pending.length - 1], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  // Existing same-key record must not reject a valid unlock; it commits a new generation.
  const rec = recOf(shared);
  assert(env.registry.unlock.hidden === true && rec && rec.key === 'same-key' && rec.gen !== 'gen-existing', 'explicit unlock with existing same-key record must succeed and commit new record');
  // Newer generation committed by another tab while auth pending must win.
  const shared2 = makeStorage({});
  const tab = boot(null, shared2);
  await flush();
  tab.registry.remember.checked = true;
  tab.registry.key.value = 'same-key';
  tab.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const started = tab.pending[tab.pending.length - 1];
  shared2.setItem(KEY, recordJson('same-key', 'gen-newer-other-tab', Date.now() + 10000));
  respond(started, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(recOf(shared2).gen === 'gen-newer-other-tab', 'newer generation committed by another tab must be preserved');
  assert(tab.registry.unlock.hidden === false, 'tab whose auth was pending behind newer commit must lock');
}

async function scenarioRecordCommitWithMetaCleanupFailure() {
  const shared = makeStorage({});
  const env = boot(null, shared);
  const origRemove = shared.removeItem;
  shared.removeItem = (k) => {
    if (String(k) === KEY + '.meta') throw new Error('metadata cleanup failed');
    return origRemove(k);
  };
  env.registry.remember.checked = true;
  env.registry.key.value = 'record-committed-secret';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  respond(env.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const rec = recOf(shared);
  assert(rec && rec.key === 'record-committed-secret' && rec.gen && rec.legacy === false, 'record write is commit point even when meta cleanup throws');
  assert(env.registry.remember.checked === true, 'UI must report remembered after record commit');
  assert(env.registry.unlock.hidden === true, 'session remains unlocked');
  const fresh = boot(null, shared);
  await flush();
  assert(fresh.registry.unlock.hidden === true && keyOf(shared) === 'record-committed-secret', 'fresh page restores committed record consistently');
}

async function scenarioRestoreSupersededByRevocationAndUnlock() {
  // Revocation while restore lock is queued invalidates install and dispatch.
  const shared = makeStorage({});
  shared.__lockState = makeLockState();
  shared.__lockState.pause();
  shared.setItem(KEY, recordJson('restored-key', 'gen-r', 100));
  const env = boot(null, shared);
  await flush();
  assert(env.registry.unlock.hidden === false && env.pending.length === 0, 'restore should be queued behind held lock with no requests');
  for (const fn of (env.winListeners.storage || [])) fn({ key: KEY + '.revoked', newValue: JSON.stringify({ removedGen: 'gen-r', at: 200 }) });
  await flush();
  env.resumeLocks();
  await flush();
  assert(env.pending.length === 0, 'revoked restore must dispatch zero authenticated requests');
  assert(env.registry.unlock.hidden === false, 'revoked restore must not install session');
  assert(keyOf(shared) === null, 'revoked restore cleanup removes credential');
  // Explicit unlock while restore is queued supersedes restore; only explicit
  // requests are dispatched and commit succeeds for same-key newer unlock.
  const shared2 = makeStorage({});
  shared2.__lockState = makeLockState();
  shared2.__lockState.pause();
  shared2.setItem(KEY, recordJson('same-key', 'gen-old', 100));
  const tab = boot(null, shared2);
  await flush();
  assert(tab.pending.length === 0, 'queued restore has not dispatched yet');
  tab.registry.remember.checked = true;
  tab.registry.key.value = 'same-key';
  tab.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  assert(tab.pending.length === 0, 'Remember generation acquisition waits for origin lock; no auth request yet');
  tab.resumeLocks();
  await flush();
  assert(tab.pending.length === 1, 'only explicit unlock history request should be pending after lock acquisition');
  respond(tab.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(tab.registry.unlock.hidden === true, 'superseding explicit unlock should succeed');
  const rec = recOf(shared2);
  assert(rec && rec.key === 'same-key' && rec.gen !== 'gen-old', 'explicit unlock should commit new generation');
  assert(tab.pending.filter((p) => p.url.includes('/status')).length === 1, 'superseded restore must not dispatch its own dashboard requests');
  assert(tab.pending.filter((p) => p.url.includes('/changelog')).length === 1, 'superseded restore must not dispatch history');
}

async function scenarioMemoryOnlyUnlockKeepsSharedRecord() {
  for (const mode of ['noLocks', 'reject']) {
    for (const key of ['same-key', 'different-key']) {
      const shared = makeStorage({});
      const originalRecord = recordJson('same-key', 'gen-existing', 100);
      shared.setItem(KEY, originalRecord);
      shared.setItem(KEY + '.meta', 'obsolete-meta-bytes');
      let env;
      if (mode === 'noLocks') {
        env = boot(null, shared, null, { noLocks: true });
      } else {
        shared.__lockState = makeLockState();
        shared.__lockState.reject(true);
        env = boot(null, shared);
      }
      await flush();
      assert(env.registry.unlock.hidden === false, mode + ' startup should stay locked');
      env.registry.remember.checked = true;
      env.registry.key.value = key;
      env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
      await flush();
      respond(env.pending[0], 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
      await flush();
      assert(env.registry.unlock.hidden === true, mode + ' explicit unlock must succeed in memory for key ' + key);
      assert(env.registry.remember.checked === false, mode + ' Remember must clear in memory-only mode');
      assert(shared.getItem(KEY) === originalRecord, mode + ' shared record bytes must stay unchanged for key ' + key);
      assert(shared.getItem(KEY + '.meta') === 'obsolete-meta-bytes', mode + ' obsolete metadata bytes must stay unchanged for key ' + key);
    }
  }
}

async function scenarioReplacementAndBrowserClearEvents() {
  // Delayed replacement notification for old generation must not lock newer session.
  const shared = makeStorage({});
  shared.setItem(KEY, recordJson('same-key', 'gen-two', 200));
  const tabNew = boot(null, shared);
  await flush();
  assert(tabNew.registry.unlock.hidden === true, 'newer record session unlocked');
  for (const fn of (tabNew.winListeners.storage || [])) fn({
    key: KEY, oldValue: recordJson('same-key', 'gen-one', 100), newValue: recordJson('same-key', 'gen-one', 100),
  });
  await flush();
  assert(tabNew.registry.unlock.hidden === true, 'stale replacement notification must not lock newer session');
  assert(recOf(shared).gen === 'gen-two', 'stale replacement must not alter newer record');
  // Real browser clear (key=null/old=null) locks remembered session.
  const shared2 = makeStorage({});
  shared2.setItem(KEY, recordJson('same-key', 'gen-one', 100));
  const env = boot(null, shared2);
  await flush();
  shared2.clear();
  for (const fn of (env.winListeners.storage || [])) fn({ key: null, oldValue: null, newValue: null });
  await flush();
  assert(env.registry.unlock.hidden === false, 'browser clear event must lock remembered session');
  assert(shared2.getItem(KEY) === null, 'clear leaves no record');
  // Queued browser clear delivered after another tab commits newer record:
  // lock old tab but preserve newer record.
  const shared3 = makeStorage({});
  shared3.setItem(KEY, recordJson('same-key', 'gen-one', 100));
  const env3 = boot(null, shared3);
  await flush();
  shared3.clear();
  shared3.setItem(GENKEY, JSON.stringify({ id: 'gen-after-clear' }));
  shared3.setItem(KEY, recordJsonGen('same-key', 'gen-two', 300, 'gen-after-clear'));
  for (const fn of (env3.winListeners.storage || [])) fn({ key: null, oldValue: null, newValue: null });
  await flush();
  assert(env3.registry.unlock.hidden === false, 'old tab locks on delayed clear');
  assert(recOf(shared3) && recOf(shared3).gen === 'gen-two' && keyOf(shared3) === 'same-key', 'delayed clear must preserve newer valid record');
}

async function scenarioConfigSaveBlocksActions() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'blocks-key');
  const env = boot(null, shared);
  await flush();
  respond(env.pending.find((p) => p.url.includes('/changelog')), 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  respond(env.pending.find((p) => p.url.endsWith('/status') && !p.done), 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: null });
  respond(env.pending.find((p) => p.url.endsWith('/config') && !p.done && (!p.opts || p.opts.method !== 'POST')), 200, { ok: true, config: {}, editable: { timeout_seconds: 20 } });
  await flush();
  const t = configInput(env, 'timeout_seconds');
  t.value = '25';
  fireInput(t);
  env.registry['config-save'].listeners.click[0]({});
  await flush();
  const post = env.pending.find((p) => p.url.endsWith('/config') && !p.done && p.opts && p.opts.method === 'POST');
  assert(!!post, 'save POST pending');
  const before = env.pending.length;
  env.registry.preview.listeners.click[0]({});
  env.registry['sync-now'].listeners.click[0]({});
  await flush();
  assert(env.pending.length === before, 'Preview/Sync must send zero requests while config save pending');
  assert(env.registry.preview.disabled === true && env.registry['sync-now'].disabled === true, 'Preview/Sync must be disabled during save');
  respond(post, 500, { ok: false, error: 'boom' });
  await flush();
  assert(env.registry.preview.disabled === false && env.registry['sync-now'].disabled === false, 'actions recover after failed save');
  // Success path recovery.
  const t2 = configInput(env, 'timeout_seconds');
  t2.value = '26';
  fireInput(t2);
  env.registry['config-save'].listeners.click[0]({});
  await flush();
  const post2 = env.pending.find((p) => p.url.endsWith('/config') && !p.done && p.opts && p.opts.method === 'POST');
  const before2 = env.pending.length;
  env.registry.preview.listeners.click[0]({});
  env.registry['sync-now'].listeners.click[0]({});
  await flush();
  assert(env.pending.length === before2, 'actions blocked during second save');
  respond(post2, 200, { ok: true, config: {}, editable: { timeout_seconds: 26 } });
  await flush();
  assert(env.registry.preview.disabled === false && env.registry['sync-now'].disabled === false, 'actions recover after successful save');
  env.registry.preview.listeners.click[0]({});
  await flush();
  assert(env.pending.some((p) => p.url.endsWith('/preview') && !p.done), 'Preview works after save completes');
}

async function scenarioConfigSaveAuthFailuresPreserveCredential() {
  for (const status of [401, 403]) {
    const shared = makeStorage({});
    shared.setItem(KEY, 'cfg-auth-key');
    const env = boot(null, shared);
    await flush();
    respond(env.pending.find((p) => p.url.includes('/changelog') && !p.done), 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
    await flush();
    respond(env.pending.find((p) => p.url.endsWith('/status') && !p.done), 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: null });
    respond(env.pending.find((p) => p.url.endsWith('/config') && !p.done && (!p.opts || p.opts.method !== 'POST')), 200, { ok: true, config: {}, editable: { timeout_seconds: 20 } });
    await flush();
    const before = shared.getItem(KEY);
    const input = configInput(env, 'timeout_seconds');
    input.value = '25';
    fireInput(input);
    env.registry['config-save'].listeners.click[0]({});
    await flush();
    const post = env.pending.find((p) => p.url.endsWith('/config') && !p.done && p.opts && p.opts.method === 'POST');
    assert(!!post, status + ' config-save POST pending');
    assert(post.opts.headers && post.opts.headers['X-Management-Key'] === 'cfg-auth-key', status + ' config-save uses exact remembered key');
    respond(post, status, { ok: false, error: 'auth failed' });
    await flush();
    assert(env.registry.unlock.hidden === false, status + ' locks the active tab');
    assert(env.registry.controls.hidden === true, status + ' hides protected controls');
    assert(shared.getItem(KEY) === before, status + ' does not delete or rewrite the remembered credential');
    assert(keyOf(shared) === 'cfg-auth-key', status + ' preserved credential key remains available');
  }
}

async function scenarioOlderMarkerDuringExplicitUnlock() {
  const shared = makeStorage({});
  const tab = boot(null, shared);
  await flush();
  tab.registry.remember.checked = true;
  tab.registry.key.value = 'newer-explicit-key';
  tab.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const historyReq = tab.pending[tab.pending.length - 1];
  assert(!historyReq.done, 'explicit unlock history request pending');
  const before = tab.pending.length;
  // Delayed old revocation marker predates this explicit unlock's start.
  for (const fn of (tab.winListeners.storage || [])) fn({
    key: KEY + '.revoked', newValue: JSON.stringify({ removedGen: 'older-generation', at: Date.now() - 60000 }),
  });
  await flush();
  assert(tab.pending.length === before && !historyReq.done, 'older marker must not cancel pending explicit unlock');
  respond(historyReq, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(tab.registry.unlock.hidden === true, 'newer explicit unlock must complete after older marker');
  assert(recOf(shared).key === 'newer-explicit-key', 'newer explicit credential persists');
  assert(tab.registry.unlock.disabled === false, 'busy state must clear after superseded-marker lock attempt');
}

async function scenarioNoLockAuthFailurePreservesLegacyRecord() {
  for (const status of [401, 403]) {
    const shared = makeStorage({});
    shared.setItem(KEY, 'legacy-raw-key');
    shared.setItem(KEY + '.meta', 'legacy-meta-bytes');
    const env = boot(null, shared, null, { noLocks: true });
    await flush();
    assert(env.registry.unlock.hidden === false, 'no-lock startup locked');
    env.registry.key.value = 'legacy-raw-key';
    env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
    await flush();
    const req = env.pending[env.pending.length - 1];
    assert(!req.done, 'explicit unlock request pending');
    respond(req, status, { ok: false, error: 'rejected' });
    await flush();
    assert(shared.getItem(KEY) === 'legacy-raw-key', 'no-lock ' + status + ' must preserve legacy raw key bytes');
    assert(shared.getItem(KEY + '.meta') === 'legacy-meta-bytes', 'no-lock ' + status + ' must preserve legacy metadata bytes');
    assert(env.registry.unlock.hidden === false && env.registry.unlock.disabled === false, 'page returns to usable locked state');
  }
}

async function scenarioOlderTombstoneDoesNotMaskNewerRemoval() {
  // Retained old Forget marker predates active newer record; another tab
  // removes newer record and replacement exists: must lock affected tab,
  // never delete the replacement record.
  const shared = makeStorage({});
  shared.setItem(KEY + '.revoked', JSON.stringify({ removedGen: 'gen-old', at: 100 }));
  shared.setItem(KEY, recordJson('same-key', 'gen-two', 200));
  const tab = boot(null, shared);
  await flush();
  assert(tab.registry.unlock.hidden === true, 'newer record unlocked despite older tombstone');
  shared.removeItem(KEY);
  shared.setItem(KEY, recordJson('same-key', 'gen-replacement', 300));
  for (const fn of (tab.winListeners.storage || [])) fn({
    key: KEY, oldValue: recordJson('same-key', 'gen-two', 200), newValue: null,
  });
  await flush();
  assert(tab.registry.unlock.hidden === false, 'removed active generation must lock affected tab even with older tombstone');
  assert(recOf(shared).gen === 'gen-replacement' && keyOf(shared) === 'same-key', 'replacement record must be preserved');
  // No replacement: removed newer record locks tab and storage stays empty.
  const shared2 = makeStorage({});
  shared2.setItem(KEY + '.revoked', JSON.stringify({ removedGen: 'gen-old', at: 100 }));
  shared2.setItem(KEY, recordJson('same-key', 'gen-two', 200));
  const tab2 = boot(null, shared2);
  await flush();
  shared2.removeItem(KEY);
  for (const fn of (tab2.winListeners.storage || [])) fn({
    key: KEY, oldValue: recordJson('same-key', 'gen-two', 200), newValue: null,
  });
  await flush();
  assert(tab2.registry.unlock.hidden === false, 'removed active generation locks tab without replacement');
  assert(keyOf(shared2) === null, 'removed record stays absent');
}

async function scenarioRejectedLockLocalInvalidation() {
  // Removal event while origin lock rejects: tab still locks locally; newer
  // replacement record must be preserved (no acquired lock => no deletion).
  const shared = makeStorage({});
  shared.setItem(KEY, recordJson('same-key', 'gen-one', 100));
  const tab = boot(null, shared);
  await flush();
  assert(tab.registry.unlock.hidden === true, 'restored session unlocked');
  shared.setItem(KEY, recordJson('same-key', 'gen-two', 300));
  shared.__lockState.reject(true);
  for (const fn of (tab.winListeners.storage || [])) fn({
    key: KEY, oldValue: recordJson('same-key', 'gen-one', 100), newValue: null,
  });
  await flush();
  assert(tab.registry.unlock.hidden === false, 'removed generation must lock even when lock rejects');
  assert(recOf(shared).gen === 'gen-two' && keyOf(shared) === 'same-key', 'replacement record preserved without acquired lock');
  // Browser clear event with rejected lock: remembered session locks locally.
  const shared2 = makeStorage({});
  shared2.setItem(KEY, recordJson('same-key', 'gen-one', 100));
  const tab2 = boot(null, shared2);
  await flush();
  shared2.__lockState.reject(true);
  shared2.clear();
  for (const fn of (tab2.winListeners.storage || [])) fn({ key: null, oldValue: null, newValue: null });
  await flush();
  assert(tab2.registry.unlock.hidden === false, 'browser clear must lock remembered session even when lock rejects');
  // Delayed clear + newer replacement record with rejected lock: old tab locks,
  // replacement record stays intact.
  const shared3 = makeStorage({});
  shared3.setItem(KEY, recordJson('same-key', 'gen-one', 100));
  const tab3 = boot(null, shared3);
  await flush();
  shared3.__lockState.reject(true);
  shared3.clear();
  shared3.setItem(GENKEY, JSON.stringify({ id: 'gen-after-clear' }));
  shared3.setItem(KEY, recordJsonGen('same-key', 'gen-two', 300, 'gen-after-clear'));
  for (const fn of (tab3.winListeners.storage || [])) fn({ key: null, oldValue: null, newValue: null });
  await flush();
  assert(tab3.registry.unlock.hidden === false, 'old tab locks on clear with newer replacement');
  assert(recOf(shared3).gen === 'gen-two', 'newer replacement record preserved on clear');
}

async function scenarioPostSyncRefreshSupersedesHistory() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'sync-refresh-key');
  const env = boot(null, shared);
  await flush();
  respond(env.pending.find((p) => p.url.includes('/changelog')), 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  respond(env.pending.find((p) => p.url.endsWith('/status') && !p.done), 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: null });
  respond(env.pending.find((p) => p.url.endsWith('/config') && !p.done && (!p.opts || p.opts.method !== 'POST')), 200, { ok: true, config: {}, editable: { timeout_seconds: 20 } });
  await flush();
  // Start Sync; while it is pending a timer/visibility refresh begins a history GET.
  env.registry['sync-now'].listeners.click[0]({});
  await flush();
  const syncReq = env.pending.find((p) => p.url.endsWith('/sync') && !p.done);
  assert(!!syncReq, 'sync POST pending');
  env.registry.refresh.listeners.click[0]({});
  await flush();
  const staleHistory = env.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!staleHistory, 'timer history GET pending during sync');
  // Sync succeeds: fresh page-one history fetch must start even while loading true.
  respond(syncReq, 200, { ok: true, dry_run: false, written: true, changed_fields: 1, duration_ms: 4, providers: [] });
  await flush();
  const freshHistory = env.pending.find((p) => p.url.includes('/changelog') && !p.done && p !== staleHistory);
  assert(!!freshHistory, 'fresh page-one history fetch must start after successful sync even though older GET is loading');
  const freshRun = { written_at: '2026-12-15T12:00:00Z', changed_fields: 7, providers: [] };
  respond(freshHistory, 200, { runs: [freshRun], page: 1, total_pages: 1, total_runs: 1 });
  await flush();
  const freshText = textOf(env.registry.history);
  assert(freshText.includes('7'), 'fresh history run changed_fields=7 must render');
  assert(!freshText.includes('No model metadata changes have been written yet.'), 'fresh history must not show empty state');
  // Older history response arrives late with empty page; it must not replace fresh data.
  respond(staleHistory, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(textOf(env.registry.history) === freshText && textOf(env.registry.history).includes('7'), 'delayed stale response must not replace fresh run with empty state');
  assert(env.registry.refresh.disabled === false, 'busy state clears after fresh history resolves');
  // Reverse completion order: stale timer GET completes while forced page-one
  // fresh GET is still pending. Stale response must neither clear busy state
  // nor replace history, then fresh response with run 9 renders.
  env.registry['sync-now'].listeners.click[0]({});
  await flush();
  const syncReq2 = env.pending.find((p) => p.url.endsWith('/sync') && !p.done);
  assert(!!syncReq2, 'second sync POST pending');
  env.registry.refresh.listeners.click[0]({});
  await flush();
  const stale2 = env.pending.find((p) => p.url.includes('/changelog') && !p.done);
  respond(syncReq2, 200, { ok: true, dry_run: false, written: true, changed_fields: 2, duration_ms: 5, providers: [] });
  await flush();
  const fresh2 = env.pending.find((p) => p.url.includes('/changelog') && !p.done && p !== stale2);
  assert(!!fresh2, 'second forced history fetch pending');
  respond(stale2, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(env.registry.refresh.disabled === true, 'stale completion must not clear busy while fresh page-one request pending');
  assert(textOf(env.registry.history) === freshText, 'stale completion must not replace displayed fresh history');
  respond(fresh2, 200, {
    runs: [{ written_at: '2026-12-15T12:05:00Z', changed_fields: 9, providers: [] }],
    page: 1, total_pages: 1, total_runs: 1,
  });
  await flush();
  assert(textOf(env.registry.history).includes('9'), 'second fresh run changed_fields=9 must render');
  assert(env.registry.refresh.disabled === false, 'busy clears after second fresh history');
}

async function scenarioClearDuringPendingRemember() {
  const shared = makeStorage({});
  const tab = boot(null, shared);
  await flush();
  tab.registry.remember.checked = true;
  tab.registry.key.value = 'pending-clear-secret';
  tab.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const req = tab.pending[tab.pending.length - 1];
  assert(!req.done, 'Remember unlock history request pending');
  // Another tab clears browser storage while authentication is pending.
  shared.clear();
  for (const fn of (tab.winListeners.storage || [])) fn({ key: null, oldValue: null, newValue: null });
  await flush();
  assert(tab.registry.unlock.hidden === false, 'observed clear must invalidate pending Remember unlock');
  respond(req, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(tab.registry.unlock.hidden === false, 'late successful response must not install cleared pending unlock');
  assert(shared.getItem(KEY) === null, 'raw management key must not be re-persisted after observed clear');
  assert(shared.getItem(KEY + '.meta') === null, 'metadata must not be written after observed clear');
  assert(tab.registry.remember.checked === false, 'Remember stays cleared');
}

async function scenarioMarkerLocalLockNoSharedDeletion() {
  for (const mode of ['unavailable', 'throw']) {
    const shared = makeStorage({});
    const original = recordJson('same-key', 'gen-two', 200);
    shared.setItem(KEY, original);
    const tab = boot(null, shared);
    await flush();
    assert(tab.registry.unlock.hidden === true, mode + ' restored session unlocked');
    if (mode === 'unavailable') {
      tab.navigator.locks = null;
    } else {
      tab.navigator.locks.request = () => { throw new Error('sync lock throw'); };
    }
    for (const fn of (tab.winListeners.storage || [])) fn({
      key: KEY + '.revoked', newValue: JSON.stringify({ removedGen: 'gen-two', at: 300 }),
    });
    await flush();
    assert(tab.registry.unlock.hidden === false, mode + ' marker must still lock affected tab locally');
    assert(shared.getItem(KEY) === original, mode + ' marker must not delete shared record without acquired lock');
    assert(recOf(shared).gen === 'gen-two' && keyOf(shared) === 'same-key', mode + ' record preserved');
  }
}

async function scenarioClearEpochPreventsStaleRestore() {
  const shared = makeStorage({});
  shared.setItem(KEY, recordJson('old-key', 'gen-old', 100));
  shared.__lockState = makeLockState();
  shared.__lockState.reject(true);
  const tab = boot(null, shared);
  await flush();
  assert(tab.registry.unlock.hidden === false, 'rejected startup lock leaves locked page with nonempty storage');
  tab.rejectLocks(false);
  tab.registry.remember.checked = true;
  tab.registry.key.value = 'stale-pending-key';
  tab.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const req = tab.pending[tab.pending.length - 1];
  assert(!req.done, 'Remember unlock pending');
  // Another tab clears nonempty storage; response finishes BEFORE clear event is delivered.
  shared.clear();
  respond(req, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(shared.getItem(KEY) === null, 'commit with missing storage generation must not persist stale credential');
  assert(tab.registry.unlock.hidden === false, 'missing generation commit invalidates pending Remember tab');
  // Fresh tab boots BEFORE the clear notification is delivered: it must send
  // zero authenticated requests and must not restore any stale record.
  const fresh = boot(null, shared);
  await flush();
  assert(fresh.registry.unlock.hidden === false && fresh.pending.length === 0, 'fresh tab before clear notification must stay locked with zero requests');
  assert(!JSON.stringify(shared.map).includes('stale-pending-key'), 'fresh tab must not see or re-persist stale key');
  for (const fn of (tab.winListeners.storage || [])) fn({ key: null, oldValue: null, newValue: null, storageArea: shared });
  await flush();
  assert(tab.registry.unlock.hidden === false, 'delayed clear notification keeps stale tab locked');
  assert(shared.getItem(KEY) === null, 'stale credential record remains absent');
  assert(!JSON.stringify(shared.map).includes('stale-pending-key'), 'stale key absent from shared storage');
  // Genuine Remember unlock started AFTER the clear generation exists survives,
  // including when a queued old clear notification arrives before commit.
  const shared2 = makeStorage({});
  const tab2 = boot(null, shared2);
  await flush();
  shared2.clear();
  for (const fn of (tab2.winListeners.storage || [])) fn({ key: null, oldValue: null, newValue: null, storageArea: shared2 });
  await flush();
  assert(shared2.getItem(GENKEY) !== null, 'clear event establishes new storage generation marker');
  tab2.registry.remember.checked = true;
  tab2.registry.key.value = 'after-clear-key';
  tab2.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const req2 = tab2.pending[tab2.pending.length - 1];
  // Delayed duplicate old clear notification while post-clear unlock is pending:
  // generation already advanced to the unlock's captured generation, so it must not cancel.
  shared2.__lockState.reject(false);
  tab2.pauseLocks();
  respond(req2, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  for (const fn of (tab2.winListeners.storage || [])) fn({ key: null, oldValue: null, newValue: null, storageArea: shared2 });
  await flush();
  tab2.resumeLocks();
  await flush();
  assert(tab2.registry.unlock.hidden === true && keyOf(shared2) === 'after-clear-key', 'post-clear unlock survives queued old clear notification');
  const rec = recOf(shared2);
  assert(rec && rec.storageGeneration && rec.storageGeneration === tab2.localStorage.getItem(GENKEY)?.match(/\"id\":\"([^\"]+)\"/)?.[1], 'post-clear record bound to current storage generation');
  // Fresh tab restores the genuine post-clear credential.
  const fresh2 = boot(null, shared2);
  await flush();
  assert(fresh2.registry.unlock.hidden === true && keyOf(shared2) === 'after-clear-key', 'fresh page restores genuine post-clear unlock');
  // sessionStorage clear must not affect remembered credential.
  const shared3 = makeStorage({});
  shared3.setItem(KEY, recordJson('same-key', 'gen-session', 100));
  const tab3 = boot(null, shared3);
  await flush();
  assert(tab3.registry.unlock.hidden === true, 'sessionStorage scope test unlocked');
  for (const fn of (tab3.winListeners.storage || [])) fn({ key: null, oldValue: null, newValue: null, storageArea: tab3.sessionStorage });
  await flush();
  assert(tab3.registry.unlock.hidden === true, 'sessionStorage.clear must not lock remembered credential');
  assert(keyOf(shared3) === 'same-key', 'sessionStorage.clear must not alter stored credential');
}

async function resolveInitialDashboard(env, configData) {
  respond(env.pending.find((p) => p.url.includes('/changelog')), 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  respond(env.pending.find((p) => p.url.endsWith('/status') && !p.done), 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: null });
  respond(env.pending.find((p) => p.url.endsWith('/config') && !p.done && (!p.opts || p.opts.method !== 'POST')), 200, configData);
  await flush();
}

async function scenarioEffectiveReadOnlyLifecycle() {
  const editable = { providers: ['P1'], include_disabled: false, mode: 'missing', fields: ['display-name'], overwrite_fields: [], timeout_seconds: 20, backup_keep: 10 };
  const configNormal = { InterceptResponses: false, SyncOnStart: false, DryRunOnStart: true, IntervalMinutes: 15, Mode: 'missing', TimeoutSeconds: 20, Providers: ['P1'], BackupKeep: 10, ConfigPath: '***' };
  const shared = makeStorage({});
  shared.setItem(KEY, 'lifecycle-key');
  const env = boot(null, shared);
  await flush();
  await resolveInitialDashboard(env, { ok: true, config: configNormal, editable, providers_read_only: false });
  const cv = env.registry['config-view'];
  let viewText = textOf(cv);
  assert(viewText.includes('intercept_responses'), 'effective intercept_responses must render read-only');
  assert(viewText.includes('sync_on_start') && viewText.includes('dry_run_on_start') && viewText.includes('interval_minutes'), 'effective lifecycle settings must render read-only');
  assert(viewText.includes('false') && viewText.includes('true'), 'read-only boolean values visible');
  // Save timeout only; read-only effective fields never enter payload.
  const t = configInput(env, 'timeout_seconds');
  t.value = '21';
  fireInput(t);
  env.registry['config-save'].listeners.click[0]({});
  await flush();
  const post = env.pending.find((p) => p.url.endsWith('/config') && !p.done && p.opts && p.opts.method === 'POST');
  assert(!!post, 'timed save POST pending');
  const sent = JSON.parse(post.opts.body);
  assert(JSON.stringify(Object.keys(sent.config)) === JSON.stringify(['timeout_seconds']), 'save payload must contain only changed editable setting, got ' + Object.keys(sent.config));
  assert(!('intercept_responses' in sent.config) && !('InterceptResponses' in sent.config), 'read-only lifecycle never enters save payload');
  respond(post, 200, { ok: true, config: { ...configNormal, TimeoutSeconds: 21 }, editable: { ...editable, timeout_seconds: 21 }, providers_read_only: false });
  await flush();
  viewText = textOf(env.registry['config-view']);
  assert(viewText.includes('intercept_responses'), 'intercept_responses remains visible after save');
  // Redacted provider state still shows lifecycle read-only settings and no providers input.
  const shared2 = makeStorage({});
  shared2.setItem(KEY, 'lifecycle-key2');
  const env2 = boot(null, shared2);
  await flush();
  await resolveInitialDashboard(env2, {
    ok: true,
    config: { ...configNormal, InterceptResponses: true, Providers: ['***'] },
    editable: { ...editable, providers: null },
    providers_read_only: true,
  });
  const cv2 = env2.registry['config-view'];
  const view2 = textOf(cv2);
  assert(view2.includes('intercept_responses') && view2.includes('true'), 'redacted state must still show interceptor status read-only');
  const provNode = configInput(env2, 'providers');
  assert(provNode && provNode.type !== 'text', 'redacted providers row must not be an editable input');
  const t2 = configInput(env2, 'timeout_seconds');
  t2.value = '22';
  fireInput(t2);
  env2.registry['config-save'].listeners.click[0]({});
  await flush();
  const post2 = env2.pending.find((p) => p.url.endsWith('/config') && !p.done && p.opts && p.opts.method === 'POST');
  assert(!!post2, 'redacted save pending');
  const sent2 = JSON.parse(post2.opts.body);
  assert(JSON.stringify(Object.keys(sent2.config)) === JSON.stringify(['timeout_seconds']), 'redacted state timeout-only save excludes providers and read-only fields');
  respond(post2, 200, { ok: true, config: { ...configNormal, InterceptResponses: true, Providers: ['***'], TimeoutSeconds: 22 }, editable: { ...editable, providers: null, timeout_seconds: 22 }, providers_read_only: true });
  await flush();
  assert(textOf(env2.registry['config-view']).includes('intercept_responses'), 'intercept_responses visible after redacted save');
}

async function scenarioSessionOnlyDefaultUnlock() {
  // Default Remember unchecked with working Web Locks: successful history opens
  // dashboard, starts status/config requests, leaves localStorage unchanged.
  const shared = makeStorage({});
  const env = boot(null, shared);
  await flush();
  assert(env.registry.remember.checked === false, 'Remember is unchecked by default');
  const before = JSON.stringify(shared.map);
  env.registry.key.value = 'default-session-key';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const hist = env.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!hist, 'session-only history request pending');
  respond(hist, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(env.registry.unlock.hidden === true && env.registry.controls.hidden === false, 'default unchecked unlock must open dashboard');
  assert(env.pending.some((p) => p.url.endsWith('/status') && !p.done), 'dashboard status request must start after unlock');
  assert(env.pending.some((p) => p.url.endsWith('/config') && !p.done), 'dashboard config request must start after unlock');
  assert(JSON.stringify(shared.map) === before && shared.getItem(KEY) === null, 'session-only unlock must leave localStorage unchanged');
  // Existing saved record preserved byte-for-byte too.
  const shared2 = makeStorage({});
  const original = recordJson('saved-key', 'gen-saved', 100);
  shared2.setItem(KEY, original);
  shared2.__lockState = makeLockState();
  shared2.__lockState.reject(true);
  const env2 = boot(null, shared2);
  await flush();
  assert(env2.registry.unlock.hidden === false, 'startup lock rejection locks page with saved record');
  env2.rejectLocks(false);
  env2.registry.remember.checked = false;
  env2.registry.key.value = 'saved-key';
  env2.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const hist2 = env2.pending.find((p) => p.url.includes('/changelog') && !p.done);
  respond(hist2, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(env2.registry.unlock.hidden === true, 'session-only unlock opens even with existing saved record');
  assert(shared2.getItem(KEY) === original, 'session-only unlock must not rewrite or delete saved record');
}

async function scenarioInterleavedClearDuringRememberCommit() {
  const shared = makeStorage({});
  const env = boot(null, shared);
  await flush();
  env.registry.remember.checked = true;
  env.registry.key.value = 'interleaved-stale-key';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const hist = env.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!hist, 'Remember history pending');
  const origSet = shared.setItem;
  let fired = false;
  shared.setItem = function (k, v) {
    if (String(k) === KEY && !fired) {
      fired = true;
      this.clear(); // browser clear interleaves AFTER epoch validation, BEFORE credential write
    }
    return origSet.call(this, k, v);
  };
  respond(hist, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(fired, 'interleaved clear must run during record write');
  assert(env.registry.unlock.hidden === false && env.registry.controls.hidden === true, 'invalidated commit must not publish authenticated session');
  assert(shared.getItem(KEY) === null, 'stale key written after interleaved clear must be removed');
  assert(!JSON.stringify(shared.map).includes('interleaved-stale-key'), 'stale key must not remain anywhere in storage');
  assert(env.pending.filter((p) => !p.done && (p.url.endsWith('/status') || p.url.endsWith('/config'))).length === 0, 'invalidated commit must send no authenticated follow-up requests');
}

async function scenarioForgetRequiresAcquiredLock() {
  for (const mode of ['unavailable', 'throw', 'reject']) {
    const shared = makeStorage({});
    const original = recordJson('same-key', 'gen-saved', 100);
    shared.setItem(KEY, original);
    shared.setItem(KEY + '.meta', 'saved-meta-bytes');
    const tab = boot(null, shared);
    await flush();
    assert(tab.registry.unlock.hidden === true, mode + ' restored for forget test');
    if (mode === 'unavailable') {
      tab.navigator.locks = null;
    } else if (mode === 'throw') {
      tab.navigator.locks.request = () => { throw new Error('sync throw'); };
    } else {
      shared.__lockState.reject(true);
    }
    tab.registry.forget.listeners.click[0]({});
    await flush();
    assert(tab.registry.unlock.hidden === false && tab.registry.controls.hidden === true, mode + ' Forget must lock local UI immediately');
    assert(shared.getItem(KEY) === original, mode + ' Forget without acquired lock must not delete shared record');
    assert(shared.getItem(KEY + '.meta') === 'saved-meta-bytes', mode + ' Forget without acquired lock must not delete metadata');
    assert(textOf(tab.registry.status).toLowerCase().includes('could not clear') || textOf(tab.registry.status).includes('无法清除'), mode + ' Forget must report shared cleanup unconfirmed');
    const dump = JSON.stringify(shared.map);
    assert(!dump.includes('"removedGen":"gen-saved"'), mode + ' Forget without acquired lock must not write revocation marker');
  }
}

async function scenarioRememberReplacementRecordPreserved() {
  const shared = makeStorage({});
  const env = boot(null, shared);
  await flush();
  env.registry.remember.checked = true;
  env.registry.key.value = 'replacement-test-key';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const hist = env.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!hist, 'Remember history pending');
  const origSet = shared.setItem;
  let replaced = false;
  shared.setItem = function (k, v) {
    if (String(k) === KEY && !replaced && String(v).includes('replacement-test-key')) {
      replaced = true;
      const ret = origSet.call(this, k, v);
      // Another tab commits a newer replacement record right after our write.
      origSet.call(this, KEY, recordJson('replacement-test-key', 'gen-newer-replacement', 500));
      return ret;
    }
    return origSet.call(this, k, v);
  };
  respond(hist, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(replaced, 'replacement interleave executed');
  assert(env.registry.unlock.hidden === false && env.registry.controls.hidden === true, 'mismatched commit must not publish session');
  const rec = recOf(shared);
  assert(rec && rec.gen === 'gen-newer-replacement' && rec.key === 'replacement-test-key', 'newer same-key/different-generation replacement record must be preserved');
  assert(env.pending.filter((p) => !p.done && (p.url.endsWith('/status') || p.url.endsWith('/config'))).length === 0, 'mismatched commit sends no authenticated follow-ups');
}

async function scenarioClearDuringLegacyMigration() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'legacy-migration-key');
  shared.setItem(KEY + '.meta', 'legacy-meta');
  shared.__lockState = makeLockState();
  shared.__lockState.pause();
  const env = boot(null, shared);
  await flush();
  let cleared = false;
  const origSet = shared.setItem;
  shared.setItem = function (k, v) {
    if (String(k) === KEY && !cleared && String(v).startsWith('{')) {
      cleared = true;
      this.clear(); // browser clear between epoch read and migration write
    }
    return origSet.call(this, k, v);
  };
  env.resumeLocks();
  await flush();
  assert(cleared, 'clear interleaved during migration write');
  assert(env.registry.unlock.hidden === false && env.pending.length === 0, 'cleared migration must not install session or send requests');
  assert(shared.getItem(KEY) === null, 'stale migrated credential removed');
  assert(!JSON.stringify(shared.map).includes('legacy-migration-key'), 'legacy key absent after failed migration');
  const fresh = boot(null, shared);
  await flush();
  assert(fresh.registry.unlock.hidden === false && fresh.pending.length === 0, 'fresh page sends no authenticated requests after cleared migration');
  assert(!JSON.stringify(shared.map).includes('legacy-migration-key'), 'fresh page does not restore stale migrated key');
}

async function scenarioRememberFailedWritePreservesExisting() {
  const shared = makeStorage({});
  const original = recordJson('saved-key', 'gen-original', 100);
  shared.setItem(KEY, original);
  shared.__lockState = makeLockState();
  shared.__lockState.reject(true);
  const env = boot(null, shared);
  await flush();
  assert(env.registry.unlock.hidden === false, 'locked startup with existing record for failed-write test');
  env.rejectLocks(false);
  env.registry.remember.checked = true;
  env.registry.key.value = 'saved-key';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const hist = env.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!hist, 'history request pending');
  const origSet = shared.setItem;
  let failed = false;
  shared.setItem = function (k, v) {
    if (String(k) === KEY && String(v).includes('"key":"saved-key"')) {
      failed = true;
      throw new Error('quota exceeded');
    }
    return origSet.call(this, k, v);
  };
  respond(hist, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(failed, 'setItem failure interleaved');
  assert(shared.getItem(KEY) === original, 'failed write must preserve existing valid record bytes');
  assert(env.registry.remember.checked === false, 'failed Remember must be unchecked');
}

async function scenarioQueuedRememberBeforeClear() {
  const shared = makeStorage({});
  shared.setItem(KEY, recordJson('old-key', 'gen-old', 100));
  shared.__lockState = makeLockState();
  shared.__lockState.reject(true);
  const tab = boot(null, shared);
  await flush();
  assert(tab.registry.unlock.hidden === false, 'locked startup for queued Remember test');
  tab.rejectLocks(false);
  shared.__lockState.pause();
  tab.registry.remember.checked = true;
  tab.registry.key.value = 'queued-stale-key';
  tab.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  assert(tab.pending.length === 0, 'Remember waits for origin lock before auth');
  // Clear storage while acquisition lock is held; clear notification delayed.
  shared.clear();
  tab.resumeLocks();
  await flush();
  assert(tab.registry.unlock.hidden === false && tab.registry.controls.hidden === true, 'attempt that observed existing generation must not adopt replacement after it disappears');
  assert(tab.pending.length === 0, 'invalidated queued attempt sends no auth request');
  assert(shared.getItem(KEY) === null && !JSON.stringify(shared.map).includes('queued-stale-key'), 'no stale key persisted');
  const fresh = boot(null, shared);
  await flush();
  assert(fresh.registry.unlock.hidden === false && fresh.pending.length === 0, 'fresh tab cannot restore or send requests');
  for (const fn of (tab.winListeners.storage || [])) fn({ key: null, oldValue: null, newValue: null, storageArea: shared });
  await flush();
  assert(tab.registry.unlock.hidden === false && shared.getItem(KEY) === null, 'delayed clear leaves existing tab locked and storage empty');
}

async function scenarioLockResolutionHeldThenClear() {
  // Remember acquisition callback validates but promise resolution is held;
  // clear storage during that window.
  const shared = makeStorage({});
  shared.setItem(KEY, recordJson('old-key', 'gen-old', 100));
  shared.__lockState = makeLockState();
  shared.__lockState.reject(true);
  const tab = boot(null, shared);
  await flush();
  tab.rejectLocks(false);
  tab.holdLockResolutions(true);
  tab.registry.remember.checked = true;
  tab.registry.key.value = 'held-remember-key';
  tab.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  assert(tab.pending.length === 0, 'auth not started while lock resolution held');
  shared.clear();
  tab.releaseLockResolutions();
  await flush();
  assert(tab.registry.unlock.hidden === false && tab.registry.controls.hidden === true, 'Remember must remain locked after held-callback clear');
  assert(tab.pending.length === 0, 'Remember must send zero auth requests after held-callback clear');
  assert(shared.getItem(KEY) === null && !JSON.stringify(shared.map).includes('held-remember-key'), 'no stale Remember key');
  const fresh = boot(null, shared);
  await flush();
  assert(fresh.registry.unlock.hidden === false && fresh.pending.length === 0, 'fresh tab before notification locked zero requests');
  // Restore callback validates and resolves held; clear before await resumes.
  const shared2 = makeStorage({});
  shared2.setItem(KEY, recordJson('restore-key', 'gen-restore', 100));
  shared2.__lockState = makeLockState();
  shared2.__lockState.holdAfter(true);
  const env2 = boot(null, shared2);
  await flush();
  shared2.clear();
  env2.releaseLockResolutions();
  await flush();
  assert(env2.registry.unlock.hidden === false && env2.pending.length === 0, 'restore must remain locked and send zero requests after held-callback clear');
  assert(shared2.getItem(KEY) === null, 'restore clear leaves no credential');
  const fresh2 = boot(null, shared2);
  await flush();
  assert(fresh2.registry.unlock.hidden === false && fresh2.pending.length === 0, 'fresh tab after held restore clear sends zero requests');
}

async function scenarioMemoryFallbackAfterClearRejectedAndFailedWrite() {
  // Commit lock rejected after storage clear.
  const shared = makeStorage({});
  const env = boot(null, shared);
  await flush();
  env.registry.remember.checked = true;
  env.registry.key.value = 'reject-after-clear-key';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const hist = env.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!hist, 'history pending');
  shared.clear();
  env.rejectLocks(true);
  respond(hist, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(env.registry.unlock.hidden === false && env.registry.controls.hidden === true, 'rejected commit lock after clear must not open session');
  assert(env.pending.filter((p) => !p.done && (p.url.endsWith('/status') || p.url.endsWith('/config'))).length === 0, 'no authenticated follow-ups after rejected commit lock');
  assert(shared.getItem(KEY) === null, 'no key persisted');
  // Failed credential write after clear.
  const shared2 = makeStorage({});
  const env2 = boot(null, shared2);
  await flush();
  env2.registry.remember.checked = true;
  env2.registry.key.value = 'failwrite-after-clear-key';
  env2.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const hist2 = env2.pending.find((p) => p.url.includes('/changelog') && !p.done);
  const origSet = shared2.setItem;
  let fired = false;
  shared2.setItem = function (k, v) {
    if (String(k) === KEY && !fired) {
      fired = true;
      this.clear();
      throw new Error('write failed after clear');
    }
    return origSet.call(this, k, v);
  };
  respond(hist2, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(fired, 'failed write hook ran');
  assert(env2.registry.unlock.hidden === false && env2.registry.controls.hidden === true, 'failed write after clear must not open session');
  assert(env2.pending.filter((p) => !p.done && (p.url.endsWith('/status') || p.url.endsWith('/config'))).length === 0, 'no authenticated follow-ups after failed write');
  assert(shared2.getItem(KEY) === null && !JSON.stringify(shared2.map).includes('failwrite-after-clear-key'), 'no key after failed write');
}

async function scenarioLegacyMigrationWriteFailsPreservesRecord() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'legacy-fail-key');
  shared.setItem(KEY + '.meta', 'legacy-fail-meta');
  shared.__lockState = makeLockState();
  shared.__lockState.pause();
  const env = boot(null, shared);
  await flush();
  const origSet = shared.setItem;
  let failed = false;
  shared.setItem = function (k, v) {
    if (String(k) === KEY && String(v).startsWith('{')) {
      failed = true;
      throw new Error('migration write failed');
    }
    return origSet.call(this, k, v);
  };
  env.resumeLocks();
  await flush();
  assert(failed, 'migration write attempted and failed');
  assert(env.registry.unlock.hidden === false && env.pending.length === 0, 'failed migration keeps locked with zero requests');
  assert(shared.getItem(KEY) === 'legacy-fail-key', 'original legacy credential bytes preserved');
  assert(shared.getItem(KEY + '.meta') === 'legacy-fail-meta', 'original legacy metadata preserved');
}

async function scenarioHeldCommitResolutionPersistedAndMemory() {
  // Persisted Remember commit resolution held; clear before promise resumes.
  const shared = makeStorage({});
  const env = boot(null, shared);
  await flush();
  env.registry.remember.checked = true;
  env.registry.key.value = 'held-commit-persisted';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const hist = env.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!hist, 'persisted history pending');
  shared.__lockState.holdAfter(true);
  respond(hist, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  shared.clear();
  shared.__lockState.releaseHeld();
  await flush();
  assert(env.registry.unlock.hidden === false && env.registry.controls.hidden === true, 'held persisted commit clear must not publish session');
  assert(env.pending.filter((p) => !p.done && (p.url.endsWith('/status') || p.url.endsWith('/config'))).length === 0, 'no followups after held persisted commit clear');
  assert(shared.getItem(KEY) === null && !JSON.stringify(shared.map).includes('held-commit-persisted'), 'no key after held persisted commit clear');
  // Memory-only commit resolution held with existing generation; clear before resume.
  const shared2 = makeStorage({});
  shared2.setItem(KEY, recordJson('old-key', 'gen-old', 100));
  shared2.__lockState = makeLockState();
  shared2.__lockState.reject(true);
  const env2 = boot(null, shared2);
  await flush();
  env2.rejectLocks(false);
  env2.registry.remember.checked = false;
  env2.registry.key.value = 'held-commit-memory';
  env2.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const hist2 = env2.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!hist2, 'memory history pending');
  shared2.__lockState.holdAfter(true);
  respond(hist2, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  shared2.clear();
  shared2.__lockState.releaseHeld();
  await flush();
  assert(env2.registry.unlock.hidden === false && env2.registry.controls.hidden === true, 'held memory-only commit clear must not publish session');
  assert(env2.pending.filter((p) => !p.done && (p.url.endsWith('/status') || p.url.endsWith('/config'))).length === 0, 'no followups after held memory commit clear');
  assert(shared2.getItem(KEY) === null, 'cleared storage remains empty');
}

async function scenarioObservedGenerationRejectsStaleAttempt() {
  for (const mode of ['unavailable', 'reject']) {
    const shared = makeStorage({});
    shared.setItem(KEY, recordJson('old-key', 'gen-old', 100));
    shared.__lockState = makeLockState();
    shared.__lockState.reject(true);
    const tab = boot(null, shared);
    await flush();
    tab.rejectLocks(false);
    if (mode === 'unavailable') tab.navigator.locks = null;
    else shared.__lockState.reject(true);
    tab.registry.remember.checked = true;
    tab.registry.key.value = 'observed-stale-' + mode;
    tab.registry.unlock.listeners.submit[0]({ preventDefault() {} });
    await flush();
    const hist = tab.pending.find((p) => p.url.includes('/changelog') && !p.done);
    assert(!!hist, mode + ' history starts after failed/unavailable acquisition');
    shared.clear();
    respond(hist, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
    await flush();
    assert(tab.registry.unlock.hidden === false && tab.registry.controls.hidden === true, mode + ' stale observed generation must not open session');
    assert(tab.pending.filter((p) => !p.done && (p.url.endsWith('/status') || p.url.endsWith('/config'))).length === 0, mode + ' sends no authenticated followups');
    assert(shared.getItem(KEY) === null && !JSON.stringify(shared.map).includes('observed-stale-' + mode), mode + ' leaves no stale key');
  }
}

async function scenarioRestorePostAwaitCleanupReplacement() {
  const shared = makeStorage({});
  shared.setItem(KEY, recordJson('same-key', 'gen-restore', 100));
  shared.__lockState = makeLockState();
  shared.__lockState.holdAfter(true);
  const tab = boot(null, shared);
  await flush();
  // Change generation while resolution held so post-await check sees mismatch
  // with our old record still present, queues cleanup under lock.
  shared.setItem(GENKEY, JSON.stringify({ id: 'gen-fresh-after-clear' }));
  tab.pauseLocks();
  tab.releaseLockResolutions();
  await flush();
  assert(tab.registry.unlock.hidden === false, 'restore locked on post-await mismatch');
  assert(shared.getItem(KEY) !== null, 'post-await mismatch must be read-only until lock reacquired');
  // Cooperating tab commits replacement before queued cleanup runs.
  const replacement = recordJsonGen('same-key', 'gen-replacement-after', 400, 'gen-fresh-after-clear');
  shared.setItem(KEY, replacement);
  tab.resumeLocks();
  await flush();
  assert(shared.getItem(KEY) === replacement, 'queued cleanup must preserve replacement committed before lock');
  assert(tab.registry.unlock.hidden === false && tab.pending.length === 0, 'restore stays locked zero requests');
}

async function scenarioLegacyNoGenerationMigratesUnderLock() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'legacy-no-generation-key');
  shared.setItem(KEY + '.meta', 'legacy-no-generation-meta');
  const env = boot(null, shared, null, { seedGeneration: false });
  await flush();
  const token = JSON.parse(shared.getItem(GENKEY)).id;
  const rec = recOf(shared);
  assert(!!token, 'legacy migration creates storage generation under acquired lock');
  assert(rec && rec.key === 'legacy-no-generation-key' && rec.gen && rec.storageGeneration === token, 'legacy raw key migrated to atomic generation-bound record');
  assert(shared.getItem(KEY + '.meta') === null, 'obsolete legacy metadata removed after successful migration');
  assert(env.registry.unlock.hidden === true && env.registry.controls.hidden === false, 'migrated legacy key restores dashboard session');
  const hist = env.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!hist, 'migrated legacy session dispatches authenticated history');
  respond(hist, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const status = env.pending.find((p) => p.url.endsWith('/status') && !p.done);
  if (status) respond(status, 200, { ok: true, version: '0.1.0', started_at: '2026-01-01T00:00:00Z', config: {}, last_run: null });
  const cfg = env.pending.find((p) => p.url.endsWith('/config') && !p.done && (!p.opts || p.opts.method !== 'POST'));
  if (cfg) respond(cfg, 200, { ok: true, config: {}, editable: { providers: ['A'], timeout_seconds: 20 } });
  await flush();
  // Next reload sees the generation-bound JSON record and restores cleanly.
  const second = boot(null, shared, null, { seedGeneration: false });
  await flush();
  assert(recOf(shared).key === 'legacy-no-generation-key', 'migrated record remains');
  assert(second.registry.unlock.hidden === true, 'second boot restores migrated key');
  const hist2 = second.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!hist2, 'second boot dispatches history without replaying legacy migration');
  respond(hist2, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
}

async function scenarioLegacyNoGenerationFailedMigrationPreservesRecord() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'legacy-no-gen-fail-key');
  shared.setItem(KEY + '.meta', 'legacy-no-gen-fail-meta');
  shared.__lockState = makeLockState();
  shared.__lockState.pause();
  const env = boot(null, shared, null, { seedGeneration: false });
  await flush();
  const origSet = shared.setItem;
  let failed = false;
  shared.setItem = function (k, v) {
    if (String(k) === KEY && String(v).startsWith('{')) {
      failed = true;
      throw new Error('migration write failed');
    }
    return origSet.call(this, k, v);
  };
  env.resumeLocks();
  await flush();
  assert(failed, 'legacy migration write attempted');
  assert(env.registry.unlock.hidden === false && env.pending.length === 0, 'failed migration stays locked zero requests');
  assert(shared.getItem(KEY) === 'legacy-no-gen-fail-key', 'legacy raw key preserved byte-for-byte on migration failure');
  assert(shared.getItem(KEY + '.meta') === 'legacy-no-gen-fail-meta', 'legacy metadata preserved byte-for-byte on migration failure');
  assert(shared.getItem(GENKEY) === null, 'generation marker created only for failed migration is removed');
}

async function scenarioModernRecordWithoutGenerationPreservesBytes() {
  const shared = makeStorage({});
  const raw = recordJsonGen('modern-no-gen', 'gen-modern', 100, 'gen-token');
  shared.setItem(KEY, raw);
  shared.setItem(KEY + '.meta', 'modern-meta');
  const env = boot(null, shared, null, { seedGeneration: false });
  await flush();
  assert(env.registry.unlock.hidden === false && env.pending.length === 0, 'modern record without marker stays locked zero requests');
  assert(env.registry.remember.checked === false, 'rejected record must not preselect Remember for a replacement key');
  assert(shared.getItem(KEY) === raw, 'modern record bytes preserved when marker missing');
  assert(shared.getItem(KEY + '.meta') === 'modern-meta', 'modern metadata preserved when marker missing');
  assert(shared.getItem(GENKEY) === null, 'no generation invented for modern record without marker');
  // Manual unlock without a fresh Remember opt-in is memory-only and must not
  // overwrite the rejected persisted record.
  env.registry.remember.checked = false;
  env.registry.key.value = 'replacement-key';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const manualHist = env.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!manualHist, 'manual unlock dispatches history');
  respond(manualHist, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  assert(env.registry.unlock.hidden === true, 'memory-only manual unlock opens the dashboard');
  assert(shared.getItem(KEY) === raw, 'manual unlock without Remember does not persist the replacement key');
  assert(keyOf(shared) === 'modern-no-gen', 'rejected stored credential remains unchanged');
}

async function scenarioLegacyNoGenerationMarkerWriteFails() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'legacy-marker-fail-key');
  shared.setItem(KEY + '.meta', 'legacy-marker-fail-meta');
  const origSet = shared.setItem;
  let failed = false;
  shared.setItem = function (k, v) {
    if (String(k) === GENKEY) {
      failed = true;
      throw new Error('generation marker write failed');
    }
    return origSet.call(this, k, v);
  };
  const env = boot(null, shared, null, { seedGeneration: false });
  await flush();
  assert(failed, 'generation marker write attempted and failed');
  assert(env.registry.unlock.hidden === false && env.pending.length === 0, 'marker write failure stays locked zero authenticated requests');
  assert(shared.getItem(KEY) === 'legacy-marker-fail-key', 'raw credential preserved byte-for-byte on marker write failure');
  assert(shared.getItem(KEY + '.meta') === 'legacy-marker-fail-meta', 'legacy metadata preserved byte-for-byte on marker write failure');
  assert(shared.getItem(GENKEY) === null, 'failed marker write leaves no generation marker');
}

async function scenarioLegacyNoGenerationTombstoneCleansWithoutMarkerCreation() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'legacy-revoked-key');
  shared.setItem(KEY + '.meta', 'legacy-revoked-meta');
  shared.setItem(KEY + '.revoked', JSON.stringify({ removedGen: 'gen-revoked', at: 200 }));
  const env = boot(null, shared, null, { seedGeneration: false });
  await flush();
  assert(env.registry.unlock.hidden === false && env.pending.length === 0, 'tombstoned legacy key stays locked zero authenticated requests');
  assert(shared.getItem(KEY) === null, 'tombstone removes raw legacy credential');
  assert(shared.getItem(KEY + '.meta') === null, 'tombstone removes legacy metadata');
  assert(shared.getItem(GENKEY) === null, 'revoked legacy tombstone cleanup creates no generation marker');
  assert(shared.getItem(KEY + '.revoked') !== null, 'revocation tombstone remains for cross-tab coordination');
}

async function scenarioLegacyNoGenerationCleanupFailureAndRetry() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'legacy-cleanup-fail-key');
  shared.setItem(KEY + '.meta', 'legacy-cleanup-fail-meta');
  shared.__lockState = makeLockState();
  shared.__lockState.pause();
  const origSet = shared.setItem;
  const origRemove = shared.removeItem;
  let migrateFailed = false;
  let cleanupFailed = false;
  shared.setItem = function (k, v) {
    if (String(k) === KEY && String(v).startsWith('{')) {
      migrateFailed = true;
      throw new Error('migration record write failed');
    }
    return origSet.call(this, k, v);
  };
  shared.removeItem = function (k) {
    if (String(k) === GENKEY) {
      cleanupFailed = true;
      throw new Error('generation marker removal failed');
    }
    return origRemove.call(this, k);
  };
  const env = boot(null, shared, null, { seedGeneration: false });
  await flush();
  env.resumeLocks();
  await flush();
  assert(migrateFailed && cleanupFailed, 'migration failure and marker cleanup failure both injected');
  assert(env.registry.unlock.hidden === false && env.pending.length === 0, 'incomplete cleanup stays locked zero authenticated requests');
  assert(shared.getItem(KEY) === 'legacy-cleanup-fail-key', 'raw credential preserved when cleanup fails');
  assert(shared.getItem(KEY + '.meta') === 'legacy-cleanup-fail-meta', 'metadata preserved when cleanup fails');
  const leftoverRaw = shared.getItem(GENKEY);
  assert(leftoverRaw !== null, 'failed marker removal leaves marker as best-effort cleanup state');
  const leftoverId = JSON.parse(leftoverRaw).id;
  assert(textOf(env.registry.status).toLowerCase().includes('could not clear') || textOf(env.registry.status).includes('无法清除'), 'cleanup failure reported to user');
  // Next restore safely reuses the surviving marker with the untouched legacy key.
  shared.setItem = origSet;
  shared.removeItem = origRemove;
  shared.__lockState = makeLockState();
  const retry = boot(null, shared, null, { seedGeneration: false });
  await flush();
  const rec = recOf(shared);
  assert(rec && rec.key === 'legacy-cleanup-fail-key' && rec.storageGeneration === leftoverId, 'retry migrates legacy key using existing surviving marker');
  assert(shared.getItem(KEY + '.meta') === null, 'retry removes legacy metadata after successful migration');
  assert(retry.registry.unlock.hidden === true, 'retry unlocks with migrated legacy credential');
  const hist = retry.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!hist, 'retry dispatches authenticated history');
  respond(hist, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
}

async function scenarioLegacyNoGenerationRevokedMarkerWriteFails() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'legacy-revoked-marker-fail-key');
  shared.setItem(KEY + '.meta', 'legacy-revoked-marker-fail-meta');
  shared.setItem(KEY + '.revoked', JSON.stringify({ removedGen: 'gen-revoked-fail', at: 200 }));
  const origSet = shared.setItem;
  let markerWriteFailed = false;
  shared.setItem = function (k, v) {
    if (String(k) === GENKEY) {
      markerWriteFailed = true;
      throw new Error('generation marker write failed');
    }
    return origSet.call(this, k, v);
  };
  const env = boot(null, shared, null, { seedGeneration: false });
  await flush();
  assert(!markerWriteFailed, 'revoked legacy migration cleans up before attempting any marker creation');
  assert(env.registry.unlock.hidden === false && env.pending.length === 0, 'revoked legacy marker-write failure stays locked zero authenticated requests');
  assert(shared.getItem(KEY) === null, 'revoked legacy raw credential removed even when marker write would fail');
  assert(shared.getItem(KEY + '.meta') === null, 'revoked legacy metadata removed even when marker write would fail');
  assert(shared.getItem(GENKEY) === null, 'revoked legacy path creates no marker');
  assert(shared.getItem(KEY + '.revoked') !== null, 'revocation tombstone remains');
}

async function scenarioModernTombstoneMissingOrMismatchedMarkerPreserves() {
  for (const mode of ['missing', 'mismatched']) {
    const shared = makeStorage({});
    const raw = recordJsonGen('modern-tombstone-key', 'gen-modern', 100, 'gen-stale-binding');
    shared.setItem(KEY, raw);
    shared.setItem(KEY + '.meta', 'modern-tombstone-meta');
    shared.setItem(KEY + '.revoked', JSON.stringify({ removedGen: 'gen-modern', at: 200 }));
    if (mode === 'mismatched') {
      shared.setItem(GENKEY, JSON.stringify({ id: 'gen-current-marker' }));
    }
    const env = boot(null, shared, null, { seedGeneration: false });
    await flush();
    assert(env.registry.unlock.hidden === false && env.pending.length === 0, mode + ' modern tombstone marker failure stays locked zero authenticated requests');
    assert(shared.getItem(KEY) === raw, mode + ' modern credential preserved byte-for-byte when binding cannot be validated');
    assert(shared.getItem(KEY + '.meta') === 'modern-tombstone-meta', mode + ' modern metadata preserved byte-for-byte when binding cannot be validated');
    if (mode === 'mismatched') {
      assert(shared.getItem(GENKEY) === JSON.stringify({ id: 'gen-current-marker' }), 'existing mismatched generation marker left untouched');
    } else {
      assert(shared.getItem(GENKEY) === null, 'no generation marker invented for modern record');
    }
    assert(shared.getItem(KEY + '.revoked') !== null, 'tombstone remains with preserved modern record');
  }
}

async function scenarioLegacyNoGenerationMigrationFailureThenRememberUnlock() {
  const shared = makeStorage({});
  shared.setItem(KEY, 'legacy-recover-key');
  shared.setItem(KEY + '.meta', 'legacy-recover-meta');
  shared.__lockState = makeLockState();
  shared.__lockState.pause();
  const env = boot(null, shared, null, { seedGeneration: false });
  await flush();
  const origSet = shared.setItem;
  let failed = false;
  shared.setItem = function (k, v) {
    if (String(k) === KEY && String(v).startsWith('{')) {
      failed = true;
      throw new Error('migration write failed');
    }
    return origSet.call(this, k, v);
  };
  env.resumeLocks();
  await flush();
  assert(failed, 'same-tab migration failure injected');
  assert(env.registry.unlock.hidden === false && env.pending.length === 0, 'failed migration stays locked zero requests');
  assert(shared.getItem(GENKEY) === null, 'failed migration removes created marker');
  shared.setItem = origSet;
  // Same tab explicit Remember unlock after rollback must create a fresh marker
  // and persist a record correctly bound to it (no stale cached generation).
  env.registry.remember.checked = true;
  env.registry.key.value = 'legacy-recover-key';
  env.registry.unlock.listeners.submit[0]({ preventDefault() {} });
  await flush();
  const hist = env.pending.find((p) => p.url.includes('/changelog') && !p.done);
  assert(!!hist, 'same-tab explicit Remember unlock dispatches history');
  respond(hist, 200, { runs: [], page: 1, total_pages: 1, total_runs: 0 });
  await flush();
  const token = JSON.parse(shared.getItem(GENKEY)).id;
  const rec = recOf(shared);
  assert(rec && rec.key === 'legacy-recover-key' && rec.gen && rec.storageGeneration === token, 'same-tab Remember after rollback writes record bound to fresh marker');
  assert(env.registry.unlock.hidden === true && env.registry.controls.hidden === false, 'same-tab Remember after rollback unlocks dashboard');
}

(async () => {
  const html = fs.readFileSync(path.join(__dirname, '..', 'web', 'changelog.html'), 'utf8');
  const rememberTag = (html.match(/<input id="remember"[^>]*>/) || [''])[0];
  assert(rememberTag.length > 0 && !/\bchecked\b/.test(rememberTag), 'served Remember checkbox must be initially unchecked');
  assert(html.indexOf('id="history-section"') > -1 && html.indexOf('id="history-section"') < html.indexOf('id="config"'), 'Sync history must appear above Effective configuration');
  await scenarioForgetThenDelayedSuccess();
  await scenario401ThenLateDashboardAndLanguage();
  await scenarioOld401DoesNotLockNewSession();
  await scenarioTwoTabsForgetAndInFlightRefresh();
  await scenarioLegacySessionKeyCleared();
  await scenarioPendingUnlockCrossTabInvalidation();
  await scenarioOld401DoesNotDeleteNewerSharedKey();
  await scenarioActionReportAuthoritativeAndMalformed();
  await scenarioConfigEditing();
  await scenarioConfigSaveAcrossForgetAndDrafts();
  await scenarioDelayedRevocationHonored();
  await scenarioDelayedRevocationNewerCredentialPreserved();
  await scenarioDelayedRevocationStaleRestoration();
  await scenarioForgetStorageCleanliness();
  await scenarioForgetSessionOnlyInvalidatesPendingUnlock();
  await scenarioForgetQueuedEventsPendingUnlock();
  await scenarioDelayedMarkerDoesNotEraseNewerGeneration();
  await scenarioForgetTombstoneWriteFullyFailsTwoTabs();
  await scenarioStartupTombstoneInvalidatesSaved();
  await scenarioSerializedCommitRespectsFakeLock();
  await scenarioFallbackTombstoneBlocksPendingUnlock();
  await scenarioDelayed401IdenticalKeyNewerGeneration();
  await scenarioDraftRefreshServerWins();
  await scenarioForgetHeldAndRejectedLockZeroRequests();
  await scenarioFailedRememberWriteThen401AndFreshPage();
  await scenarioNoLocksFailClosedNoPersistence();
  await scenarioOverlappingDashboardStaleRejected();
  await scenarioStartupRequiresLockForRestoreAndMigration();
  await scenarioDelayed401CleanupQueuedBehindNewerCommit();
  await scenarioStorageEventGenerationAware();
  await scenarioExplicitUnlockParsedRecordAndNewerGeneration();
  await scenarioRecordCommitWithMetaCleanupFailure();
  await scenarioRestoreSupersededByRevocationAndUnlock();
  await scenarioMemoryOnlyUnlockKeepsSharedRecord();
  await scenarioReplacementAndBrowserClearEvents();
  await scenarioConfigSaveBlocksActions();
  await scenarioConfigSaveAuthFailuresPreserveCredential();
  await scenarioOlderMarkerDuringExplicitUnlock();
  await scenarioNoLockAuthFailurePreservesLegacyRecord();
  await scenarioOlderTombstoneDoesNotMaskNewerRemoval();
  await scenarioRejectedLockLocalInvalidation();
  await scenarioPostSyncRefreshSupersedesHistory();
  await scenarioClearDuringPendingRemember();
  await scenarioMarkerLocalLockNoSharedDeletion();
  await scenarioClearEpochPreventsStaleRestore();
  await scenarioEffectiveReadOnlyLifecycle();
  await scenarioSessionOnlyDefaultUnlock();
  await scenarioInterleavedClearDuringRememberCommit();
  await scenarioForgetRequiresAcquiredLock();
  await scenarioRememberReplacementRecordPreserved();
  await scenarioClearDuringLegacyMigration();
  await scenarioRememberFailedWritePreservesExisting();
  await scenarioQueuedRememberBeforeClear();
  await scenarioLockResolutionHeldThenClear();
  await scenarioMemoryFallbackAfterClearRejectedAndFailedWrite();
  await scenarioLegacyMigrationWriteFailsPreservesRecord();
  await scenarioHeldCommitResolutionPersistedAndMemory();
  await scenarioObservedGenerationRejectsStaleAttempt();
  await scenarioRestorePostAwaitCleanupReplacement();
  await scenarioLegacyNoGenerationMigratesUnderLock();
  await scenarioLegacyNoGenerationFailedMigrationPreservesRecord();
  await scenarioModernRecordWithoutGenerationPreservesBytes();
  await scenarioLegacyNoGenerationMarkerWriteFails();
  await scenarioLegacyNoGenerationTombstoneCleansWithoutMarkerCreation();
  await scenarioLegacyNoGenerationCleanupFailureAndRetry();
  await scenarioLegacyNoGenerationRevokedMarkerWriteFails();
  await scenarioModernTombstoneMissingOrMismatchedMarkerPreserves();
  await scenarioLegacyNoGenerationMigrationFailureThenRememberUnlock();
  console.log('DASHBOARD_AUTH_GENERATION_OK');
})().catch((err) => { console.error(err); process.exit(1); });
