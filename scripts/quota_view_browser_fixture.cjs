// Toolbar fixture: renders the candidate quota_view.html in Chromium and
// exercises the Refresh tile + All period option end-to-end
// (fetch stubbed in-page), checking DOM order, layout fit, and requests.
// Usage: PLAYWRIGHT_PATH=<playwright module> node scripts/quota_view_browser_fixture.cjs <quota_view.html> <outDir>
const fs = require('fs');
const path = require('path');
const { pathToFileURL } = require('url');
const crypto = require('crypto');
const sha256 = (b) => crypto.createHash('sha256').update(b).digest('hex');

const htmlPath = process.argv[2];
const outDir = process.argv[3];
if (!htmlPath || !outDir) { console.error('usage: node quota_view_browser_fixture.cjs <html> <outDir>'); process.exit(2); }
const outAbs = path.resolve(outDir);
fs.mkdirSync(outAbs, { recursive: true });
const html = fs.readFileSync(path.resolve(htmlPath), 'utf8');
const tmp = path.resolve(outAbs, 'toolbar-render.html');
fs.writeFileSync(tmp, html);
const pageUrl = pathToFileURL(tmp).href;
const htmlSha = sha256(Buffer.from(html, 'utf8'));
const fixtureSha = sha256(fs.readFileSync(__filename));
console.log('HTML_SHA256=' + htmlSha);
console.log('FIXTURE_SHA256=' + fixtureSha);
if (process.env.EXPECTED_HTML_SHA256 && process.env.EXPECTED_HTML_SHA256 !== htmlSha) {
  console.error('HTML_SHA256 mismatch: expected ' + process.env.EXPECTED_HTML_SHA256 + ' got ' + htmlSha);
  process.exit(3);
}

const FIXTURE = {
  summary: { requests: 12, failed: 1, canceled: 0, total_tokens: 3400, input_tokens: 3000, output_tokens: 400, cache_read_tokens: 1000, cache_creation_tokens: 0, success_rate: 91.7, cache_hit_rate: 33.3 },
  windows: [
    { vendor: 'Codex', window: 'weekly', used: 71, capacity: 100, reported: 4, accounts: 4, tightest_remaining: 29, cooldown_accounts: 0 },
    { vendor: 'CommandCode', window: 'monthly', used: 71.8, capacity: 100, reported: 1, accounts: 1, tightest_remaining: 28.2, cooldown_accounts: 0 },
  ],
  accounts: [{ provider: 'codex', account: 'abcd1234', requests: 12, failed: 1, canceled: 0, total_tokens: 3400, input_tokens: 3000, output_tokens: 400, cache_read_tokens: 1000, cache_creation_tokens: 0, success_rate: 91.7, cache_hit_rate: 33.3, cost: 1.5, cost_known: true, cost_defined: true }],
  models: [{ model: 'gpt-6.3-astra', provider: 'codex', requests: 12, failed: 1, canceled: 0, total_tokens: 3400, input_tokens: 3000, output_tokens: 400, cache_read_tokens: 1000, cache_creation_tokens: 0, reasoning_tokens: 0, gen_latency_ms: 8000, gen_output_tokens: 400, ttft_ms_sum: 300, ttft_rows: 1, success_rate: 91.7, cache_hit_rate: 33.3, output_tok_s: 50, avg_ttft_ms: 300, cost: 1.5, cost_known: true, cost_defined: true }],
  issues: [], endpoints: [{ endpoint: 'GET /v1/models', status: 'Core catalog' }],
  period: '5h', history_start: '2024-12-10T10:40:00Z', history_latest: '2024-12-12T10:40:00Z',
};
// Boundary payload through the production renderer: used/capacity = 1000%
// is above the production display bound (999.9%+), and reported < accounts
// adds the partial-reporting '*' marker => exact text "999.9%+*" (8 chars).
const BOUNDARY = JSON.parse(JSON.stringify(FIXTURE));
BOUNDARY.windows = [
  { vendor: 'Codex', window: 'weekly', used: 1000, capacity: 100, reported: 1, accounts: 2, tightest_remaining: 0, cooldown_accounts: 1 },
  { vendor: 'CommandCode', window: 'monthly', used: 1000, capacity: 100, reported: 1, accounts: 2, tightest_remaining: 0, cooldown_accounts: 1 },
];

function loadPlaywright() {
  const candidates = [];
  if (process.env.PLAYWRIGHT_PATH) candidates.push(process.env.PLAYWRIGHT_PATH);
  candidates.push('playwright');
  for (const c of candidates) {
    try { const m = require(c); if (m && m.chromium) return m; } catch (e) {}
  }
  return null;
}

(async () => {
  const pw = loadPlaywright();
  if (!pw) { console.error('PLAYWRIGHT_UNAVAILABLE'); process.exit(1); }
  const browser = await pw.chromium.launch();
  const results = {};
  let fails = 0;
  function expect(label, ok, detail) {
    if (!ok) fails++;
    console.log((ok ? 'PASS ' : 'FAIL ') + label + (detail ? ' — ' + detail : ''));
  }

  // ---- Desktop 1180 ----
  const page = await browser.newPage({ viewport: { width: 1180, height: 900 } });
  const pageErrors = [];
  page.on('pageerror', (e) => pageErrors.push(e.message));
  await page.goto(pageUrl, { waitUntil: 'domcontentloaded' });
  await page.evaluate((fx) => {
    window.__calls = [];
    window.__validFixture = JSON.parse(JSON.stringify(fx));
    window.fetch = function (url) {
      window.__calls.push(String(url));
      var m = /[?&]period=([^&]+)/.exec(String(url));
      var out = JSON.parse(JSON.stringify(fx));
      if (m) out.period = decodeURIComponent(m[1]);
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(out); } });
    };
    const key = document.getElementById('key');
    key.value = 'synthetic-key';
    document.getElementById('unlock').click();
  }, FIXTURE);
  await page.waitForFunction(() => !document.getElementById('summary').hidden);
  await page.waitForTimeout(50);
  await page.screenshot({ path: path.join(outDir, 'toolbar-desktop.png') });

  const dom = await page.evaluate(() => {
    const summary = document.getElementById('summary');
    const refresh = document.getElementById('refresh');
    const period = document.getElementById('period');
    const logout = document.getElementById('forget');
    const kids = Array.from(summary.children);
    const rb = refresh.getBoundingClientRect();
    const pb = period.closest('label').getBoundingClientRect();
    const sb = summary.getBoundingClientRect();
    const lb = logout.getBoundingClientRect();
    const label = refresh.querySelector('.tile-label');
    const lrect = label.getBoundingClientRect();
    return {
      order: kids.map((k) => k.id || k.className || k.tagName),
      refreshLeftOfPeriod: rb.right <= pb.left + 1,
      refreshSameRowAsPeriod: Math.abs(rb.top - pb.top) < 2,
      refreshFirst: kids[0] === refresh,
      refreshIsSquare: Math.abs(rb.width - rb.height) < 2,
      refreshSize: [rb.width, rb.height],
      labelText: label.textContent,
      weeklySuffixes: Array.from(summary.querySelectorAll('.weekly')).map((k) => {
        const label = k.querySelector('.label');
        const row = k.querySelector('.value-row');
        const value = row.querySelector('.value');
        const suffix = row.querySelector('.window-suffix');
        const kb = k.getBoundingClientRect(), rb = row.getBoundingClientRect(), vb = value.getBoundingClientRect(), sb = suffix.getBoundingClientRect();
        return { value: value.textContent, label: label.textContent, suffix: suffix.textContent,
          sameLine: vb.bottom > sb.top + 1 && sb.bottom > vb.top + 1 && Math.abs(vb.bottom - sb.bottom) <= 3,
          valueLeft: Math.abs(vb.left - rb.left) <= 1,
          suffixRight: Math.abs(sb.right - rb.right) <= 1,
          inside: sb.left >= kb.left && sb.right <= kb.right && sb.top >= kb.top && sb.bottom <= kb.bottom,
          noLabelParen: !/[()]/.test(label.textContent),
          whiteSpace: getComputedStyle(suffix).whiteSpace };
      }),
      tileRects: Array.from(summary.children).map((k) => { const b = k.getBoundingClientRect(); return [Math.round(b.left), Math.round(b.top), Math.round(b.width), Math.round(b.height)]; }),
      tileHeightsEven: Array.from(summary.children).every((k) => Math.abs(k.getBoundingClientRect().height - rb.height) < 1),
      tileTopsEven: Array.from(summary.children).every((k) => Math.abs(k.getBoundingClientRect().top - rb.top) < 1),
      allSquares: [refresh, period.closest('label'), logout].every((k) => { const b = k.getBoundingClientRect(); return Math.abs(b.width - b.height) < 2; }),
      statWidthsEven: Array.from(summary.querySelectorAll('.stat')).every((k, _, a) => Math.abs(k.getBoundingClientRect().width - a[0].getBoundingClientRect().width) < 1),
      tileOverflow: Array.from(summary.children).map((k) => [k.id || k.className, k.scrollWidth, k.clientWidth, k.scrollHeight, k.clientHeight]),
      noTileOverflow: Array.from(summary.children).every((k) => k.scrollWidth <= k.clientWidth + 1 && k.scrollHeight <= k.clientHeight + 1),
      labelOverflow: { sw: refresh.scrollWidth, cw: refresh.clientWidth, sh: refresh.scrollHeight, ch: refresh.clientHeight },
      labelRect: { top: lrect.top, bottom: lrect.bottom, left: lrect.left, right: lrect.right },
      tileRect: { top: rb.top, bottom: rb.bottom, left: rb.left, right: rb.right },
      labelInsideTile: lrect.left >= rb.left && lrect.right <= rb.right && lrect.top >= rb.top && lrect.bottom <= rb.bottom,
      logoutRightmost: kids[kids.length - 1] === logout,
      allFitsRow: Array.from(summary.children).every((k) => { const b = k.getBoundingClientRect(); return b.left >= sb.left - 1 && b.right <= sb.right + 1; }),
      oneRow: Array.from(summary.children).every((k) => Math.abs(k.getBoundingClientRect().top - rb.top) < 2),
      options: Array.from(period.options).map((o) => [o.value, o.textContent]),
      periodValueNow: period.value,
    };
  });
  expect('refresh tile is first child of summary (left of period)', dom.refreshFirst, JSON.stringify(dom.order));
  expect('refresh left of period', dom.refreshLeftOfPeriod);
  expect('refresh same row as period', dom.refreshSameRowAsPeriod);
  expect('refresh tile square', dom.refreshIsSquare, JSON.stringify(dom.refreshSize));
  expect('refresh label says Refresh', dom.labelText === 'Refresh', dom.labelText);
  expect('refresh label does not overflow tile', dom.labelOverflow.sw <= dom.labelOverflow.cw && dom.labelOverflow.sh <= dom.labelOverflow.ch, JSON.stringify(dom.labelOverflow));
  expect('all summary tiles have equal height', dom.tileHeightsEven, JSON.stringify(dom.tileRects));
  expect('all summary tiles share top alignment', dom.tileTopsEven, JSON.stringify(dom.tileRects));
  expect('all summary tiles are square controls', dom.allSquares, JSON.stringify(dom.tileRects));
  expect('all four stat tiles have equal width', dom.statWidthsEven, JSON.stringify(dom.tileRects));
  expect('all summary tiles have no content overflow', dom.noTileOverflow, JSON.stringify(dom.tileOverflow));
  expect('desktop payload renders exact quota values 71% and 71.8%', dom.weeklySuffixes.map((x) => x.value).join('|') === '71%|71.8%', JSON.stringify(dom.weeklySuffixes));
  expect('weekly labels carry no parenthetical and suffixes share percentage line right-aligned', dom.weeklySuffixes.every((x) => x.noLabelParen && (x.suffix === '(Weekly)' || x.suffix === '(Monthly)') && x.sameLine && x.valueLeft && x.suffixRight && x.inside && x.whiteSpace === 'nowrap'), JSON.stringify(dom.weeklySuffixes));
  expect('label rect inside tile', dom.labelInsideTile, JSON.stringify({ label: dom.labelRect, tile: dom.tileRect }));
  expect('logout is rightmost', dom.logoutRightmost);
  expect('all tiles fit within summary width', dom.allFitsRow);
  expect('desktop metrics stay on one row', dom.oneRow);
  expect('period options include 5h/1d/1w/1mo/all', JSON.stringify(dom.options) === JSON.stringify([['5h', '5 hr'], ['1d', '24 hr'], ['1w', '7 d'], ['1mo', '1 mo'], ['all', 'All']]), JSON.stringify(dom.options));

  // Period change -> load with period=all; Refresh click -> refresh=1 with current period.
  await page.evaluate(() => {
    const p = document.getElementById('period');
    p.value = 'all';
    p.dispatchEvent(new Event('change', { bubbles: true }));
  });
  await page.waitForTimeout(80);
  await page.evaluate(() => { document.getElementById('refresh').click(); });
  await page.waitForTimeout(80);
  const calls = await page.evaluate(() => window.__calls.slice());
  const statusText = await page.evaluate(() => document.getElementById('status').textContent);
  const refreshDisabled = await page.evaluate(() => document.getElementById('refresh').disabled);
  console.log('FETCH_CALLS', JSON.stringify(calls));
  expect('initial load uses period=5h', calls[0] === '/v0/management/plugins/pooled-usage/dashboard?period=5h', calls[0]);
  expect('period=all option fetches period=all', calls[1] === '/v0/management/plugins/pooled-usage/dashboard?period=all', calls[1]);
  expect('refresh click fetches refresh=1 with current period', calls[2] === '/v0/management/plugins/pooled-usage/dashboard?period=all&refresh=1', calls[2]);
  expect('status reports updated after refresh', /Updated just now/.test(statusText), statusText);
  expect('refresh button re-enabled after load', refreshDisabled === false, String(refreshDisabled));
  expect('no page errors on desktop', pageErrors.length === 0, JSON.stringify(pageErrors));

  // Refresh in-flight disables both refresh and period controls; a
  // period change cannot supersede the forced refresh; release then
  // restores both controls.
  const inflight = await page.evaluate(async () => {
    let release;
    const callsBefore = window.__calls.length;
    window.fetch = function (url) {
      window.__calls.push(String(url));
      return new Promise(function (res) { release = function () { res({ status: 200, ok: true, json: function () { return Promise.resolve(window.__fx); } }); }; });
    };
    window.__fx = {
      summary: { requests: 13, failed: 0, canceled: 0, total_tokens: 3500, input_tokens: 3100, output_tokens: 400, cache_read_tokens: 1000, cache_creation_tokens: 0, success_rate: 100, cache_hit_rate: 32.3 },
      windows: [], accounts: [], models: [], issues: [], endpoints: [], period: 'all', history_start: null, history_latest: null
    };
    document.getElementById('refresh').click();
    const disabledDuring = { refresh: document.getElementById('refresh').disabled, period: document.getElementById('period').disabled };
    const p = document.getElementById('period');
    p.value = '1d';
    p.dispatchEvent(new Event('change', { bubbles: true }));
    await new Promise(function (r) { setTimeout(r, 20); });
    const callsDuring = (window.__calls.length - callsBefore) - 1;
    const statusDuring = document.getElementById('status').textContent;
    p.value = 'all';
    release();
    await new Promise(function (r) { setTimeout(r, 30); });
    return {
      disabledDuring, callsDuring, statusDuring,
      disabledAfter: { refresh: document.getElementById('refresh').disabled, period: document.getElementById('period').disabled },
      statusAfter: document.getElementById('status').textContent,
    };
  });
  expect('refresh disabled while in flight', inflight.disabledDuring.refresh === true);
  expect('period select disabled while in flight', inflight.disabledDuring.period === true);
  expect('period change during refresh starts no request', inflight.callsDuring === 0, String(inflight.callsDuring));
  expect('status stays Loading during in-flight', /Loading/.test(inflight.statusDuring), inflight.statusDuring);
  expect('refresh button re-enabled after in-flight completes', inflight.disabledAfter.refresh === false);
  expect('period re-enabled after in-flight completes', inflight.disabledAfter.period === false);
  expect('status updates after in-flight completes', /Updated just now/.test(inflight.statusAfter), inflight.statusAfter);
  // Invalid payload (JSON null), HTTP 500, network reject, and auth
  // rejection must all clear the busy controls and report an error.
  const errPaths = await page.evaluate(async () => {
    const out = {};
    const clickRefresh = async (mkFetch) => {
      window.fetch = mkFetch;
      document.getElementById('refresh').click();
      await new Promise(function (r) { setTimeout(r, 30); });
      return {
        refresh: document.getElementById('refresh').disabled,
        period: document.getElementById('period').disabled,
        status: document.getElementById('status').textContent,
      };
    };
    out.nullBody = await clickRefresh(function () {
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(null); } });
    });
    out.badJson = await clickRefresh(function () {
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.reject(new SyntaxError('bad json')); } });
    });
    out.emptyObject = await clickRefresh(function () {
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve({}); } });
    });
    out.partialObject = await clickRefresh(function () {
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve({ windows: [] }); } });
    });
    // Contract-shaped object with an unsupported period, and otherwise
    // valid payloads with one malformed entry per render collection.
    const clone = function () { var c = JSON.parse(JSON.stringify(window.__validFixture)); c.period = 'all'; return c; };
    const respond = function (payload) {
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(payload); } });
    };
    const badPeriod = clone(); badPeriod.period = '2w';
    out.badPeriod = await clickRefresh(function () { return respond(badPeriod); });
    const badWindow = clone(); badWindow.windows = [null];
    out.badWindowEntry = await clickRefresh(function () { return respond(badWindow); });
    const badAccount = clone(); badAccount.accounts = [{ provider: 'codex' }];
    out.badAccountEntry = await clickRefresh(function () { return respond(badAccount); });
    const badModel = clone(); badModel.models = [{ model: 'm', provider: 'codex' }];
    out.badModelEntry = await clickRefresh(function () { return respond(badModel); });
    const badIssue = clone(); badIssue.issues = [{ severity: 'warn' }];
    out.badIssueEntry = await clickRefresh(function () { return respond(badIssue); });
    const badEndpoint = clone(); badEndpoint.endpoints = [{ endpoint: 'GET /v1/models' }];
    out.badEndpointEntry = await clickRefresh(function () { return respond(badEndpoint); });
    const missingStart = clone(); delete missingStart.history_start;
    out.missingHistoryStart = await clickRefresh(function () { return respond(missingStart); });
    const missingLatest = clone(); delete missingLatest.history_latest;
    out.missingHistoryLatest = await clickRefresh(function () { return respond(missingLatest); });
    const summaryMissing = clone(); delete summaryMissing.summary.cache_creation_tokens;
    out.summaryMissingCacheCreation = await clickRefresh(function () { return respond(summaryMissing); });
    const summaryMistyped = clone(); summaryMistyped.summary.cache_creation_tokens = '0';
    out.summaryMistypedCacheCreation = await clickRefresh(function () { return respond(summaryMistyped); });
    out.http500 = await clickRefresh(function () {
      return Promise.resolve({ status: 500, ok: false, json: function () { return Promise.resolve({ error: 'x' }); } });
    });
    out.network = await clickRefresh(function () { return Promise.reject(new Error('offline')); });
    out.unauthorized = await clickRefresh(function () {
      return Promise.resolve({ status: 401, ok: false, json: function () { return Promise.resolve({}); } });
    });
    out.afterAuth = {
      loginVisible: !document.getElementById('login').hidden,
      summaryHidden: document.getElementById('summary').hidden,
      refresh: document.getElementById('refresh').disabled,
      period: document.getElementById('period').disabled,
    };
    // Auth rejection forgets the key; unlock again with a good payload.
    window.fetch = function (url) { window.__calls.push(String(url)); return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(window.__fx); } }); };
    document.getElementById('key').value = 'synthetic-key';
    document.getElementById('unlock').click();
    await new Promise(function (r) { setTimeout(r, 40); });
    out.relocked = {
      loginHidden: document.getElementById('login').hidden,
      summaryVisible: !document.getElementById('summary').hidden,
      refresh: document.getElementById('refresh').disabled,
      period: document.getElementById('period').disabled,
      status: document.getElementById('status').textContent,
    };
    return out;
  });
  expect('null JSON payload clears busy + errors', errPaths.nullBody.refresh === false && errPaths.nullBody.period === false && errPaths.nullBody.status === 'Dashboard returned an unexpected response.', JSON.stringify(errPaths.nullBody));
  expect('malformed JSON payload clears busy + errors', errPaths.badJson.refresh === false && errPaths.badJson.period === false && errPaths.badJson.status === 'Dashboard returned an unexpected response.', JSON.stringify(errPaths.badJson));
  expect('empty JSON object payload clears busy + errors', errPaths.emptyObject.refresh === false && errPaths.emptyObject.period === false && errPaths.emptyObject.status === 'Dashboard returned an unexpected response.', JSON.stringify(errPaths.emptyObject));
  expect('wrong-shape JSON payload clears busy + errors', errPaths.partialObject.refresh === false && errPaths.partialObject.period === false && errPaths.partialObject.status === 'Dashboard returned an unexpected response.', JSON.stringify(errPaths.partialObject));
  for (const name of ['badPeriod', 'badWindowEntry', 'badAccountEntry', 'badModelEntry', 'badIssueEntry', 'badEndpointEntry', 'missingHistoryStart', 'missingHistoryLatest', 'summaryMissingCacheCreation', 'summaryMistypedCacheCreation']) {
    const r = errPaths[name];
    expect(name + ' rejected (unexpected response, controls restored)', r.refresh === false && r.period === false && r.status === 'Dashboard returned an unexpected response.', JSON.stringify(r));
  }
  expect('HTTP 500 clears busy + errors', errPaths.http500.refresh === false && errPaths.http500.period === false && errPaths.http500.status === 'Dashboard request failed (500).', JSON.stringify(errPaths.http500));
  expect('network reject clears busy + errors', errPaths.network.refresh === false && errPaths.network.period === false && errPaths.network.status === 'Could not reach the dashboard service.', JSON.stringify(errPaths.network));
  expect('401 forgets key and reports rejection', /Key rejected/.test(errPaths.unauthorized.status) && errPaths.unauthorized.refresh === false && errPaths.unauthorized.period === false, JSON.stringify(errPaths.unauthorized));
  expect('401 locks the view', errPaths.afterAuth.loginVisible === true && errPaths.afterAuth.summaryHidden === true && errPaths.afterAuth.refresh === false && errPaths.afterAuth.period === false, JSON.stringify(errPaths.afterAuth));
  expect('re-unlock after 401 works and controls usable', errPaths.relocked.loginHidden === true && errPaths.relocked.summaryVisible === true && errPaths.relocked.refresh === false && errPaths.relocked.period === false && /Updated just now/.test(errPaths.relocked.status), JSON.stringify(errPaths.relocked));

  // Period safety: a failed switch or a response for another period must
  // not leave new selector text above old rendered totals.
  const periodSafety = await page.evaluate(async () => {
    const p = document.getElementById('period');
    const out = {};
    // 1. Successful switch to 1d (rendered period becomes 1d).
    window.fetch = function (url) {
      window.__calls.push(String(url));
      var m = /[?&]period=([^&]+)/.exec(String(url));
      var o = JSON.parse(JSON.stringify(window.__validFixture));
      if (m) o.period = decodeURIComponent(m[1]);
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(o); } });
    };
    p.value = '1d'; p.dispatchEvent(new Event('change', { bubbles: true }));
    await new Promise(function (r) { setTimeout(r, 40); });
    out.after1d = { value: p.value, status: document.getElementById('status').textContent };
    // 2. Failed switch to All (HTTP 500): selector must restore to 1d.
    window.fetch = function () {
      return Promise.resolve({ status: 500, ok: false, json: function () { return Promise.resolve({}); } });
    };
    p.value = 'all'; p.dispatchEvent(new Event('change', { bubbles: true }));
    await new Promise(function (r) { setTimeout(r, 40); });
    out.failedAll = {
      value: p.value, status: document.getElementById('status').textContent,
      refresh: document.getElementById('refresh').disabled, period: p.disabled,
    };
    // 3. HTTP 200 whose body reports a different period (5h) than the one
    // requested (All): rejected as unexpected, selector restores to 1d.
    window.fetch = function () {
      var o = JSON.parse(JSON.stringify(window.__validFixture));
      o.period = '5h';
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(o); } });
    };
    p.value = 'all'; p.dispatchEvent(new Event('change', { bubbles: true }));
    await new Promise(function (r) { setTimeout(r, 40); });
    out.wrongPeriod = {
      value: p.value, status: document.getElementById('status').textContent,
      refresh: document.getElementById('refresh').disabled, period: p.disabled,
    };
    // 4. Impossible calendar date for requested All (passes the RFC3339
    // shape but Feb 30 is not a real day): rejected as unexpected, selector
    // restores to rendered 1d, prior rendered data is preserved.
    var requestsBeforeBadBound = document.getElementById('requests').textContent;
    window.fetch = function () {
      var o = JSON.parse(JSON.stringify(window.__validFixture));
      o.period = 'all';
      o.history_latest = '2026-02-30T12:00:00Z';
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(o); } });
    };
    p.value = 'all'; p.dispatchEvent(new Event('change', { bubbles: true }));
    await new Promise(function (r) { setTimeout(r, 40); });
    out.badBound = {
      value: p.value, status: document.getElementById('status').textContent,
      refresh: document.getElementById('refresh').disabled, period: p.disabled,
      requestsPreserved: document.getElementById('requests').textContent === requestsBeforeBadBound,
    };
    // 5. Render error during a switch to All: prior panels (requests tile
    // and quota table) stay untouched, selector restores to rendered 1d.
    var requestsBeforeRenderErr = document.getElementById('requests').textContent;
    var quotaBeforeRenderErr = document.getElementById('quotaWrap').textContent;
    window.fetch = function () {
      var o = JSON.parse(JSON.stringify(window.__validFixture));
      o.period = 'all';
      o.summary.requests = 777;
      o.summary.total_tokens = 777;
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(o); } });
    };
    var origCreate = document.createElement;
    document.createElement = function () { throw new Error('render boom'); };
    p.value = 'all'; p.dispatchEvent(new Event('change', { bubbles: true }));
    await new Promise(function (r) { setTimeout(r, 40); });
    document.createElement = origCreate;
    out.renderError = {
      value: p.value, status: document.getElementById('status').textContent,
      refresh: document.getElementById('refresh').disabled, period: p.disabled,
      requestsPreserved: document.getElementById('requests').textContent === requestsBeforeRenderErr,
      quotaPreserved: document.getElementById('quotaWrap').textContent === quotaBeforeRenderErr,
    };
    // 6. Commit-phase failure on a later live panel: summary, tiles, all
    // panels, selector and last successful data must roll back to the prior
    // rendered 1d view.
    var beforeCommit = {
      requests: document.getElementById('requests').textContent,
      tokens: document.getElementById('tokens').textContent,
      quota: document.getElementById('quotaWrap').textContent,
      accounts: document.getElementById('accountsWrap').textContent,
      models: document.getElementById('modelsWrap').textContent,
      issues: document.getElementById('issuesWrap').textContent,
      endpoints: document.getElementById('endpointWrap').textContent,
      codexValue: document.querySelector('#codex-weekly .value').textContent,
      codexTitle: document.getElementById('codex-weekly').title,
      ccValue: document.querySelector('#commandcode-monthly .value').textContent,
      ccTitle: document.getElementById('commandcode-monthly').title,
    };
    window.fetch = function () {
      var o = JSON.parse(JSON.stringify(window.__validFixture));
      o.period = 'all';
      o.summary.requests = 777;
      o.summary.total_tokens = 777;
      o.windows[0].used = 90;
      o.windows[1].used = 80;
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(o); } });
    };
    var origRC = Element.prototype.replaceChildren;
    var rcCount = 0;
    Element.prototype.replaceChildren = function () {
      rcCount++;
      if (rcCount === 3) throw new Error('commit boom');
      return origRC.apply(this, arguments);
    };
    p.value = 'all'; p.dispatchEvent(new Event('change', { bubbles: true }));
    await new Promise(function (r) { setTimeout(r, 40); });
    Element.prototype.replaceChildren = origRC;
    out.commitError = {
      value: p.value, status: document.getElementById('status').textContent,
      refresh: document.getElementById('refresh').disabled, period: p.disabled, rcCount: rcCount,
      requestsRestored: document.getElementById('requests').textContent === beforeCommit.requests,
      tokensRestored: document.getElementById('tokens').textContent === beforeCommit.tokens,
      quotaRestored: document.getElementById('quotaWrap').textContent === beforeCommit.quota,
      accountsRestored: document.getElementById('accountsWrap').textContent === beforeCommit.accounts,
      modelsRestored: document.getElementById('modelsWrap').textContent === beforeCommit.models,
      issuesRestored: document.getElementById('issuesWrap').textContent === beforeCommit.issues,
      endpointsRestored: document.getElementById('endpointWrap').textContent === beforeCommit.endpoints,
      codexTileRestored: document.querySelector('#codex-weekly .value').textContent === beforeCommit.codexValue && document.getElementById('codex-weekly').title === beforeCommit.codexTitle,
      ccTileRestored: document.querySelector('#commandcode-monthly .value').textContent === beforeCommit.ccValue && document.getElementById('commandcode-monthly').title === beforeCommit.ccTitle,
    };
    return out;
  });
  expect('successful switch to 1d renders 1d', periodSafety.after1d.value === '1d' && /Updated just now/.test(periodSafety.after1d.status), JSON.stringify(periodSafety.after1d));
  expect('failed switch to All restores selector to 1d', periodSafety.failedAll.value === '1d' && periodSafety.failedAll.status === 'Dashboard request failed (500).' && periodSafety.failedAll.refresh === false && periodSafety.failedAll.period === false, JSON.stringify(periodSafety.failedAll));
  expect('response for wrong period rejected + selector restored', periodSafety.wrongPeriod.value === '1d' && periodSafety.wrongPeriod.status === 'Dashboard returned an unexpected response.' && periodSafety.wrongPeriod.refresh === false && periodSafety.wrongPeriod.period === false, JSON.stringify(periodSafety.wrongPeriod));
  expect('malformed history bound rejected, prior data preserved, selector restored', periodSafety.badBound.value === '1d' && periodSafety.badBound.status === 'Dashboard returned an unexpected response.' && periodSafety.badBound.refresh === false && periodSafety.badBound.period === false && periodSafety.badBound.requestsPreserved === true, JSON.stringify(periodSafety.badBound));
  expect('render error during period switch preserves prior panels + selector', periodSafety.renderError.value === '1d' && periodSafety.renderError.status === 'Dashboard returned an unexpected response.' && periodSafety.renderError.refresh === false && periodSafety.renderError.period === false && periodSafety.renderError.requestsPreserved === true && periodSafety.renderError.quotaPreserved === true, JSON.stringify(periodSafety.renderError));
  const ce = periodSafety.commitError;
  expect('commit error rolls back summary, tiles, panels + selector', ce.value === '1d' && ce.status === 'Dashboard returned an unexpected response.' && ce.refresh === false && ce.period === false && ce.rcCount === 3 && ce.requestsRestored && ce.tokensRestored && ce.quotaRestored && ce.accountsRestored && ce.modelsRestored && ce.issuesRestored && ce.endpointsRestored && ce.codexTileRestored && ce.ccTileRestored, JSON.stringify(ce));

  // 401 and 403 during a period switch lock the view and restore the
  // selector to the last successfully rendered period (1d); the next
  // unlock must request that period, not the rejected selection.
  const authSwitch = await page.evaluate(async () => {
    const p = document.getElementById('period');
    const goodFetch = function (url) {
      window.__calls.push(String(url));
      var m = /[?&]period=([^&]+)/.exec(String(url));
      var o = JSON.parse(JSON.stringify(window.__validFixture));
      if (m) o.period = decodeURIComponent(m[1]);
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(o); } });
    };
    const failFetch = function (status) {
      return function () { return Promise.resolve({ status: status, ok: false, json: function () { return Promise.resolve({}); } }); };
    };
    const unlock = async function () {
      document.getElementById('key').value = 'synthetic-key';
      document.getElementById('unlock').click();
      await new Promise(function (r) { setTimeout(r, 40); });
    };
    const out = {};
    window.fetch = failFetch(401);
    p.value = 'all'; p.dispatchEvent(new Event('change', { bubbles: true }));
    await new Promise(function (r) { setTimeout(r, 40); });
    out.after401 = {
      selector: p.value, loginVisible: !document.getElementById('login').hidden,
      summaryHidden: document.getElementById('summary').hidden,
    };
    window.__calls = [];
    window.fetch = goodFetch; await unlock();
    out.unlockAfter401Url = window.__calls[0] || '';
    window.fetch = failFetch(403);
    p.value = 'all'; p.dispatchEvent(new Event('change', { bubbles: true }));
    await new Promise(function (r) { setTimeout(r, 40); });
    out.after403 = {
      selector: p.value, loginVisible: !document.getElementById('login').hidden,
      summaryHidden: document.getElementById('summary').hidden,
    };
    window.__calls = [];
    window.fetch = goodFetch; await unlock();
    out.unlockAfter403Url = window.__calls[0] || '';
    return out;
  });
  expect('401 on period switch restores selector to 1d', authSwitch.after401.selector === '1d' && authSwitch.after401.loginVisible === true && authSwitch.after401.summaryHidden === true, JSON.stringify(authSwitch.after401));
  expect('unlock after 401 requests last rendered period 1d', /dashboard\?period=1d$/.test(authSwitch.unlockAfter401Url), authSwitch.unlockAfter401Url);
  expect('403 on period switch restores selector to 1d', authSwitch.after403.selector === '1d' && authSwitch.after403.loginVisible === true && authSwitch.after403.summaryHidden === true, JSON.stringify(authSwitch.after403));
  expect('unlock after 403 requests last rendered period 1d', /dashboard\?period=1d$/.test(authSwitch.unlockAfter403Url), authSwitch.unlockAfter403Url);

  await page.close();

  // ---- Responsive widths and production-rendered normal/boundary payloads ----
  async function loadPage(width, fx) {
    const m = await browser.newPage({ viewport: { width: width, height: 844 } });
    const errs = [];
    m.on('pageerror', (e) => errs.push(e.message));
    await m.goto(pageUrl, { waitUntil: 'domcontentloaded' });
    await m.evaluate((fx) => {
      window.__calls = [];
      window.fetch = function (url) { window.__calls.push(String(url)); return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(fx); } }); };
      document.getElementById('key').value = 'synthetic-key';
      document.getElementById('unlock').click();
    }, fx);
    await m.waitForFunction(() => !document.getElementById('summary').hidden);
    await m.waitForTimeout(50);
    return { m, errs };
  }
  async function measureWeekly(m) {
    return await m.evaluate(() => {
      const EPS = 0.01;
      const summary = document.getElementById('summary');
      const kids = Array.from(summary.children);
      const items = kids.map((k) => {
        const b = k.getBoundingClientRect();
        const v = k.querySelector('.value');
        const key = k.id || (v && v.id) || (k.classList.contains('period-control') ? 'period-control' : (k.className || k.tagName));
        return { key, top: b.top, topRounded: Math.round(b.top), left: b.left, right: b.right, bottom: b.bottom, w: b.width, h: b.height, sw: k.scrollWidth, cw: k.clientWidth, sh: k.scrollHeight, ch: k.clientHeight };
      });
      let overlap = 0;
      for (let i = 0; i < kids.length; i++) for (let j = i + 1; j < kids.length; j++) {
        const a = kids[i].getBoundingClientRect(), b = kids[j].getBoundingClientRect();
        if (a.left < b.right - EPS && b.left < a.right - EPS && a.top < b.bottom - EPS && b.top < a.bottom - EPS) overlap++;
      }
      function textRect(el) {
        const r = document.createRange(); r.selectNodeContents(el);
        const b = r.getBoundingClientRect();
        return { left: b.left, right: b.right, top: b.top, bottom: b.bottom, width: b.width, height: b.height };
      }
      function insideClip(box, clip) {
        return box.left >= clip.left - EPS && box.right <= clip.right + EPS && box.top >= clip.top - EPS && box.bottom <= clip.bottom + EPS;
      }
      const weekly = Array.from(summary.querySelectorAll('.weekly'));
      const weeklyLabels = weekly.map((k) => {
        const el = k.querySelector('.label'), cs = getComputedStyle(el), lb = el.getBoundingClientRect();
        const kb = k.getBoundingClientRect(), border = parseFloat(getComputedStyle(k).borderLeftWidth) || 0;
        const clip = { left: kb.left + border, right: kb.right - border, top: kb.top + border, bottom: kb.bottom - border };
        const lt = textRect(el);
        return { text: el.textContent, whiteSpace: cs.whiteSpace, overflow: cs.overflow, textOverflow: cs.textOverflow, height: lb.height,
          textWidth: lt.width, boxWidth: el.clientWidth,
          horizontalInsideBox: lt.left >= lb.left - EPS && lt.right <= lb.right + EPS,
          insideClip: insideClip(lt, clip),
          scrollOk: el.scrollWidth <= el.clientWidth,
          noLabelParen: !/[()]/.test(el.textContent) };
      });
      const weeklySuffixes = weekly.map((k) => {
        const row = k.querySelector('.value-row'), value = row.querySelector('.value'), suffix = row.querySelector('.window-suffix');
        const kb = k.getBoundingClientRect(), border = parseFloat(getComputedStyle(k).borderLeftWidth) || 0;
        const clip = { left: kb.left + border, right: kb.right - border, top: kb.top + border, bottom: kb.bottom - border };
        const rb = row.getBoundingClientRect(), vb = value.getBoundingClientRect(), sb = suffix.getBoundingClientRect();
        const vt = textRect(value), st = textRect(suffix);
        return { value: value.textContent, suffix: suffix.textContent,
          sameLine: vb.bottom > sb.top + EPS && sb.bottom > vb.top + EPS && Math.abs(vb.bottom - sb.bottom) <= 3,
          valueLeft: Math.abs(vb.left - rb.left) <= EPS,
          suffixRight: sb.right <= rb.right + EPS && Math.abs(sb.right - rb.right) <= EPS,
          noOverlap: vb.right <= sb.left + EPS && vt.right <= st.left + EPS,
          valueTextWidth: vt.width, suffixTextWidth: st.width,
          rowScrollOk: row.scrollWidth <= row.clientWidth,
          valueInsideClip: insideClip(vt, clip),
          suffixInsideClip: insideClip(st, clip),
          whiteSpace: getComputedStyle(suffix).whiteSpace };
      });
      const weeklyParts = weekly.map((k) => {
        const kb = k.getBoundingClientRect(), border = parseFloat(getComputedStyle(k).borderLeftWidth) || 0;
        const clip = { left: kb.left + border, right: kb.right - border, top: kb.top + border, bottom: kb.bottom - border };
        const mt = k.querySelector('meter').getBoundingClientRect();
        return { meterInsideClip: insideClip(mt, clip) && mt.height > 0 };
      });
      const heights = kids.map((k) => k.getBoundingClientRect().height);
      return { items, overlap,
        overflowX: summary.scrollWidth > summary.clientWidth,
        allEqualHeight: Math.max.apply(null, heights) - Math.min.apply(null, heights) <= EPS,
        noOverflow: kids.every((k) => k.scrollHeight <= k.clientHeight && k.scrollWidth <= k.clientWidth),
        weeklyLabels, weeklySuffixes, weeklyParts };
    });
  }
  function checkWeeklyGeometry(prefix, mob) {
    expect(prefix + ': no tile overlap', mob.overlap === 0, JSON.stringify(mob.items));
    expect(prefix + ': no horizontal overflow in metrics', !mob.overflowX, JSON.stringify(mob.items));
    expect(prefix + ': all tiles equal height', mob.allEqualHeight, JSON.stringify(mob.items));
    expect(prefix + ': no tile content overflow', mob.noOverflow, JSON.stringify(mob.items));
    expect(prefix + ': weekly suffixes share percentage line right-aligned and both fully visible inside tile clip', mob.weeklySuffixes.every((x) => (x.suffix === '(Weekly)' || x.suffix === '(Monthly)') && x.sameLine && x.valueLeft && x.suffixRight && x.noOverlap && x.valueInsideClip && x.suffixInsideClip && x.rowScrollOk && x.whiteSpace === 'nowrap'), JSON.stringify(mob.weeklySuffixes));
    expect(prefix + ': weekly labels single-line, fully visible, nowrap, unclipped', mob.weeklyLabels.every((x) => x.noLabelParen && x.whiteSpace === 'nowrap' && x.overflow === 'hidden' && x.textOverflow === 'ellipsis' && x.height <= 18 && x.scrollOk && x.horizontalInsideBox && x.insideClip), JSON.stringify(mob.weeklyLabels));
    expect(prefix + ': weekly meter entirely inside tile clip', mob.weeklyParts.every((x) => x.meterInsideClip), JSON.stringify(mob.weeklyParts));
  }
  function rowGroups(mob) {
    const groups = [];
    for (const it of mob.items) {
      let g = groups.find((x) => Math.abs(x.top - it.top) <= 0.01);
      if (!g) { g = { top: it.top, keys: [] }; groups.push(g); }
      g.keys.push(it.key);
    }
    groups.sort((a, b) => a.top - b.top);
    return groups.map((g) => g.keys.slice().sort());
  }
  function expectedRows(width) {
    const sorted = (...a) => a.slice().sort();
    if (width <= 380) return [sorted('refresh', 'period-control', 'forget'), sorted('requests', 'tokens'), sorted('codex-weekly', 'commandcode-monthly')];
    if (width <= 900) return [sorted('refresh', 'period-control', 'requests', 'tokens', 'forget'), sorted('codex-weekly', 'commandcode-monthly')];
    return [sorted('refresh', 'period-control', 'requests', 'tokens', 'codex-weekly', 'commandcode-monthly', 'forget')];
  }
  async function checkNarrow(width) {
    const normal = await loadPage(width, FIXTURE);
    await normal.m.screenshot({ path: path.join(outAbs, 'toolbar-w-' + width + '.png') });
    const mob = await measureWeekly(normal.m);
    expect('width ' + width + ': payload renders exact normal values 71%|71.8%', mob.weeklySuffixes.map((x) => x.value).join('|') === '71%|71.8%', JSON.stringify(mob.weeklySuffixes));
    expect('width ' + width + ': intended row membership', JSON.stringify(rowGroups(mob)) === JSON.stringify(expectedRows(width)), JSON.stringify({ actual: rowGroups(mob), expected: expectedRows(width), items: mob.items }));
    checkWeeklyGeometry('width ' + width, mob);
    expect('width ' + width + ': no page errors', normal.errs.length === 0, JSON.stringify(normal.errs));
    await normal.m.close();

    const boundary = await loadPage(width, BOUNDARY);
    await boundary.m.screenshot({ path: path.join(outAbs, 'toolbar-w-' + width + '-boundary.png') });
    const mobB = await measureWeekly(boundary.m);
    expect('width ' + width + ': production renderer emits bounded widest text 999.9%+*', mobB.weeklySuffixes.map((x) => x.value).join('|') === '999.9%+*|999.9%+*', JSON.stringify(mobB.weeklySuffixes));
    expect('width ' + width + ' boundary: intended row membership', JSON.stringify(rowGroups(mobB)) === JSON.stringify(expectedRows(width)), JSON.stringify({ actual: rowGroups(mobB), expected: expectedRows(width), items: mobB.items }));
    checkWeeklyGeometry('width ' + width + ' boundary 999.9%+*', mobB);
    expect('width ' + width + ' boundary: no page errors', boundary.errs.length === 0, JSON.stringify(boundary.errs));
    await boundary.m.close();
  }
  for (const w of [320, 380, 381, 390, 420, 650, 651, 900, 901]) await checkNarrow(w);
  await browser.close();

  console.log(fails === 0 ? 'ALL_PASS' : 'FAILURES=' + fails);
  process.exit(fails === 0 ? 0 : 1);
})().catch((e) => { console.error('FAIL', (e && e.stack) || e); process.exit(1); });
