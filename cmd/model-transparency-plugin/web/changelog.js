const unlock = document.getElementById('unlock');
const input = document.getElementById('key');
const submit = unlock.querySelector('button');
const refresh = document.getElementById('refresh');
const pager = document.getElementById('pager');
const newerPage = document.getElementById('newer-page');
const olderPage = document.getElementById('older-page');
const pageStatus = document.getElementById('page-status');
const statusMessage = document.getElementById('status');
const historyView = document.getElementById('history');
const historySection = document.getElementById('history-section');
const overviewView = document.getElementById('overview');
const pluginMeta = document.getElementById('plugin-meta');
const lastRunTitle = document.getElementById('last-run-title');
const lastRunView = document.getElementById('last-run');
const statsView = document.getElementById('stats');
const actionsView = document.getElementById('actions');
const previewButton = document.getElementById('preview');
const syncButton = document.getElementById('sync-now');
const actionNote = document.getElementById('action-note');
const configSection = document.getElementById('config');
const configBody = document.getElementById('config-view');
const configSave = document.getElementById('config-save');
const configNote = document.getElementById('config-note');
const controlsView = document.getElementById('controls');
const rememberBox = document.getElementById('remember');
const forgetButton = document.getElementById('forget');
const historyURL = '../../../management/model-transparency/changelog';
const statusURL = '../../../management/model-transparency/status';
const configURL = '../../../management/model-transparency/config';
const previewURL = '../../../management/model-transparency/preview';
const syncURL = '../../../management/model-transparency/sync';
const storageKey = 'cpa.model-transparency.management-key';
const credentialMetaKey = storageKey + '.meta';
const revocationKey = storageKey + '.revoked';
const storageGenKey = storageKey + '.storage-gen';
const revocationFallbackKey = revocationKey + '.alt';
const legacySessionKey = 'model-transparency.management-key';
const cpaLanguageKey = 'cli-proxy-language';
const refreshInterval = 30_000;
const messages = {
  'zh-CN': {
    documentTitle: 'Model Transparency · 状态与历史',
    subtitle: '模型元数据同步与响应拦截器状态',
    managementKey: 'CPA 管理密钥',
    viewHistory: '打开面板',
    refresh: '刷新',
    pagerLabel: '变更日志分页',
    newer: '较新',
    older: '较旧',
    historyLabel: '模型元数据变更记录',
    prompt: '输入管理密钥以查看状态、配置和模型元数据同步历史。',
    loading: '正在加载变更日志…',
    authError: '无法通过 CPA 管理认证，请检查管理密钥和管理访问权限。',
    loadError: '加载失败，请重试。',
    empty: '暂无已写入的模型元数据变更。',
    pageSummary: '第 {{page}} / {{total}} 页 · 共 {{runs}} 次写入',
    recentSummary: '最近 {{runs}} 次写入',
    pageStatus: '第 {{page}} / {{total}} 页',
    runSummary: '{{providers}} 个供应商 · {{fields}} 处字段变更',
    detailLabel: '{{time}}的字段明细',
    provider: '供应商',
    model: '模型',
    field: '字段',
    before: '修改前',
    after: '修改后',
    overviewTitle: '当前状态',
    overviewLabel: '插件当前状态',
    lastRunTitle: '最近一次同步',
    configTitle: '生效配置',
    setting: '设置',
    value: '值',
    noLastRun: '本次会话尚未完成同步。',
    lastRunSummary: 'dry_run={{dryRun}} · written={{written}} · {{fields}} 处字段变更 · {{duration}} ms',
    backup: '备份：{{path}}',
    runError: '错误：{{error}}',
    runWarnings: '警告：{{warnings}}',
    matched: '匹配 / 配置',
    changedModels: '变更模型',
    changedFields: '变更字段',
    notes: '备注',
    preview: '预览变更',
    syncNow: '立即同步',
    confirmSync: '现在将元数据变更写入 CPA 配置？',
    previewing: '正在预览…',
    syncing: '正在同步…',
    actionFailed: '预览或同步失败。',
    actionDone: '运行完成：written={{written}}，变更={{fields}}。',
    actionPreview: '仅预览（未写入）：变更={{fields}}。',
    rememberKey: '在此设备上记住 · 仅限受信任浏览器',
    forgetKey: '忘记密钥',
    historyTitle: '同步历史',
    statsFields: '变更字段',
    statsModels: '变更模型',
    statsWritten: '已写入',
    statsDuration: '耗时 (ms)',
    yes: '是',
    no: '否',
    keyForgotten: '已忘记管理密钥。',
    clearFailed: '无法清除已保存的管理密钥，请检查浏览器存储权限。',
    saveSettings: '保存设置',
    savingSettings: '正在保存…',
    savedSettings: '设置已保存。',
    saveFailedSettings: '保存设置失败。',
  },
  en: {
    documentTitle: 'Model Transparency · Status & history',
    subtitle: 'Model metadata sync and response interceptor status',
    managementKey: 'CPA management key',
    viewHistory: 'Open dashboard',
    refresh: 'Refresh',
    pagerLabel: 'Change history pagination',
    newer: 'Newer',
    older: 'Older',
    historyLabel: 'Model metadata change history',
    prompt: 'Enter the CPA management key to view status, configuration, and model metadata sync history.',
    loading: 'Loading change history…',
    authError: 'CPA management authentication failed. Check the management key and access settings.',
    loadError: 'Could not load data. Try again.',
    empty: 'No model metadata changes have been written yet.',
    pageSummary: 'Page {{page}} of {{total}} · {{runs}} writes total',
    recentSummary: 'Last {{runs}} writes',
    pageStatus: 'Page {{page}} of {{total}}',
    runSummary: '{{providers}} providers · {{fields}} fields changed',
    detailLabel: 'Field details for {{time}}',
    provider: 'Provider',
    model: 'Model',
    field: 'Field',
    before: 'Before',
    after: 'After',
    overviewTitle: 'Current status',
    overviewLabel: 'Current plugin status',
    lastRunTitle: 'Last sync run',
    configTitle: 'Effective configuration',
    setting: 'Setting',
    value: 'Value',
    noLastRun: 'No sync run has completed in this session yet.',
    lastRunSummary: 'dry_run={{dryRun}} · written={{written}} · {{fields}} fields changed · {{duration}} ms',
    backup: 'Backup: {{path}}',
    runError: 'Error: {{error}}',
    runWarnings: 'Warnings: {{warnings}}',
    matched: 'Matched / configured',
    changedModels: 'Models changed',
    changedFields: 'Fields changed',
    notes: 'Notes',
    preview: 'Preview changes',
    syncNow: 'Sync now',
    confirmSync: 'Write model metadata changes to the CPA config now?',
    previewing: 'Previewing…',
    syncing: 'Syncing…',
    actionFailed: 'Preview or sync failed.',
    actionDone: 'Run complete: written={{written}}, changes={{fields}}.',
    actionPreview: 'Preview only (no write): changes={{fields}}.',
    rememberKey: 'Remember on this device · trusted browsers only',
    forgetKey: 'Forget key',
    historyTitle: 'Sync history',
    statsFields: 'Fields changed',
    statsModels: 'Models changed',
    statsWritten: 'Written',
    statsDuration: 'Duration (ms)',
    yes: 'Yes',
    no: 'No',
    keyForgotten: 'Management key forgotten.',
    clearFailed: 'Could not clear the stored management key. Check browser storage permissions.',
    saveSettings: 'Save settings',
    savingSettings: 'Saving…',
    savedSettings: 'Settings saved.',
    saveFailedSettings: 'Could not save settings.',
  },
};
let language = 'en';
let dateFormat = new Intl.DateTimeFormat('en-US', { dateStyle: 'medium', timeStyle: 'medium', hour12: false });
let managementKey = '';
let pendingUnlock = false;
let pendingUnlockStartedAt = 0;
let activeCredentialGen = '';
let activeUnlockStartedAt = 0;
let lastRevocationAt = 0;
let credentialGenSeq = 0;
let storageGeneration = '';
let pendingStorageGeneration = '';
let pendingObservedGeneration = '';
let pendingGenerationInvalidated = false;
let credentialPersistenceBlocked = false;
let activeCredentialPersisted = false;
let dashboardSeq = 0;
let historySeq = 0;
let reportSeq = 0;
let authGeneration = 0;
let displayedHistory = '';
let lastHistory = null;
let lastStatusData = null;
let lastConfigData = null;
let currentPage = 1;
let totalPages = 0;
let totalRuns = 0;
let loading = false;
let actionBusy = false;
let statusKind = 'prompt';
let statusVars = {};
function format(template, vars = {}) {
  return template.replace(/\{\{(\w+)\}\}/g, (_, key) => (
    Object.prototype.hasOwnProperty.call(vars, key) ? String(vars[key]) : ''
  ));
}
function t(key, vars = {}) {
  const table = messages[language] || messages.en;
  return format(table[key] ?? messages.en[key] ?? key, vars);
}
function cpaLanguage() {
  try {
    const raw = localStorage.getItem(cpaLanguageKey);
    if (!raw) return null;
    let value = raw;
    try {
      const parsed = JSON.parse(raw);
      value = parsed?.state?.language ?? parsed?.language ?? parsed;
    } catch {
    }
    if (typeof value !== 'string') return null;
    const normalized = value.trim().toLowerCase();
    if (!normalized) return null;
    return normalized.startsWith('zh') ? 'zh-CN' : 'en';
  } catch {
    return null;
  }
}
function detectLanguage() {
  const cpa = cpaLanguage();
  if (cpa) return cpa;
  const browser = (navigator.languages?.[0] || navigator.language || 'en').toLowerCase();
  return browser.startsWith('zh') ? 'zh-CN' : 'en';
}
function renderStatus() {
  statusMessage.textContent = t(statusKind, statusVars);
  if (statusMessage.classList.contains('title-status')) {
    const kindClass = (statusKind === 'authError' || statusKind === 'loadError' || statusKind === 'actionFailed')
      ? ' error'
      : (statusKind === 'actionDone' || statusKind === 'actionPreview' || statusKind === 'keyForgotten') ? ' ok' : '';
    statusMessage.className = 'title-status show' + kindClass;
  }
}
function setStatus(kind, vars = {}) {
  statusKind = kind;
  statusVars = vars;
  renderStatus();
}
function readRevocationMarker() {
  let best = null;
  for (const k of [revocationKey, revocationFallbackKey]) {
    try {
      const raw = localStorage.getItem(k);
      if (raw) {
        const marker = JSON.parse(raw);
        if (marker && typeof marker.at === 'number' && (!best || marker.at > best.at)) best = marker;
      }
    } catch {
    }
  }
  return best;
}
function withCredentialLock(fn) {
  try {
    if (typeof navigator !== 'undefined' && navigator.locks && typeof navigator.locks.request === 'function') {
      return navigator.locks.request('model-transparency-credential', fn);
    }
  } catch {
  }
  // Fail-closed persistence policy when cross-tab locking is unavailable:
  // run cleanup in-tab but block shared credential persistence writes.
  return new Promise((resolve, reject) => {
    credentialPersistenceBlocked = true;
    try {
      const result = fn();
      Promise.resolve(result).then(
        (value) => { credentialPersistenceBlocked = false; resolve(value); },
        (err) => { credentialPersistenceBlocked = false; reject(err); },
      );
    } catch (err) {
      credentialPersistenceBlocked = false;
      reject(err);
    }
  });
}
function parseCredentialRecord(raw) {
  if (!raw) return null;
  if (raw[0] === '{') {
    try {
      const obj = JSON.parse(raw);
      if (obj && typeof obj.key === 'string') {
        return {
          key: obj.key,
          gen: typeof obj.gen === 'string' ? obj.gen : '',
          unlockStartedAt: typeof obj.unlockStartedAt === 'number' ? obj.unlockStartedAt : 0,
          writtenAt: typeof obj.writtenAt === 'number' ? obj.writtenAt : 0,
          storageGeneration: typeof obj.storageGeneration === 'string' ? obj.storageGeneration : '',
          legacy: false,
        };
      }
    } catch {
    }
  }
  // Legacy raw-key value (explicit migration path at startup/read).
  return { key: raw, gen: '', unlockStartedAt: 0, writtenAt: 0, legacy: true };
}
function newStorageGeneration() {
  return `sg-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}
function readStorageGeneration() {
  try {
    const raw = localStorage.getItem(storageGenKey);
    if (!raw) return '';
    const obj = JSON.parse(raw);
    return obj && typeof obj.id === 'string' ? obj.id : '';
  } catch {
  }
  return '';
}
function writeStorageGeneration(id) {
  if (!id) return false;
  try {
    localStorage.setItem(storageGenKey, JSON.stringify({ id }));
    return true;
  } catch {
  }
  return false;
}
function ensureStorageGeneration() {
  if (typeof navigator === 'undefined' || !navigator.locks || typeof navigator.locks.request !== 'function') return '';
  let id = readStorageGeneration();
  if (!id) {
    id = newStorageGeneration();
    if (writeStorageGeneration(id)) {
      storageGeneration = id;
      return id;
    }
  }
  storageGeneration = id;
  return id;
}
// Every credential/epoch/revocation mutation requires an actually acquired
// origin lock; never use a fallback that mutates shared state. An attempt that
// observed an existing generation can never create/adopt a replacement if that
// generation disappeared while waiting for the lock.
async function ensureStorageGenerationLockedForAttempt(observedGeneration) {
  if (typeof navigator === 'undefined' || !navigator.locks || typeof navigator.locks.request !== 'function') {
    return { id: '', invalidated: false };
  }
  try {
    return await navigator.locks.request('model-transparency-credential', () => {
      if (credentialPersistenceBlocked) return { id: '', invalidated: false };
      const current = readStorageGeneration();
      if (observedGeneration) {
        if (!current || current !== observedGeneration) return { id: '', invalidated: true };
        storageGeneration = current;
        return { id: current, invalidated: false };
      }
      let id = current;
      if (!id) {
        id = newStorageGeneration();
        if (!writeStorageGeneration(id)) return { id: '', invalidated: false };
      }
      storageGeneration = id;
      return { id, invalidated: false };
    });
  } catch {
    return { id: '', invalidated: false };
  }
}
function capturedGenerationValid() {
  const current = readStorageGeneration();
  if (pendingObservedGeneration && (!current || current !== pendingObservedGeneration)) return false;
  if (pendingStorageGeneration && (!current || current !== pendingStorageGeneration)) return false;
  return true;
}
function rollbackExactRecordUnderLock(key, gen) {
  if (!key || !gen) return;
  if (typeof navigator === 'undefined' || !navigator.locks || typeof navigator.locks.request !== 'function') return;
  try {
    void navigator.locks.request('model-transparency-credential', () => {
      if (credentialPersistenceBlocked) return;
      const cur = readStoredCredential();
      if (cur && cur.key === key && cur.gen === gen) removeStoredCredential();
    }).catch(() => {
    });
  } catch {
  }
}
function readStoredCredential() {
  try {
    return parseCredentialRecord(localStorage.getItem(storageKey));
  } catch {
  }
  return null;
}
function removeStoredCredential() {
  let ok = true;
  try {
    localStorage.removeItem(storageKey);
  } catch {
    ok = false;
  }
  try {
    localStorage.removeItem(credentialMetaKey);
  } catch {
    ok = false;
  }
  return ok;
}
function ownsStoredGeneration(requestKey, requestGen) {
  try {
    const rec = readStoredCredential();
    if (!rec || rec.key !== requestKey) return false;
    if (rec.gen) return !!requestGen && rec.gen === requestGen;
    return !requestGen; // legacy raw key without generation record
  } catch {
  }
  return false;
}
function ownsPersistedSession(requestKey, requestGen) {
  return !!requestKey && !!requestGen && !!managementKey &&
    requestGen === activeCredentialGen && activeCredentialPersisted;
}
async function clearStoredCredentialIfOwned(requestKey, requestGen, owned) {
  // Shared deletion requires a session that actually owns a persisted
  // generation AND a successfully acquired origin lock (never no-lock fallback).
  if (!owned) return;
  if (typeof navigator === 'undefined' || !navigator.locks || typeof navigator.locks.request !== 'function') return;
  try {
    await withCredentialLock(() => {
      if (credentialPersistenceBlocked) return;
      if (ownsStoredGeneration(requestKey, requestGen)) removeStoredCredential();
    });
  } catch {
  }
}
function deleteStoredCredentialIfRevoked(marker) {
  const rec = readStoredCredential();
  if (!rec) {
    removeStoredCredential();
    return;
  }
  if (marker && marker.removedGen && rec.gen === marker.removedGen) {
    removeStoredCredential();
    return;
  }
  if (marker && typeof marker.at === 'number' && rec.unlockStartedAt > marker.at) {
    return; // newer explicit unlock generation after this revocation: preserve it
  }
  removeStoredCredential();
}
function cleanupRevokedCredential(marker) {
  // Marker-driven shared deletion requires a successfully acquired origin
  // lock; local invalidation in handleRevocationMarker runs independently and
  // synchronously, so a held/rejected/unavailable lock never deletes storage.
  if (typeof navigator === 'undefined' || !navigator.locks || typeof navigator.locks.request !== 'function') return;
  try {
    void navigator.locks.request('model-transparency-credential', () => {
      if (credentialPersistenceBlocked) return;
      const latest = readRevocationMarker() || marker;
      deleteStoredCredentialIfRevoked(latest);
    }).catch(() => {
    });
  } catch {
  }
}
function handleRevocationMarker(marker) {
  if (!marker || typeof marker.at !== 'number') return;
  if (marker.at > lastRevocationAt) lastRevocationAt = marker.at;
  const pendingStale = pendingUnlock && pendingUnlockStartedAt <= marker.at;
  const activeStale = !!managementKey && (activeUnlockStartedAt === 0 || activeUnlockStartedAt <= marker.at);
  cleanupRevokedCredential(marker);
  if (pendingStale) {
    pendingUnlock = false;
    pendingUnlockStartedAt = 0;
    lockUI(false);
    return;
  }
  if (activeStale) {
    lockUI(false);
    return;
  }
  if (!managementKey && !pendingUnlock) {
    // Invalidate any queued startup restore transition only when no explicit
    // unlock is in flight (an older marker must not cancel a newer unlock).
    authGeneration++;
  }
}
function applyLanguage(next) {
  language = next === 'zh-CN' ? 'zh-CN' : 'en';
  document.documentElement.lang = language;
  document.title = t('documentTitle');
  dateFormat = new Intl.DateTimeFormat(language === 'zh-CN' ? 'zh-CN' : 'en-US', {
    dateStyle: 'medium',
    timeStyle: 'medium',
    hour12: false,
  });
  for (const node of document.querySelectorAll('[data-i18n]')) {
    node.textContent = t(node.dataset.i18n);
  }
  for (const node of document.querySelectorAll('[data-i18n-aria-label]')) {
    node.setAttribute('aria-label', t(node.dataset.i18nAriaLabel));
  }
  renderStatus();
  updatePager();
  renderHistory(true);
  if (lastStatusData) renderOverview(lastStatusData);
  if (lastConfigData) renderConfig(lastConfigData);
}
function syncLanguage() {
  const next = detectLanguage();
  if (next !== language) applyLanguage(next);
}
function detectTheme() {
  try {
    for (const key of ['cli-proxy-theme', 'cli-proxy-ui-theme', 'cpa-theme', 'theme']) {
      const raw = localStorage.getItem(key);
      if (!raw) continue;
      let value = raw;
      try {
        const parsed = JSON.parse(raw);
        value = parsed?.state?.theme ?? parsed?.theme ?? parsed;
      } catch {
      }
      if (typeof value === 'string') {
        const normalized = value.toLowerCase();
        if (normalized.includes('light')) return 'light';
        if (normalized.includes('dark')) return 'dark';
      }
    }
  } catch {
  }
  if (window.matchMedia) {
    return window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
  }
  return 'dark';
}
function applyTheme() {
  document.documentElement.setAttribute('data-theme', detectTheme());
}
function newCredentialGen() {
  credentialGenSeq += 1;
  return `${Date.now().toString(36)}-${credentialGenSeq.toString(36)}-${Math.random().toString(36).slice(2, 8)}`;
}
function rememberKey(key, persist = true) {
  managementKey = key;
  if (persist) {
    if (key && rememberBox.checked && !credentialPersistenceBlocked) {
      const startedAt = Math.max(pendingUnlockStartedAt || Date.now(), lastRevocationAt + 1);
      const record = {
        key,
        gen: newCredentialGen(),
        unlockStartedAt: startedAt,
        writtenAt: Date.now(),
        storageGeneration: pendingStorageGeneration,
      };
      let written = false;
      try {
        // Key, generation and start time are ONE atomic record write; this is
        // the sole commit point for persisted state.
        localStorage.setItem(storageKey, JSON.stringify(record));
        written = true;
      } catch {
      }
      if (written) {
        // Obsolete metadata cleanup is separate and non-fatal.
        try {
          localStorage.removeItem(credentialMetaKey);
        } catch {
        }
        activeCredentialGen = record.gen;
        activeUnlockStartedAt = record.unlockStartedAt;
        activeCredentialPersisted = true;
      } else {
        // Persistence failed: do NOT claim remembered state, and preserve any
        // existing stored record that survived the failed write.
        rememberBox.checked = false;
        activeCredentialGen = newCredentialGen();
        activeUnlockStartedAt = startedAt;
        activeCredentialPersisted = false;
      }
    } else {
      if (key && rememberBox.checked && credentialPersistenceBlocked) {
        // Cross-tab lock unavailable: fail-closed = memory-only; never read,
        // migrate, or delete the existing shared record.
        rememberBox.checked = false;
      }
      activeCredentialGen = key ? newCredentialGen() : '';
      activeUnlockStartedAt = key ? Math.max(pendingUnlockStartedAt || Date.now(), lastRevocationAt + 1) : 0;
      activeCredentialPersisted = false;
      // Session-only/in-memory modes never delete shared credentials.
    }
  }
  updateControls();
}
function openMemoryOnlySession(key) {
  managementKey = key;
  rememberBox.checked = false;
  activeCredentialGen = newCredentialGen();
  activeUnlockStartedAt = Math.max(pendingUnlockStartedAt || Date.now(), lastRevocationAt + 1);
  activeCredentialPersisted = false;
  updateControls();
}
function clearLegacySessionKey() {
  try {
    sessionStorage.removeItem(legacySessionKey);
  } catch {
  }
}
function updateControls() {
  const unlocked = !!managementKey;
  unlock.hidden = unlocked;
  controlsView.hidden = !unlocked;
  overviewView.hidden = overviewView.hidden || !unlocked;
  configSection.hidden = configSection.hidden || !unlocked;
  if (!unlocked) {
    pager.hidden = true;
    historySection.hidden = true;
    overviewView.hidden = true;
    configSection.hidden = true;
  }
}
function element(tag, text) {
  const node = document.createElement(tag);
  node.textContent = text;
  return node;
}
function fieldValue(value) {
  return value == null ? '—' : JSON.stringify(value);
}
function formatTime(value) {
  if (!value) return '—';
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? String(value) : dateFormat.format(date);
}
function runDetails(run, index) {
  const details = document.createElement('details');
  details.open = index === 0;
  const summary = document.createElement('summary');
  const time = element('time', dateFormat.format(new Date(run.written_at)));
  time.dateTime = run.written_at;
  summary.append(time, element('span', t('runSummary', {
    providers: run.providers.length,
    fields: run.changed_fields,
  })));
  details.append(summary);
  const tableWrap = document.createElement('div');
  tableWrap.className = 'table-wrap';
  tableWrap.tabIndex = 0;
  tableWrap.setAttribute('role', 'region');
  tableWrap.setAttribute('aria-label', t('detailLabel', { time: time.textContent }));
  const table = document.createElement('table');
  const header = table.createTHead().insertRow();
  for (const label of [t('provider'), t('model'), t('field'), t('before'), t('after')]) {
    const cell = element('th', label);
    cell.scope = 'col';
    header.append(cell);
  }
  const body = table.createTBody();
  for (const provider of run.providers) {
    for (const model of provider.changes) {
      for (const change of model.fields) {
        const row = body.insertRow();
        row.insertCell().textContent = provider.name;
        const modelCell = row.insertCell();
        modelCell.append(element('code', model.name));
        if (model.alias && model.alias !== model.name) {
          modelCell.append(element('small', model.alias));
        }
        row.insertCell().append(element('code', change.field));
        row.insertCell().append(element('code', fieldValue(change.before)));
        row.insertCell().append(element('code', fieldValue(change.after)));
      }
    }
  }
  tableWrap.append(table);
  details.append(tableWrap);
  return details;
}
function renderHistory(force = false) {
  if (!lastHistory || lastHistory.length === 0) {
    displayedHistory = '';
    historyView.replaceChildren();
    if (lastHistory) {
      const empty = element('div', t('empty'));
      empty.className = 'empty';
      historyView.append(empty);
    }
    return;
  }
  const serialized = JSON.stringify([currentPage, totalPages, totalRuns, lastHistory]);
  if (!force && displayedHistory === serialized) return;
  historyView.replaceChildren(...lastHistory.map(runDetails));
  displayedHistory = serialized;
}
function updatePager() {
  pager.hidden = totalPages <= 1;
  pageStatus.textContent = totalPages ? t('pageStatus', { page: currentPage, total: totalPages }) : '';
}
function setBusy(busy) {
  loading = busy;
  submit.disabled = refresh.disabled = busy;
  if (previewButton) previewButton.disabled = busy || actionBusy;
  if (syncButton) syncButton.disabled = busy || actionBusy;
  newerPage.disabled = busy || currentPage <= 1;
  olderPage.disabled = busy || currentPage >= totalPages;
  updateConfigButtons();
}
function resetPager() {
  currentPage = 1;
  totalPages = 0;
  totalRuns = 0;
  lastHistory = null;
  displayedHistory = '';
  renderHistory();
  updatePager();
}
function lockUI(clearStorage = false) {
  authGeneration++;
  loading = false;
  actionBusy = false;
  configBusy = false;
  pendingUnlock = false;
  editableDraft = {};
  editableBase = {};
  configSeq++;
  lastStatusData = null;
  lastConfigData = null;
  rememberBox.checked = false;
  activeCredentialPersisted = false;
  rememberKey('', false);
  clearLegacySessionKey();
  input.value = '';
  resetPager();
  unlock.hidden = false;
  controlsView.hidden = true;
  pager.hidden = true;
  overviewView.hidden = true;
  configSection.hidden = true;
  historySection.hidden = true;
  statsView.hidden = true;
  statsView.replaceChildren();
  configBody.replaceChildren();
  pluginMeta.textContent = '';
  actionsView.hidden = true;
  lastRunView.replaceChildren();
  actionNote.hidden = true;
  if (configNote) configNote.hidden = true;
  setBusy(false);
  if (clearStorage && typeof navigator !== 'undefined' && navigator.locks && typeof navigator.locks.request === 'function') {
    try {
      void navigator.locks.request('model-transparency-credential', () => {
        if (!credentialPersistenceBlocked) removeStoredCredential();
      }).catch(() => {
      });
    } catch {
    }
  }
  setStatus('authError');
  input.focus();
}
async function forgetKeyUI() {
  authGeneration++;
  loading = false;
  actionBusy = false;
  configBusy = false;
  pendingUnlock = false;
  editableDraft = {};
  editableBase = {};
  configSeq++;
  lastStatusData = null;
  lastConfigData = null;
  const removedGen = activeCredentialGen;
  const removedAt = Math.max(Date.now(), lastRevocationAt + 1);
  lastRevocationAt = removedAt;
  activeCredentialGen = '';
  activeUnlockStartedAt = 0;
  activeCredentialPersisted = false;
  rememberBox.checked = false;
  managementKey = '';
  clearLegacySessionKey();
  // Clear in-memory key, protected DOM and authenticated controls SYNCHRONOUSLY
  // before awaiting cross-tab storage cleanup.
  resetPager();
  unlock.hidden = false;
  controlsView.hidden = true;
  pager.hidden = true;
  overviewView.hidden = true;
  configSection.hidden = true;
  historySection.hidden = true;
  statsView.hidden = true;
  statsView.replaceChildren();
  configBody.replaceChildren();
  pluginMeta.textContent = '';
  actionsView.hidden = true;
  lastRunView.replaceChildren();
  actionNote.hidden = true;
  if (configNote) configNote.hidden = true;
  setBusy(false);
  input.focus();
  const gen = authGeneration;
  let outcome = { clearFailed: true, markerFailed: true };
  if (typeof navigator !== 'undefined' && navigator.locks && typeof navigator.locks.request === 'function') {
    try {
      outcome = await navigator.locks.request('model-transparency-credential', () => {
        if (credentialPersistenceBlocked) return { clearFailed: true, markerFailed: true };
        const clearFailed = !removeStoredCredential();
        let markerFailed = false;
        const marker = JSON.stringify({ removedGen, at: removedAt });
        let markerWritten = false;
        try {
          localStorage.setItem(revocationKey, marker);
          markerWritten = true;
        } catch {
        }
        if (!markerWritten) {
          try {
            localStorage.setItem(revocationFallbackKey, marker);
            markerWritten = true;
          } catch {
          }
        }
        if (!markerWritten) markerFailed = true;
        return { clearFailed, markerFailed };
      });
    } catch {
      outcome = { clearFailed: true, markerFailed: true };
    }
  }
  if (gen !== authGeneration) return;
  setStatus((outcome.clearFailed || outcome.markerFailed) ? 'clearFailed' : 'keyForgotten');
}
function renderLastRun(run) {
  lastRunTitle.hidden = false;
  lastRunView.replaceChildren();
  statsView.replaceChildren();
  if (!run) {
    statsView.hidden = true;
    lastRunView.append(element('p', t('noLastRun')));
    return;
  }
  statsView.hidden = false;
  const modelsChanged = (run.providers || []).reduce((sum, p) => sum + (p.changed_models || 0), 0);
  for (const [label, value] of [
    [t('statsFields'), String(run.changed_fields ?? 0)],
    [t('statsModels'), String(modelsChanged)],
    [t('statsWritten'), run.written ? t('yes') : t('no')],
    [t('statsDuration'), String(run.duration_ms ?? 0)],
  ]) {
    const tile = document.createElement('div');
    tile.className = 'stat';
    const labelNode = element('div', label);
    labelNode.className = 'label';
    const valueNode = element('div', value);
    valueNode.className = 'value';
    tile.append(labelNode, valueNode);
    statsView.append(tile);
  }
  const summary = document.createElement('p');
  summary.textContent = t('lastRunSummary', {
    dryRun: String(!!run.dry_run),
    written: String(!!run.written),
    fields: run.changed_fields ?? 0,
    duration: run.duration_ms ?? 0,
  });
  lastRunView.append(summary);
  if (run.backup) lastRunView.append(element('p', t('backup', { path: run.backup })));
  if (run.error) {
    const err = element('p', t('runError', { error: run.error }));
    err.className = 'warn';
    lastRunView.append(err);
  }
  if (Array.isArray(run.warnings) && run.warnings.length) {
    lastRunView.append(element('p', t('runWarnings', { warnings: run.warnings.join('; ') })));
  }
  if (Array.isArray(run.providers) && run.providers.length) {
    const wrap = document.createElement('div');
    wrap.className = 'table-wrap';
    const table = document.createElement('table');
    table.className = 'report-table';
    const header = table.createTHead().insertRow();
    for (const label of [t('provider'), t('matched'), t('changedModels'), t('changedFields'), t('notes')]) {
      const cell = element('th', label);
      cell.scope = 'col';
      header.append(cell);
    }
    const body = table.createTBody();
    for (const provider of run.providers) {
      const row = body.insertRow();
      row.insertCell().textContent = provider.name || '—';
      row.insertCell().textContent = `${provider.matched ?? 0}/${provider.configured_models ?? provider.matched ?? 0}`;
      row.insertCell().textContent = String(provider.changed_models ?? 0);
      row.insertCell().textContent = String(provider.changed_fields ?? 0);
      const notes = [provider.skipped, provider.upstream_error].filter(Boolean).join(' — ');
      row.insertCell().textContent = notes || '—';
    }
    wrap.append(table);
    lastRunView.append(wrap);
  }
}
function renderOverview(data) {
  lastStatusData = data;
  overviewView.hidden = false;
  overviewMetaText(data);
  actionsView.hidden = false;
  renderLastRun(data?.last_run || null);
}
function overviewMetaText(data) {
  pluginMeta.textContent = data
    ? `v${data.version || '?'} · ${formatTime(data.started_at)}`
    : '';
}
let editableControls = [];
let editableBase = {};
let editableDraft = {};
let configBusy = false;
let configSeq = 0;
function renderConfig(data) {
  lastConfigData = data;
  configSection.hidden = false;
  configBody.replaceChildren();
  editableControls = [];
  const providersReadOnly = data?.providers_read_only === true;
  const editable = data?.editable && typeof data.editable === 'object' ? data.editable : null;
  if (editable) {
    for (const key of Object.keys(editable).sort()) {
      const hadBase = Object.prototype.hasOwnProperty.call(editableBase, key);
      const prevBase = editableBase[key];
      const baseValue = editable[key];
      if (hadBase && JSON.stringify(prevBase) !== JSON.stringify(baseValue)) {
        // Server value changed (another operator/refresh): server wins; do not
        // silently rebase an old draft onto the new value.
        delete editableDraft[key];
      }
      const hasDraft = Object.prototype.hasOwnProperty.call(editableDraft, key);
      const value = hasDraft ? editableDraft[key] : baseValue;
      editableBase[key] = baseValue;
      const row = configBody.insertRow();
      const keyCell = document.createElement('th');
      keyCell.scope = 'row';
      keyCell.append(element('code', key));
      row.append(keyCell);
      const cell = row.insertCell();
      let control = null;
      if (key === 'providers' && providersReadOnly) {
        // Explicit read-only state: never render masked/incomplete provider
        // identities as an editable list or placeholder input.
        const shown = Array.isArray(data.config?.Providers) ? data.config.Providers.join(', ') : '';
        cell.append(element('code', shown));
      } else if (typeof baseValue === 'boolean') {
        const node = document.createElement('input');
        node.type = 'checkbox';
        node.checked = typeof value === 'boolean' ? value : !!value;
        control = { key, kind: 'bool', node };
        cell.append(node);
      } else if (key === 'mode') {
        const node = document.createElement('select');
        for (const option of ['missing', 'always']) {
          const opt = document.createElement('option');
          opt.value = option;
          opt.textContent = option;
          node.append(opt);
        }
        node.value = value === 'always' ? 'always' : 'missing';
        control = { key, kind: 'mode', node };
        cell.append(node);
      } else if (typeof baseValue === 'number') {
        const node = document.createElement('input');
        node.type = 'number';
        node.value = String(value);
        control = { key, kind: 'int', node };
        cell.append(node);
      } else if (Array.isArray(baseValue)) {
        const node = document.createElement('input');
        node.type = 'text';
        node.value = Array.isArray(value) ? encodeList(value) : String(value ?? '');
        control = { key, kind: 'list', node };
        cell.append(node);
      } else {
        cell.append(element('code', fieldValue(value)));
      }
      if (control) {
        const rememberDraft = () => {
          const current = readControlValue(control);
          if (JSON.stringify(current) === JSON.stringify(editableBase[control.key])) {
            delete editableDraft[control.key];
          } else {
            editableDraft[control.key] = current;
          }
        };
        control.node.addEventListener('input', rememberDraft);
        control.node.addEventListener('change', rememberDraft);
        editableControls.push(control);
      }
    }
    // Effective redacted lifecycle/safety settings rendered read-only alongside
    // editable controls; they are never controls and never enter save payloads.
    const effective = data.config && typeof data.config === 'object' ? data.config : {};
    for (const effectiveKey of Object.keys(effective).sort()) {
      const snake = effectiveKey.replace(/([a-z0-9])([A-Z])/g, '$1_$2').toLowerCase();
      if (Object.prototype.hasOwnProperty.call(editableBase, snake)) continue;
      const row = configBody.insertRow();
      const keyCell = document.createElement('th');
      keyCell.scope = 'row';
      keyCell.append(element('code', snake));
      row.append(keyCell);
      row.insertCell().append(element('code', fieldValue(effective[effectiveKey])));
    }
    updateConfigButtons();
    return;
  }
  const cfg = data?.config && typeof data.config === 'object' ? data.config : {};
  for (const key of Object.keys(cfg).sort()) {
    const row = configBody.insertRow();
    const keyCell = document.createElement('th');
    keyCell.scope = 'row';
    keyCell.append(element('code', key));
    row.append(keyCell);
    row.insertCell().append(element('code', fieldValue(cfg[key])));
  }
  updateConfigButtons();
}
function encodeList(items) {
  return (items || []).map((item) => String(item).replace(/\\/g, '\\\\').replace(/,/g, '\\,')).join(', ');
}
function decodeList(text) {
  const out = [];
  let cur = '';
  const raw = String(text || '');
  for (let i = 0; i < raw.length; i++) {
    const ch = raw[i];
    if (ch === '\\' && i + 1 < raw.length) {
      cur += raw[i + 1];
      i += 1;
    } else if (ch === ',') {
      out.push(cur);
      cur = '';
    } else {
      cur += ch;
    }
  }
  out.push(cur);
  return out.map((s) => s.trim()).filter(Boolean);
}
function readControlValue(control) {
  if (control.kind === 'bool') return !!control.node.checked;
  if (control.kind === 'int') {
    const raw = String(control.node.value).trim();
    const value = Number(raw);
    if (raw === '' || !Number.isFinite(value) || !Number.isInteger(value)) return String(control.node.value);
    return value;
  }
  if (control.kind === 'mode') return String(control.node.value || 'missing');
  return decodeList(String(control.node.value || ''));
}
function collectConfigUpdates() {
  const updates = {};
  for (const control of editableControls) {
    const current = readControlValue(control);
    if (control.kind === 'int' && typeof current !== 'number') return null;
    const base = editableBase[control.key];
    if (JSON.stringify(current) !== JSON.stringify(base)) {
      updates[control.key] = current;
    }
  }
  return updates;
}
function updateConfigButtons() {
  const saveDisabled = loading || actionBusy || configBusy;
  if (configSave) configSave.disabled = saveDisabled;
  if (previewButton) previewButton.disabled = loading || actionBusy || configBusy;
  if (syncButton) syncButton.disabled = loading || actionBusy || configBusy;
  for (const control of editableControls) {
    if (control.node) control.node.disabled = saveDisabled;
  }
}
async function saveConfig() {
  if (!managementKey || configBusy || loading || actionBusy) return;
  const updates = collectConfigUpdates();
  configNote.hidden = false;
  if (!updates) {
    configNote.textContent = t('saveFailedSettings');
    return;
  }
  if (Object.keys(updates).length === 0) {
    configNote.textContent = t('savedSettings');
    return;
  }
  const gen = authGeneration;
  const requestGen = activeCredentialGen;
  configSeq++;
  configBusy = true;
  updateConfigButtons();
  configNote.textContent = t('savingSettings');
  try {
    const response = await fetch(configURL, {
      method: 'POST',
      headers: { 'X-Management-Key': managementKey, 'Content-Type': 'application/json' },
      body: JSON.stringify({ config: updates }),
      cache: 'no-store',
      credentials: 'omit',
      redirect: 'error',
    });
    if (response.status === 401 || response.status === 403) {
      if (gen === authGeneration) {
        const rk = managementKey;
        const owned = ownsPersistedSession(rk, requestGen);
        lockUI(false);
        void clearStoredCredentialIfOwned(rk, requestGen, owned);
      }
      return;
    }
    if (gen !== authGeneration) return;
    let data = null;
    let parsed = false;
    try {
      data = await response.json();
      parsed = true;
    } catch {
    }
    // Recheck generation after body parsing: Forget/lock/auth failure during
    // parsing must never let this old save redisplay protected configuration.
    if (gen !== authGeneration) return;
    if (!response.ok || !parsed || !data || typeof data !== 'object' || Array.isArray(data) || data.ok !== true || !data.editable || typeof data.editable !== 'object') {
      if (gen === authGeneration) configNote.textContent = t('saveFailedSettings');
      return;
    }
    configSeq++;
    editableDraft = {};
    lastConfigData = data;
    renderConfig(data);
    configNote.textContent = t('savedSettings');
  } catch {
    if (gen === authGeneration) configNote.textContent = t('saveFailedSettings');
  } finally {
    if (gen === authGeneration) {
      configBusy = false;
      updateConfigButtons();
    }
  }
}
function updateActionButtons() {
  if (previewButton) previewButton.disabled = loading || actionBusy;
  if (syncButton) syncButton.disabled = loading || actionBusy;
  if (refresh) refresh.disabled = loading || actionBusy;
  updateConfigButtons();
}
async function authGet(url, method = 'GET', gen = authGeneration) {
  const requestKey = managementKey;
  const requestGen = activeCredentialGen;
  const response = await fetch(url, {
    method,
    headers: { 'X-Management-Key': requestKey },
    cache: 'no-store',
    credentials: 'omit',
    redirect: 'error',
  });
  if (response.status === 401 || response.status === 403) {
    if (gen === authGeneration) {
      const owned = ownsPersistedSession(requestKey, requestGen);
      lockUI(false);
      void clearStoredCredentialIfOwned(requestKey, requestGen, owned);
    }
    return null;
  }
  return response;
}
async function loadHistory(key, background = false, page = currentPage, force = false) {
  if (!key) return;
  if (loading && !force) return;
  const seq = ++historySeq;
  const gen = authGeneration;
  const requestGen = activeCredentialGen;
  setBusy(true);
  if (!background) setStatus('loading');
  try {
    const response = await fetch(`${historyURL}?page=${encodeURIComponent(page)}`, {
      headers: { 'X-Management-Key': key },
      cache: 'no-store',
      credentials: 'omit',
      redirect: 'error',
    });
    if (gen !== authGeneration || seq !== historySeq) return;
    if (response.status === 401 || response.status === 403) {
      const owned = ownsPersistedSession(key, requestGen);
      lockUI(false);
      void clearStoredCredentialIfOwned(key, requestGen, owned);
      return;
    }
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const data = await response.json();
    if (gen !== authGeneration || seq !== historySeq) return;
    if (!Array.isArray(data.runs)) throw new Error('invalid history response');
    currentPage = Number.isInteger(data.page) && data.page > 0 ? data.page : 1;
    totalPages = Number.isInteger(data.total_pages) && data.total_pages > 0 ? data.total_pages : 0;
    totalRuns = Number.isInteger(data.total_runs) && data.total_runs > 0 ? data.total_runs : 0;
    lastHistory = data.runs;
    renderHistory();
    if (!background) {
      // Serialize revocation and credential commit across tabs: check
      // tombstone + stored key and write the new generation inside the same
      // lock critical section, then verify no newer tombstone arrived. When
      // locking is unavailable this is an in-memory-only session (no shared
      // read/migration/deletion).
      let committed = false;
      let staged = null;
      try {
        await withCredentialLock(() => {
          if (gen !== authGeneration) return;
          const markerBefore = readRevocationMarker();
          const markerAtBefore = Math.max(lastRevocationAt, markerBefore && typeof markerBefore.at === 'number' ? markerBefore.at : 0);
          if (pendingUnlock && markerAtBefore > 0 && pendingUnlockStartedAt <= markerAtBefore) {
            staged = { kind: 'reject' };
            return;
          }
          if (!capturedGenerationValid()) {
            staged = { kind: 'reject' };
            return;
          }
          if (credentialPersistenceBlocked || !rememberBox.checked || !pendingStorageGeneration) {
            staged = { kind: 'memory', key, startedAt: pendingUnlockStartedAt || Date.now() };
            return;
          }
          const currentGeneration = readStorageGeneration();
          if (!currentGeneration || !pendingStorageGeneration || currentGeneration !== pendingStorageGeneration) {
            staged = { kind: 'reject' };
            return;
          }
          const storedRec = readStoredCredential();
          if (storedRec && storedRec.key !== key) {
            staged = { kind: 'reject' };
            return;
          }
          if (storedRec && typeof storedRec.unlockStartedAt === 'number' &&
              pendingUnlock && storedRec.unlockStartedAt > pendingUnlockStartedAt) {
            staged = { kind: 'reject' };
            return;
          }
          const marker = readRevocationMarker();
          const markerAt = Math.max(lastRevocationAt, marker && typeof marker.at === 'number' ? marker.at : 0);
          if (pendingUnlock && markerAt > 0 && pendingUnlockStartedAt <= markerAt) {
            staged = { kind: 'reject' };
            return;
          }
          const startedAt = Math.max(pendingUnlockStartedAt || Date.now(), lastRevocationAt + 1);
          const record = {
            key,
            gen: newCredentialGen(),
            unlockStartedAt: startedAt,
            writtenAt: Date.now(),
            storageGeneration: pendingStorageGeneration,
          };
          let written = false;
          try {
            localStorage.setItem(storageKey, JSON.stringify(record));
            written = true;
          } catch {
          }
          if (written) {
            try {
              localStorage.removeItem(credentialMetaKey);
            } catch {
            }
            staged = { kind: 'persist', key, record };
          } else {
            staged = { kind: 'memory', key, startedAt };
          }
        });
      } catch {
        if (gen === authGeneration) {
          staged = capturedGenerationValid()
            ? { kind: 'memory', key, startedAt: pendingUnlockStartedAt || Date.now() }
            : { kind: 'reject' };
        }
      }
      if (gen !== authGeneration) return;
      if (!staged || staged.kind === 'reject') {
        if (gen === authGeneration) {
          pendingUnlock = false;
          pendingUnlockStartedAt = 0;
          lockUI(false);
        }
        return;
      }
      // Revalidate captured generation + revocation marker immediately after
      // the lock promise resolves, before publishing / starting authenticated work.
      if (!capturedGenerationValid()) {
        if (staged.kind === 'persist') rollbackExactRecordUnderLock(key, staged.record.gen);
        pendingUnlock = false;
        pendingUnlockStartedAt = 0;
        lockUI(false);
        return;
      }
      const markerAfterLock = readRevocationMarker();
      const markerAfterAt = Math.max(lastRevocationAt, markerAfterLock && typeof markerAfterLock.at === 'number' ? markerAfterLock.at : 0);
      if (pendingUnlock && markerAfterAt > 0 && pendingUnlockStartedAt <= markerAfterAt) {
        if (staged.kind === 'persist') rollbackExactRecordUnderLock(key, staged.record.gen);
        pendingUnlock = false;
        pendingUnlockStartedAt = 0;
        lockUI(false);
        return;
      }
      if (staged.kind === 'persist') {
        const saved = readStoredCredential();
        const generationNow = readStorageGeneration();
        if (!generationNow || generationNow !== staged.record.storageGeneration || !saved ||
            saved.key !== key || saved.gen !== staged.record.gen ||
            saved.storageGeneration !== generationNow) {
          if (saved && saved.key === key && saved.gen === staged.record.gen) {
            rollbackExactRecordUnderLock(key, staged.record.gen);
          }
          pendingUnlock = false;
          pendingUnlockStartedAt = 0;
          lockUI(false);
          return;
        }
        managementKey = key;
        rememberBox.checked = true;
        activeCredentialGen = staged.record.gen;
        activeUnlockStartedAt = staged.record.unlockStartedAt;
        activeCredentialPersisted = true;
        pendingUnlock = false;
        pendingUnlockStartedAt = 0;
        updateControls();
        committed = true;
      } else {
        pendingUnlock = false;
        pendingUnlockStartedAt = 0;
        openMemoryOnlySession(staged.key);
        committed = true;
      }
    } else {
      rememberKey(key, false);
    }
    input.value = '';
    unlock.hidden = true;
    controlsView.hidden = false;
    historySection.hidden = false;
    updatePager();
    if (!totalRuns) {
      setStatus('empty');
    } else if (totalPages > 1) {
      setStatus('pageSummary', { page: currentPage, total: totalPages, runs: totalRuns });
    } else {
      setStatus('recentSummary', { runs: totalRuns });
    }
  } catch {
    if (gen !== authGeneration || seq !== historySeq) return;
    setStatus('loadError');
  } finally {
    if (gen === authGeneration && seq === historySeq) setBusy(false);
  }
}
async function loadDashboard() {
  if (!managementKey) return;
  const gen = authGeneration;
  const seq = reportSeq;
  const cfgSeq = configSeq;
  const dashSeq = ++dashboardSeq;
  try {
    const [statusResponse, configResponse] = await Promise.all([
      authGet(statusURL, 'GET', gen),
      authGet(configURL, 'GET', gen),
    ]);
    if (gen !== authGeneration) return;
    if (!statusResponse || !configResponse) return;
    if (!statusResponse.ok || !configResponse.ok) throw new Error('dashboard load failed');
    const [statusData, configData] = await Promise.all([
      statusResponse.json(),
      configResponse.json(),
    ]);
    if (gen !== authGeneration) return;
    if (dashSeq !== dashboardSeq) return;
    if (seq === reportSeq) renderOverview(statusData);
    if (cfgSeq === configSeq) renderConfig(configData);
  } catch {
    if (gen !== authGeneration) return;
    if (dashSeq !== dashboardSeq) return;
    if (seq !== reportSeq) return;
    lastRunTitle.hidden = false;
    overviewView.hidden = false;
    lastRunView.replaceChildren(element('p', t('loadError')));
  }
}
async function runAction(dryRun) {
  if (!managementKey || actionBusy || loading || configBusy) return;
  if (!dryRun && !window.confirm(t('confirmSync'))) return;
  const gen = authGeneration;
  reportSeq++;
  actionBusy = true;
  updateActionButtons();
  actionNote.hidden = false;
  actionNote.textContent = dryRun ? t('previewing') : t('syncing');
  try {
    const response = await authGet(dryRun ? previewURL : syncURL, dryRun ? 'GET' : 'POST', gen);
    if (!response || gen !== authGeneration) return;
    let data = null;
    let parsed = false;
    try {
      data = await response.json();
      parsed = true;
    } catch {
    }
    if (gen !== authGeneration) return;
    if (!response.ok) {
      if (parsed && data && typeof data === 'object') renderLastRun(data);
      actionNote.textContent = t('actionFailed');
      return;
    }
    if (!parsed || !data || typeof data !== 'object' || Array.isArray(data) || data.ok !== true ||
        typeof data.dry_run !== 'boolean' || typeof data.written !== 'boolean' ||
        typeof data.changed_fields !== 'number' || !Array.isArray(data.providers)) {
      actionNote.textContent = t('actionFailed');
      return;
    }
    // Authoritative report state: accepted action result becomes the visible
    // report AND invalidates status snapshots started before or during the
    // action (reportSeq advances on acceptance, not just on start).
    reportSeq++;
    lastStatusData = {
      ...(lastStatusData || { plugin: 'model-transparency', version: '0.1.0', started_at: '' }),
      last_run: data,
    };
    renderOverview(lastStatusData);
    actionNote.textContent = dryRun
      ? t('actionPreview', { fields: data.changed_fields ?? 0 })
      : t('actionDone', { written: String(!!data.written), fields: data.changed_fields ?? 0 });
    if (!dryRun) void loadHistory(managementKey, true, 1, true);
  } catch {
    if (gen === authGeneration) actionNote.textContent = t('actionFailed');
  } finally {
    if (gen === authGeneration) {
      actionBusy = false;
      updateActionButtons();
    }
  }
}
async function beginUnlock(key) {
  authGeneration++;
  pendingUnlock = true;
  pendingStorageGeneration = '';
  pendingGenerationInvalidated = false;
  pendingUnlockStartedAt = Math.max(Date.now(), lastRevocationAt + 1);
  const gen = authGeneration;
  const observedGeneration = readStorageGeneration();
  pendingObservedGeneration = observedGeneration;
  if (rememberBox.checked) {
    const outcome = await ensureStorageGenerationLockedForAttempt(observedGeneration);
    if (gen !== authGeneration || !pendingUnlock) return;
    const currentAfter = readStorageGeneration();
    const generationLost = outcome.invalidated ||
      (observedGeneration ? (!currentAfter || currentAfter !== observedGeneration) : false) ||
      (!!outcome.id && (!currentAfter || currentAfter !== outcome.id));
    if (generationLost) {
      pendingUnlock = false;
      pendingUnlockStartedAt = 0;
      lockUI(false);
      return;
    }
    pendingStorageGeneration = outcome.id;
  }
  const currentBeforeDispatch = readStorageGeneration();
  if (observedGeneration && (!currentBeforeDispatch || currentBeforeDispatch !== observedGeneration)) {
    pendingUnlock = false;
    pendingUnlockStartedAt = 0;
    lockUI(false);
    return;
  }
  if (pendingStorageGeneration && (!currentBeforeDispatch || currentBeforeDispatch !== pendingStorageGeneration)) {
    pendingUnlock = false;
    pendingUnlockStartedAt = 0;
    lockUI(false);
    return;
  }
  void loadHistory(key, false, 1).then(() => {
    if (gen !== authGeneration) return;
    pendingUnlock = false;
    pendingUnlockStartedAt = 0;
    if (managementKey) void loadDashboard();
  });
}
unlock.addEventListener('submit', (event) => {
  event.preventDefault();
  const key = input.value.trim();
  void beginUnlock(key);
});
refresh.addEventListener('click', () => {
  void loadHistory(managementKey, true);
  void loadDashboard();
});
rememberBox.addEventListener('change', () => {
  if (!managementKey) return;
  if (typeof navigator === 'undefined' || !navigator.locks || typeof navigator.locks.request !== 'function') {
    rememberBox.checked = false;
    return;
  }
  try {
    void navigator.locks.request('model-transparency-credential', () => {
      if (!managementKey) return;
      if (rememberBox.checked) rememberKey(managementKey, true);
    }).catch(() => {
      rememberBox.checked = false;
    });
  } catch {
    rememberBox.checked = false;
  }
});
forgetButton.addEventListener('click', forgetKeyUI);
if (configSave) configSave.addEventListener('click', () => void saveConfig());
previewButton.addEventListener('click', () => void runAction(true));
syncButton.addEventListener('click', () => void runAction(false));
newerPage.addEventListener('click', () => {
  if (currentPage > 1) void loadHistory(managementKey, true, currentPage - 1);
});
olderPage.addEventListener('click', () => {
  if (currentPage < totalPages) void loadHistory(managementKey, true, currentPage + 1);
});
function refreshVisibleHistory() {
  syncLanguage();
  if (!document.hidden) {
    void loadHistory(managementKey, true);
    void loadDashboard();
  }
}
document.addEventListener('visibilitychange', refreshVisibleHistory);
window.addEventListener('storage', (event) => {
  // Ignore sessionStorage events: only localStorage carries credentials.
  if (event.storageArea && event.storageArea !== localStorage) return;
  if (event.key === cpaLanguageKey || event.key === null) syncLanguage();
  if (event.key === revocationKey || event.key === revocationFallbackKey) {
    if (event.newValue) {
      try {
        handleRevocationMarker(JSON.parse(event.newValue));
      } catch {
      }
    }
  } else if (event.key === storageKey) {
    const removed = event.newValue == null;
    if (removed) {
      const marker = readRevocationMarker();
      if (marker) handleRevocationMarker(marker);
      const oldRec = parseCredentialRecord(event.oldValue || null);
      if (oldRec) {
        // Local invalidation never waits on a Web Lock: reconcile the removed
        // generation immediately even when locking is held or rejects.
        const activeMatches = managementKey && (oldRec.gen
          ? activeCredentialGen === oldRec.gen
          : (oldRec.legacy && activeUnlockStartedAt === 0 && managementKey === oldRec.key));
        if (activeMatches) {
          lockUI(false);
        } else if (pendingUnlock && oldRec.gen && pendingUnlockStartedAt <= (oldRec.unlockStartedAt || 0)) {
          pendingUnlock = false;
          pendingUnlockStartedAt = 0;
          lockUI(false);
        }
        // Shared deletion requires an actually acquired origin lock; a held or
        // rejected lock leaves storage untouched and never deletes a newer record.
        if (typeof navigator !== 'undefined' && navigator.locks && typeof navigator.locks.request === 'function') {
          void withCredentialLock(() => {
            if (credentialPersistenceBlocked) return;
            const cur = readStoredCredential();
            const sameGen = cur && (oldRec.gen ? cur.gen === oldRec.gen : (cur.legacy && cur.key === oldRec.key));
            if (sameGen) removeStoredCredential();
          }).catch(() => {
          });
        }
      }
    } else {
      const eventRec = parseCredentialRecord(event.newValue);
      const cur = readStoredCredential();
      if (cur && eventRec && !eventRec.legacy && cur.gen === eventRec.gen && cur.key === eventRec.key) {
        // Notification matches current storage (not a stale historical event).
        if (managementKey && (cur.key !== managementKey || (cur.gen && cur.gen !== activeCredentialGen))) {
          lockUI(false);
        } else if (pendingUnlock && cur.unlockStartedAt && pendingUnlockStartedAt <= cur.unlockStartedAt) {
          pendingUnlock = false;
          pendingUnlockStartedAt = 0;
          lockUI(false);
        }
      }
    }
  } else if (event.key === null) {
    // Browser-style localStorage.clear(): single event with null key/old/new.
    // Establish/adopt a non-secret storage generation after the clear and
    // invalidate only attempts whose captured generation differs from it.
    let nextGeneration = readStorageGeneration();
    if (nextGeneration) storageGeneration = nextGeneration;
    const marker = readRevocationMarker();
    if (marker) handleRevocationMarker(marker);
    const cur = readStoredCredential();
    if (pendingUnlock && (!nextGeneration || pendingStorageGeneration !== nextGeneration)) {
      pendingUnlock = false;
      pendingUnlockStartedAt = 0;
      lockUI(false);
    } else if (!cur) {
      if (managementKey && activeCredentialPersisted) lockUI(false);
    } else {
      const curGen = typeof cur.storageGeneration === 'string' ? cur.storageGeneration : '';
      if (!nextGeneration || (curGen && curGen !== nextGeneration)) {
        lockUI(false);
        if (typeof navigator !== 'undefined' && navigator.locks && typeof navigator.locks.request === 'function') {
          void withCredentialLock(() => {
            if (credentialPersistenceBlocked) return;
            const latest = readStoredCredential();
            if (latest && latest.gen === cur.gen && latest.key === cur.key) removeStoredCredential();
          }).catch(() => {
          });
        }
      } else if (managementKey && (cur.key !== managementKey || (cur.gen && cur.gen !== activeCredentialGen))) {
        lockUI(false);
      } else if (pendingUnlock && cur.unlockStartedAt && pendingUnlockStartedAt <= cur.unlockStartedAt) {
        pendingUnlock = false;
        pendingUnlockStartedAt = 0;
        lockUI(false);
      }
    }
    if (!nextGeneration && typeof navigator !== 'undefined' && navigator.locks && typeof navigator.locks.request === 'function') {
      try {
        void navigator.locks.request('model-transparency-credential', () => {
          if (credentialPersistenceBlocked) return;
          let id = readStorageGeneration();
          if (!id) {
            id = newStorageGeneration();
            writeStorageGeneration(id);
          }
          storageGeneration = id;
        }).catch(() => {
        });
      } catch {
      }
    }
  }
  applyTheme();
});
window.addEventListener('pageshow', (event) => {
  syncLanguage();
  applyTheme();
  if (event.persisted) refreshVisibleHistory();
});
if (window.matchMedia) {
  const media = window.matchMedia('(prefers-color-scheme: light)');
  if (media && media.addEventListener) media.addEventListener('change', applyTheme);
}
window.setInterval(refreshVisibleHistory, refreshInterval);
clearLegacySessionKey();
applyTheme();
applyLanguage(detectLanguage());
function cleanupCreatedGeneration(createdGeneration) {
  if (!createdGeneration) return true;
  let removed = false;
  try {
    localStorage.removeItem(storageGenKey);
    removed = true;
  } catch {
  }
  if (!removed) {
    // Best-effort only: storage may itself be unavailable. Keep the page
    // locked and tell the user shared cleanup could not be confirmed. If a
    // marker survives beside a legacy raw key, the next restore safely reuses
    // that existing marker for migration instead of inventing another one.
    try {
      setStatus('clearFailed');
    } catch {
    }
  }
  return removed;
}
async function restoreStoredSession() {
  if (typeof navigator === 'undefined' || !navigator.locks || typeof navigator.locks.request !== 'function') {
    // Fail-closed: without a successfully acquired origin lock, never restore
    // or migrate a shared credential at startup (explicit unlock only).
    return;
  }
  const genAtStart = authGeneration;
  let restoredSession = null;
  try {
    await navigator.locks.request('model-transparency-credential', () => {
      if (genAtStart !== authGeneration) return;
      let currentGeneration = readStorageGeneration();
      const rec = readStoredCredential();
      const marker = readRevocationMarker();
      if (marker) lastRevocationAt = Math.max(lastRevocationAt, marker.at);
      const markerAt = marker && typeof marker.at === 'number' ? marker.at : 0;
      if (rec && rec.legacy && markerAt > 0) {
        // Check revocation for legacy records BEFORE creating any generation
        // marker so a revoked legacy key with a failed marker write is still
        // cleaned up without needing marker creation.
        removeStoredCredential();
        return;
      }
      let createdGeneration = false;
      if (!currentGeneration) {
        // Legacy raw key saved before storage generations existed: migrate it
        // under the acquired origin lock (lock-serialized marker + record
        // writes; the credential record itself is one atomic write). A modern
        // record without a marker, or a failed generation write, stays
        // untouched and locked.
        if (!rec || !rec.legacy) return;
        const freshGeneration = newStorageGeneration();
        if (!writeStorageGeneration(freshGeneration)) return;
        currentGeneration = freshGeneration;
        createdGeneration = true;
      }
      if (!rec) {
        cleanupCreatedGeneration(createdGeneration);
        return;
      }
      if (!rec.legacy) {
        // Validate the generation binding BEFORE applying any tombstone to a
        // modern record. A missing or mismatched binding is preserved
        // byte-for-byte and left locked rather than deleted.
        const recGen = typeof rec.storageGeneration === 'string' ? rec.storageGeneration : '';
        if (!recGen || recGen !== currentGeneration) return;
        if (markerAt > 0 && rec.unlockStartedAt <= markerAt) {
          removeStoredCredential();
          return;
        }
      }
      let session;
      if (rec.legacy) {
        const migrated = {
          key: rec.key,
          gen: newCredentialGen(),
          unlockStartedAt: Math.max(Date.now(), lastRevocationAt + 1),
          writtenAt: Date.now(),
          storageGeneration: currentGeneration,
        };
        try {
          localStorage.setItem(storageKey, JSON.stringify(migrated));
        } catch {
          // Migration write failed: preserve original raw credential/metadata
          // untouched and keep page locked (never delete what we did not write).
          // Also remove any generation marker created solely for this migration.
          cleanupCreatedGeneration(createdGeneration);
          return;
        }
        try {
          localStorage.removeItem(credentialMetaKey);
        } catch {
        }
        session = { key: migrated.key, gen: migrated.gen, start: migrated.unlockStartedAt };
      } else {
        session = { key: rec.key, gen: rec.gen, start: rec.unlockStartedAt };
      }
      // Revalidate current epoch and exact persisted record (including its
      // credential generation) before installing; roll back only OUR record.
      const generationAfter = readStorageGeneration();
      const savedAfter = readStoredCredential();
      if (!generationAfter || generationAfter !== currentGeneration || !savedAfter ||
          savedAfter.key !== session.key || savedAfter.gen !== session.gen ||
          (savedAfter.legacy ? false : savedAfter.storageGeneration !== currentGeneration)) {
        if (savedAfter && savedAfter.key === session.key && savedAfter.gen === session.gen) removeStoredCredential();
        return;
      }
      // Only cache the generation in this tab after the credential record is
      // successfully written/validated; failed migration rollback may remove a
      // marker created solely for the attempt.
      storageGeneration = currentGeneration;
      // Session installation and authenticated dispatch are deferred until
      // after the lock resolves, with storage revalidation immediately before.
      restoredSession = session;
    });
  } catch {
    return;
  }
  if (!restoredSession || genAtStart !== authGeneration) return;
  const generationBeforeDispatch = readStorageGeneration();
  const recordBeforeDispatch = readStoredCredential();
  if (!generationBeforeDispatch || generationBeforeDispatch !== storageGeneration || !recordBeforeDispatch ||
      recordBeforeDispatch.key !== restoredSession.key || recordBeforeDispatch.gen !== restoredSession.gen ||
      (recordBeforeDispatch.legacy ? false : recordBeforeDispatch.storageGeneration !== generationBeforeDispatch)) {
    if (recordBeforeDispatch && recordBeforeDispatch.key === restoredSession.key && recordBeforeDispatch.gen === restoredSession.gen) {
      rollbackExactRecordUnderLock(restoredSession.key, restoredSession.gen);
    }
    if (managementKey || unlock.hidden === true) lockUI(false);
    return;
  }
  managementKey = restoredSession.key;
  rememberBox.checked = true;
  activeCredentialGen = restoredSession.gen;
  activeUnlockStartedAt = restoredSession.start;
  activeCredentialPersisted = true;
  updateControls();
  void loadHistory(managementKey, true, 1);
  void loadDashboard();
}
updateControls();
void restoreStoredSession();
