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
const historyURL = '../../../management/model-transparency/changelog';
const sessionKey = 'model-transparency.management-key';
const cpaLanguageKey = 'cli-proxy-language';
const refreshInterval = 30_000;
const messages = {
  'zh-CN': {
    documentTitle: 'Model Transparency · 模型元数据同步',
    managementKey: 'CPA 管理密钥',
    viewHistory: '查看日志',
    refresh: '刷新日志',
    pagerLabel: '变更日志分页',
    newer: '较新',
    older: '较旧',
    historyLabel: '模型元数据变更记录',
    prompt: '输入管理密钥以查看模型元数据同步历史。',
    loading: '正在加载变更日志…',
    authError: '无法通过 CPA 管理认证，请检查管理密钥和管理访问权限。',
    loadError: '加载变更日志失败，请重试。',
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
  },
  en: {
    documentTitle: 'Model Transparency · Model metadata sync',
    managementKey: 'CPA management key',
    viewHistory: 'View history',
    refresh: 'Refresh history',
    pagerLabel: 'Change history pagination',
    newer: 'Newer',
    older: 'Older',
    historyLabel: 'Model metadata change history',
    prompt: 'Enter the CPA management key to view model metadata sync history.',
    loading: 'Loading change history…',
    authError: 'CPA management authentication failed. Check the management key and access settings.',
    loadError: 'Could not load change history. Try again.',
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
  },
};
let language = 'en';
let dateFormat = new Intl.DateTimeFormat('en-US', { dateStyle: 'medium', timeStyle: 'medium', hour12: false });
let managementKey = '';
let displayedHistory = '';
let lastHistory = null;
let currentPage = 1;
let totalPages = 0;
let totalRuns = 0;
let loading = false;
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
}
function setStatus(kind, vars = {}) {
  statusKind = kind;
  statusVars = vars;
  renderStatus();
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
}
function syncLanguage() {
  const next = detectLanguage();
  if (next !== language) applyLanguage(next);
}
function rememberKey(key) {
  managementKey = key;
  try {
    if (key) {
      sessionStorage.setItem(sessionKey, key);
    } else {
      sessionStorage.removeItem(sessionKey);
    }
  } catch {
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
  if (!lastHistory) {
    displayedHistory = '';
    historyView.replaceChildren();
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
  newerPage.disabled = busy || currentPage <= 1;
  olderPage.disabled = busy || currentPage >= totalPages;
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
async function loadHistory(key, background = false, page = currentPage) {
  if (!key || loading) return;
  setBusy(true);
  if (!background) setStatus('loading');
  try {
    const response = await fetch(`${historyURL}?page=${encodeURIComponent(page)}`, {
      headers: { 'X-Management-Key': key },
      cache: 'no-store',
      credentials: 'omit',
      redirect: 'error',
    });
    if (response.status === 401 || response.status === 403) {
      rememberKey('');
      input.value = '';
      resetPager();
      unlock.hidden = false;
      refresh.hidden = true;
      pager.hidden = true;
      setStatus('authError');
      input.focus();
      return;
    }
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const data = await response.json();
    if (!Array.isArray(data.runs)) throw new Error('invalid history response');
    currentPage = Number.isInteger(data.page) && data.page > 0 ? data.page : 1;
    totalPages = Number.isInteger(data.total_pages) && data.total_pages > 0 ? data.total_pages : 0;
    totalRuns = Number.isInteger(data.total_runs) && data.total_runs > 0 ? data.total_runs : 0;
    lastHistory = data.runs;
    renderHistory();
    rememberKey(key);
    input.value = '';
    unlock.hidden = true;
    refresh.hidden = false;
    updatePager();
    if (!totalRuns) {
      setStatus('empty');
    } else if (totalPages > 1) {
      setStatus('pageSummary', { page: currentPage, total: totalPages, runs: totalRuns });
    } else {
      setStatus('recentSummary', { runs: totalRuns });
    }
  } catch {
    setStatus('loadError');
  } finally {
    setBusy(false);
  }
}
unlock.addEventListener('submit', (event) => {
  event.preventDefault();
  void loadHistory(input.value.trim(), false, 1);
});
refresh.addEventListener('click', () => void loadHistory(managementKey));
newerPage.addEventListener('click', () => {
  if (currentPage > 1) void loadHistory(managementKey, false, currentPage - 1);
});
olderPage.addEventListener('click', () => {
  if (currentPage < totalPages) void loadHistory(managementKey, false, currentPage + 1);
});
function refreshVisibleHistory() {
  syncLanguage();
  if (!document.hidden) void loadHistory(managementKey, true);
}
document.addEventListener('visibilitychange', refreshVisibleHistory);
window.addEventListener('storage', (event) => {
  if (event.key === cpaLanguageKey || event.key === null) syncLanguage();
});
window.addEventListener('pageshow', (event) => {
  syncLanguage();
  if (event.persisted) refreshVisibleHistory();
});
window.setInterval(refreshVisibleHistory, refreshInterval);
applyLanguage(detectLanguage());
try {
  managementKey = sessionStorage.getItem(sessionKey) || '';
} catch {
}
if (managementKey) {
  unlock.hidden = true;
  refresh.hidden = false;
  void loadHistory(managementKey);
}
