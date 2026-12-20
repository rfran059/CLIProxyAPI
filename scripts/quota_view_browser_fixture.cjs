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
    { vendor: 'Codex', window: 'weekly', used: 71, capacity: 100, reported: 3, accounts: 3, tightest_remaining: 29, cooldown_accounts: 0 },
    { vendor: 'CommandCode', window: 'monthly', used: 71.8, capacity: 100, reported: 1, accounts: 1, tightest_remaining: 28.2, cooldown_accounts: 0 },
  ],
  accounts: [{ provider: 'example-provider', account: fixtureAccountValue('acct-example'), requests: 12, failed: 1, canceled: 0, total_tokens: 3400, input_tokens: 3000, output_tokens: 400, cache_read_tokens: 1000, cache_creation_tokens: 0, success_rate: 91.7, cache_hit_rate: 33.3, cost: 1.5, cost_known: true, cost_defined: true }],
  models: [{ model: 'example-model', provider: 'example-provider', requests: 12, failed: 1, canceled: 0, total_tokens: 3400, input_tokens: 3000, output_tokens: 400, cache_read_tokens: 1000, cache_creation_tokens: 0, reasoning_tokens: 0, gen_latency_ms: 8000, gen_output_tokens: 400, ttft_ms_sum: 300, ttft_rows: 1, success_rate: 91.7, cache_hit_rate: 33.3, output_tok_s: 50, avg_ttft_ms: 300, cost: 1.5, cost_known: true, cost_defined: true }],
  issues: [],
    routes: [
      { endpoint: 'GET /v1/models', status: 'Core catalog' },
      { endpoint: 'POST /v1/chat/completions', status: 'Core API' },
      { endpoint: 'POST /v1/responses', status: 'Core API' },
      { endpoint: 'POST /v1/messages', status: 'Core API' },
      { endpoint: 'GET /v0/resource/plugins/pooled-usage/quota', status: 'Client key' },
      { endpoint: 'GET /v0/management/plugins/pooled-usage/dashboard', status: 'Management key' }
    ],
    // Legacy endpoints: static route-access entries plus enabled-upstream
    // entries from the nested api-keys.openai-compatibility layout HEAD read.
    endpoints: [
      { endpoint: 'GET /v1/models', status: 'Core catalog' },
      { endpoint: 'POST /v1/chat/completions', status: 'Core API' },
      { endpoint: 'POST /v1/responses', status: 'Core API' },
      { endpoint: 'POST /v1/messages', status: 'Core API' },
      { endpoint: 'GET /v0/resource/plugins/pooled-usage/quota', status: 'Client key' },
      { endpoint: 'GET /v0/management/plugins/pooled-usage/dashboard', status: 'Management key' },
      { endpoint: 'Legacy Upstream · legacy.example', status: 'Enabled upstream' }
    ],
    endpoint_activity: [],
    endpoint_activity_truncated: 0,
    endpoint_activity_unavailable: false,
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

const EDGE_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
EDGE_FIXTURE.accounts = [
  Object.assign({}, FIXTURE.accounts[0], { provider: '__proto__', account: fixtureAccountValue('proto-acct') }),
  Object.assign({}, FIXTURE.accounts[0], { provider: 'P|Q', account: fixtureAccountValue('pq-acct') }),
  Object.assign({}, FIXTURE.accounts[0], { provider: 'P', account: fixtureAccountValue('p-acct') }),
];
EDGE_FIXTURE.models = [
  Object.assign({}, FIXTURE.models[0], { model: 'm|x', provider: 'p' }),
  Object.assign({}, FIXTURE.models[0], { model: 'm', provider: 'x|p' }),
];

// activityRow builds one endpoint_activity entry in the dashboard wire shape.
// endpointId is an optional opaque stable ID; when omitted a deterministic
// fixture ID from provider+host preserves the older aggregation behaviour
// (multiple auths of the same configured endpoint share one tile).
function fixtureCredentialId(seed) {
  // Deterministic opaque fixture row identifier. Production derives
  // credential_id with a process-local keyed HMAC; the browser fixture only
  // needs an opaque cred-<32 hex> value and must never carry a raw auth_index.
  const input = String(seed || '');
  let state = 2166136261 >>> 0;
  let out = '';
  for (let round = 0; round < 4; round++) {
    state = (state ^ (round * 0x9e3779b1)) >>> 0;
    for (let i = 0; i < input.length; i++) {
      state = Math.imul(state ^ input.charCodeAt(i), 16777619) >>> 0;
    }
    out += (state >>> 0).toString(16).padStart(8, '0');
  }
  return 'cred-' + out;
}

function fixtureAccountValue(seed) {
  // Production backend emits either 32-hex keyed account labels or the
  // explicit "Unattributed" row value for an empty auth index.
  const s = String(seed || '');
  if (s === 'Unattributed' || /^[0-9a-f]{32}$/.test(s)) return s;
  return fixtureCredentialId('account:' + s).slice(5);
}

function fixtureEndpointValue(seed) {
  // Production endpoint IDs/discriminators are ep-<32 lowercase hex>.
  const s = String(seed || '');
  if (/^ep-[0-9a-f]{32}$/.test(s)) return s;
  return 'ep-' + fixtureCredentialId('endpoint:' + s).slice(5);
}

function activityRow(endpoint, name, provider, host, credentialSeed, account, hasQuota, quotaVendor, requests, failed, canceled, totalTokens, input, output, cacheRead, cost, costKnown, costDefined, endpointId, endpointDiscriminator) {
  return {
    endpoint: endpoint, endpoint_id: fixtureEndpointValue(endpointId || ('fixture-endpoint:' + provider + ':' + host)),
    endpoint_discriminator: endpointDiscriminator ? fixtureEndpointValue(endpointDiscriminator) : '',
    name: name, provider: provider, host: host,
    credential_id: fixtureCredentialId(credentialSeed), account: fixtureAccountValue(account),
    has_quota: hasQuota, quota_vendor: quotaVendor,
        status: hasQuota ? 'Enabled · quota' : 'Enabled · usage only',
        requests: requests, failed: failed, canceled: canceled,
    total_tokens: totalTokens, input_tokens: input, output_tokens: output, cache_read_tokens: cacheRead,
    cost: cost, cost_known: costKnown, cost_defined: costDefined
  };
}

// Built-in CommandCode/Codex quota tiles + generic usage-only endpoint rows.
// Only CommandCode/Codex are quota-backed (2 quota tiles); Joe AI, OpenRouter,
// and Opencode are generic usage-only activity tiles. Idle is active but has
// no activity, so it appears only in the table.
const ACTIVITY_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
ACTIVITY_FIXTURE.windows = [
  { vendor: 'CommandCode', window: 'weekly', used: 40, capacity: 100, reported: 2, accounts: 2, tightest_remaining: 60, cooldown_accounts: 0 },
  { vendor: 'CommandCode', window: '5h', used: 5, capacity: 500, reported: 2, accounts: 2, tightest_remaining: 99, cooldown_accounts: 0 },
  { vendor: 'Codex', window: 'monthly', used: 10, capacity: 100, reported: 3, accounts: 3, tightest_remaining: 90, cooldown_accounts: 0 },
  { vendor: 'Codex', window: '5h', used: 50, capacity: 100, reported: 3, accounts: 3, tightest_remaining: 50, cooldown_accounts: 0 }
];
ACTIVITY_FIXTURE.endpoint_activity = [
  activityRow('Joe AI · cc.joeai.live', 'Joe AI', 'openai-compatible-joe ai', 'cc.joeai.live', 'joe-1', 'acct-joe', false, '', 622, 3, 0, 120000, 30000, 20000, 10000, 1.25, true, true),
  activityRow('OpenRouter · openrouter.ai', 'OpenRouter', 'openai-compatible-openrouter', 'openrouter.ai', 'or-1', 'acct-or', false, '', 40, 0, 0, 5000, 1000, 500, 500, 0, true, true),
  activityRow('CCD1 · api.commandcode.ai', 'CCD1', 'openai-compatible-ccd1', 'api.commandcode.ai', 'ccd-1', 'acct-ccd', true, 'CommandCode', 80, 1, 0, 9000, 2000, 1000, 1000, 0.5, true, true),
  activityRow('Codex · 70a80745bb07b663', 'Codex', 'codex', '', '70a80745bb07b663', 'acct-codex', true, 'Codex', 120, 2, 0, 20000, 5000, 3000, 2000, 0.75, true, true),
  activityRow('Opencode · opencode.example', 'Opencode', 'openai-compatible-opencode', 'opencode.example', 'opencode-1', 'acct-oc', false, '', 30, 0, 0, 3000, 500, 2000, 500, 0.2, true, true),
  activityRow('Idle · example.test', 'Idle', 'openai-compatible-idle', 'example.test', 'idle-1', 'acct-idle', false, '', 0, 0, 0, 0, 0, 0, 0, null, false, false)
];

// Removing Joe AI, CCD1, Opencode (and the CommandCode pool) simulates a
// refresh after those endpoints disconnect; OpenRouter and Codex remain.
const DISCONNECT_FIXTURE = JSON.parse(JSON.stringify(ACTIVITY_FIXTURE));
DISCONNECT_FIXTURE.windows = DISCONNECT_FIXTURE.windows.filter((w) => w.vendor !== 'CommandCode' && w.vendor !== 'Opencode');
DISCONNECT_FIXTURE.endpoint_activity = DISCONNECT_FIXTURE.endpoint_activity.filter((e) => e.provider !== 'openai-compatible-joe ai' && e.provider !== 'openai-compatible-ccd1' && e.provider !== 'openai-compatible-opencode');
// Active endpoint rows omitted by the shared cap: activity tiles must mark
// their sums partial instead of presenting capped totals as complete.
const TRUNCATED_ACTIVITY_FIXTURE = JSON.parse(JSON.stringify(ACTIVITY_FIXTURE));
TRUNCATED_ACTIVITY_FIXTURE.endpoint_activity_truncated = 7;


// Prototype/delimiter provider keys must stay distinct and aggregate per
// provider (P|Q has two auths -> one activity tile with 20 requests).
const COLLISION_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
COLLISION_FIXTURE.endpoint_activity = [
  activityRow('Proto · p.example', 'Proto', '__proto__', 'p.example', 'a1', 'acct-1', false, '', 1, 0, 0, 10, 1, 0, 1, 0, true, true),
  activityRow('Constructor · c.example', 'Constructor', 'constructor', 'c.example', 'a2', 'acct-2', false, '', 2, 0, 0, 20, 2, 0, 2, 0, true, true),
  activityRow('P Q · pq.example', 'P Q', 'P|Q', 'pq.example', 'a3', 'acct-3', false, '', 4, 0, 0, 40, 4, 0, 4, 0, true, true),
  activityRow('P · p.example', 'P', 'P', 'p.example', 'a4', 'acct-4', false, '', 8, 0, 0, 80, 8, 0, 8, 0, true, true),
  activityRow('P Q Again · pq.example', 'P Q Again', 'P|Q', 'pq.example', 'a5', 'acct-5', false, '', 16, 0, 0, 160, 16, 0, 16, 0, true, true)
];

// Same-name generic groups on different hosts: all are usage-only in Release A
// and each activity row/tile keeps its own host and opaque endpoint_id.
const SAME_NAME_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
SAME_NAME_FIXTURE.windows = [];
SAME_NAME_FIXTURE.endpoint_activity = [
  activityRow('Same · a.example', 'Same', 'openai-compatible-same', 'a.example', 'same-a', 'acct-a', false, '', 10, 0, 0, 1100, 1000, 100, 0, 0, true, true),
  activityRow('Same · b.example', 'Same', 'openai-compatible-same', 'b.example', 'same-b', 'acct-b', false, '', 20, 0, 0, 2200, 2000, 200, 0, 0, true, true),
  activityRow('Same · c.example', 'Same', 'openai-compatible-same', 'c.example', 'same-c', 'acct-c', false, '', 3, 0, 0, 300, 200, 100, 0, 0, true, true),
  activityRow('Same · d.example', 'Same', 'openai-compatible-same', 'd.example', 'same-d', 'acct-d', false, '', 4, 0, 0, 400, 300, 100, 0, 0, true, true)
];

// A generic group named Codex is usage-only in Release A and must not merge
// with the built-in Codex quota pool/tile.
const CODEX_COLLISION_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
CODEX_COLLISION_FIXTURE.windows = [
  { vendor: 'Codex', window: 'monthly', used: 10, capacity: 100, reported: 1, accounts: 1, tightest_remaining: 90, cooldown_accounts: 0 }
];
CODEX_COLLISION_FIXTURE.endpoint_activity = [
  activityRow('Codex', 'Codex', 'codex', '', 'codex-1', 'acct-codex', true, 'Codex', 120, 0, 0, 12000, 10000, 2000, 0, 0, true, true),
  activityRow('Codex · codex-generic.example', 'Codex', 'openai-compatible-codex', 'codex-generic.example', 'codex-gen-1', 'acct-gen', false, '', 80, 0, 0, 8000, 6000, 2000, 0, 0, true, true)
];

// Missing-window fixture: Codex reports only 5h (weekly absent) and
// CommandCode reports 5h + weekly (monthly absent). Built-in matrix columns
// stay visible as explicit Not reported cells; no missing-window percentage or
// capacity is fabricated, and summary tiles keep only reported windows.
const MISSING_WINDOW_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
MISSING_WINDOW_FIXTURE.windows = [
  { vendor: 'Codex', window: '5h', used: 25, capacity: 100, reported: 1, accounts: 1, tightest_remaining: 75, cooldown_accounts: 0 },
  { vendor: 'CommandCode', window: '5h', used: 10, capacity: 100, reported: 2, accounts: 2, tightest_remaining: 90, cooldown_accounts: 0 },
  { vendor: 'CommandCode', window: 'weekly', used: 30, capacity: 100, reported: 2, accounts: 2, tightest_remaining: 70, cooldown_accounts: 0 }
];

// Present-but-unreported longer-window fixture: monthly rows exist with zero
// reporting (one with capacity 0, one with nonzero capacity) while shorter
// 5h/weekly readings are reported. Summary tiles must filter unrenderable
// windows before duration ranking; matrix cells for those rows are Not reported.
const UNREPORTED_LONGER_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
UNREPORTED_LONGER_FIXTURE.windows = [
  { vendor: 'Codex', window: '5h', used: 20, capacity: 100, reported: 1, accounts: 1, tightest_remaining: 80, cooldown_accounts: 0 },
  { vendor: 'Codex', window: 'monthly', used: 0, capacity: 100, reported: 0, accounts: 1, tightest_remaining: 0, cooldown_accounts: 0 },
  { vendor: 'CommandCode', window: 'weekly', used: 40, capacity: 100, reported: 2, accounts: 2, tightest_remaining: 60, cooldown_accounts: 0 },
  { vendor: 'CommandCode', window: 'monthly', used: 0, capacity: 0, reported: 0, accounts: 2, tightest_remaining: 0, cooldown_accounts: 0 }
];

// Built-in CommandCode pool with mixed successful/failed credentials: only
// the reporting auth is quota-backed; the failed auth stays usage-only in the
// activity table while the pool window keeps both accounts.
const MIXED_AUTH_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
MIXED_AUTH_FIXTURE.windows = [
  { vendor: 'CommandCode', window: 'weekly', used: 10, capacity: 100, reported: 1, accounts: 2, tightest_remaining: 90, cooldown_accounts: 0 }
];
MIXED_AUTH_FIXTURE.endpoint_activity = [
  activityRow('CCPool · c.example', 'CCPool', 'openai-compatible-ccpool', 'c.example', 'oc-good', 'acct-good', true, 'CommandCode', 100, 0, 0, 1000, 800, 200, 0, 0.9, true, false),
  activityRow('CCPool · c.example', 'CCPool', 'openai-compatible-ccpool', 'c.example', 'oc-bad', 'acct-bad', false, '', 200, 0, 0, 2000, 1600, 400, 0, 0.4, true, false),
  activityRow('CCPool · c.example', 'CCPool', 'openai-compatible-ccpool', 'c.example', 'oc-idle', 'acct-idle', true, 'CommandCode', 0, 0, 0, 0, 0, 0, 0, null, false, false)
];

// Ordinary non-mixed underpriced activity cards at narrow two-column width:
// the visible pricing warning/explanation must wrap inside auto-height cards
// instead of clipping in a fixed-height ellipsized footer.
const UNDERDEFINED_ACTIVITY_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
UNDERDEFINED_ACTIVITY_FIXTURE.endpoint_activity = [
  activityRow('Pricing A · a.example', 'Pricing A', 'openai-compatible-pricing-a', 'a.example', 'pricing-a', 'acct-pricing-a', false, '', 40, 0, 0, 4000, 3000, 1000, 0, 0.4, true, false),
  activityRow('Pricing B · b.example', 'Pricing B', 'openai-compatible-pricing-b', 'b.example', 'pricing-b', 'acct-pricing-b', false, '', 20, 0, 0, 2000, 1500, 500, 0, 0.2, true, false)
];

// Keyed identifier consumer fixture: production-shaped ep-/cred-/account
// 32-hex process-local IDs. The view must render them opaquely and treat a
// rotated payload as a fresh view with no persisted ID mapping.
const KEYED_ACCOUNT = '11111111111111111111111111111111';
const KEYED_ENDPOINT_ID = 'ep-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';
const KEYED_CONSUMER_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
KEYED_CONSUMER_FIXTURE.windows = [];
KEYED_CONSUMER_FIXTURE.summary = Object.assign({}, FIXTURE.summary, { requests: 30, failed: 0, total_tokens: 3000, input_tokens: 2300, output_tokens: 700, cache_read_tokens: 0 });
KEYED_CONSUMER_FIXTURE.accounts = [Object.assign({}, FIXTURE.accounts[0], { provider: 'keyed-provider', account: KEYED_ACCOUNT, requests: 30, failed: 0, total_tokens: 3000, input_tokens: 2300, output_tokens: 700, cache_read_tokens: 0 })];
KEYED_CONSUMER_FIXTURE.models = [Object.assign({}, FIXTURE.models[0], { provider: 'keyed-provider', requests: 30, failed: 0, total_tokens: 3000, input_tokens: 2300, output_tokens: 700 })];
KEYED_CONSUMER_FIXTURE.endpoint_activity = [
  activityRow('Keyed · a.example', 'Keyed', 'openai-compatible-keyed', 'a.example', 'keyed-auth-a', KEYED_ACCOUNT, false, '', 20, 0, 0, 2000, 1500, 500, 0, 1.0, true, true, KEYED_ENDPOINT_ID),
  activityRow('Keyed · a.example', 'Keyed', 'openai-compatible-keyed', 'a.example', 'keyed-auth-b', KEYED_ACCOUNT, false, '', 10, 0, 0, 1000, 800, 200, 0, 0.5, true, true, KEYED_ENDPOINT_ID)
];
function rotateKeyedPayload(fx) {
  const c = JSON.parse(JSON.stringify(fx));
  const bump = (s) => s.replace(/[0-9a-f]/g, (ch) => ((parseInt(ch, 16) + 5) % 16).toString(16));
  c.accounts.forEach((a) => { if (/^[0-9a-f]{32}$/.test(a.account)) a.account = bump(a.account); });
  c.endpoint_activity.forEach((e) => {
    if (/^ep-[0-9a-f]{32}$/.test(e.endpoint_id)) e.endpoint_id = 'ep-' + bump(e.endpoint_id.slice(3));
    if (/^cred-[0-9a-f]{32}$/.test(e.credential_id)) e.credential_id = 'cred-' + bump(e.credential_id.slice(5));
    if (/^[0-9a-f]{32}$/.test(e.account)) e.account = bump(e.account);
  });
  return c;
}
const ROTATED_KEYED_CONSUMER_FIXTURE = rotateKeyedPayload(KEYED_CONSUMER_FIXTURE);
const LEGACY_UNKEYED_CONSUMER_FIXTURE = JSON.parse(JSON.stringify(KEYED_CONSUMER_FIXTURE));
delete LEGACY_UNKEYED_CONSUMER_FIXTURE.endpoint_activity[0].endpoint_id;
delete LEGACY_UNKEYED_CONSUMER_FIXTURE.endpoint_activity[0].credential_id;
LEGACY_UNKEYED_CONSUMER_FIXTURE.endpoint_activity[0].auth_index = 'deadbeefcafebabe';
LEGACY_UNKEYED_CONSUMER_FIXTURE.endpoint_activity[0].account = 'a1b2c3d4';
LEGACY_UNKEYED_CONSUMER_FIXTURE.accounts[0].account = 'a1b2c3d4';

function cloneKeyedConsumerFixture() { return JSON.parse(JSON.stringify(KEYED_CONSUMER_FIXTURE)); }
const VALID_KEYED_EDGE_FIXTURE = cloneKeyedConsumerFixture();
VALID_KEYED_EDGE_FIXTURE.endpoint_activity[0].endpoint_discriminator = '';
VALID_KEYED_EDGE_FIXTURE.endpoint_activity[1].account = 'Unattributed';
VALID_KEYED_EDGE_FIXTURE.endpoint_activity[1].credential_id = '';
VALID_KEYED_EDGE_FIXTURE.accounts[0].account = 'Unattributed';
const INVALID_KEYED_FIELD_FIXTURES = {};
INVALID_KEYED_FIELD_FIXTURES.badEndpointId = cloneKeyedConsumerFixture();
INVALID_KEYED_FIELD_FIXTURES.badEndpointId.endpoint_activity[0].endpoint_id = 'ep-0123456789abcdef01234567';
INVALID_KEYED_FIELD_FIXTURES.badCredentialId = cloneKeyedConsumerFixture();
INVALID_KEYED_FIELD_FIXTURES.badCredentialId.endpoint_activity[0].credential_id = 'cred-0123456789abcdef01234567';
INVALID_KEYED_FIELD_FIXTURES.badDiscriminator = cloneKeyedConsumerFixture();
INVALID_KEYED_FIELD_FIXTURES.badDiscriminator.endpoint_activity[0].endpoint_discriminator = 'ep-deadbeefcafebabe';
INVALID_KEYED_FIELD_FIXTURES.oldEightHexAccount = cloneKeyedConsumerFixture();
INVALID_KEYED_FIELD_FIXTURES.oldEightHexAccount.endpoint_activity[0].account = 'a1b2c3d4';
INVALID_KEYED_FIELD_FIXTURES.oldEightHexAccountTable = cloneKeyedConsumerFixture();
INVALID_KEYED_FIELD_FIXTURES.oldEightHexAccountTable.accounts[0].account = 'a1b2c3d4';
INVALID_KEYED_FIELD_FIXTURES.legacyAuthIndexAlias = cloneKeyedConsumerFixture();
INVALID_KEYED_FIELD_FIXTURES.legacyAuthIndexAlias.endpoint_activity[0].auth_index = 'deadbeefcafebabe';

// Unavailable endpoint activity (missing/broken history DB): configured rows
// keep labels/keyed IDs/quota metadata, but their raw zero counts are unknown
// and must render as — in the Active endpoints table; no zero activity tiles.
const UNAVAILABLE_MISSING_HISTORY_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
UNAVAILABLE_MISSING_HISTORY_FIXTURE.summary = null;
UNAVAILABLE_MISSING_HISTORY_FIXTURE.accounts = [];
UNAVAILABLE_MISSING_HISTORY_FIXTURE.models = [];
UNAVAILABLE_MISSING_HISTORY_FIXTURE.endpoint_activity = [
  activityRow('Idle generic · idle.example', 'Idle Generic', 'openai-compatible-idle', 'idle.example', 'idle-generic', 'acct-idle-generic', false, '', 0, 0, 0, 0, 0, 0, 0, null, false, false),
  activityRow('Quota idle · quota.example', 'Quota Idle', 'openai-compatible-quota-idle', 'quota.example', 'idle-quota', 'acct-idle-quota', true, 'CommandCode', 0, 0, 0, 0, 0, 0, 0, null, false, false)
];
UNAVAILABLE_MISSING_HISTORY_FIXTURE.endpoint_activity_truncated = 0;
UNAVAILABLE_MISSING_HISTORY_FIXTURE.endpoint_activity_unavailable = true;
UNAVAILABLE_MISSING_HISTORY_FIXTURE.issues = [
  { severity: 'warn', message: 'EasyCPA request history is unavailable. Quota data is unaffected.' },
  { severity: 'warn', message: 'Endpoint activity is unavailable for this range. Quota data is unaffected.' }
];

// Overlay failure/timeout: summary/accounts/models/windows/truncation survive,
// but zero-endpoint rows are unavailable (not verified idle), even alongside
// nonzero summary usage.
const UNAVAILABLE_OVERLAY_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
UNAVAILABLE_OVERLAY_FIXTURE.endpoint_activity = [
  activityRow('Overlay Idle · overlay.example', 'Overlay Idle', 'openai-compatible-overlay', 'overlay.example', 'overlay-idle', 'acct-overlay-idle', false, '', 0, 0, 0, 0, 0, 0, 0, null, false, false),
  activityRow('Overlay Quota · overlay-quota.example', 'Overlay Quota', 'openai-compatible-overlay-q', 'overlay-quota.example', 'overlay-quota', 'acct-overlay-quota', true, 'Codex', 0, 0, 0, 0, 0, 0, 0, null, false, false)
];
UNAVAILABLE_OVERLAY_FIXTURE.endpoint_activity_truncated = 4;
UNAVAILABLE_OVERLAY_FIXTURE.endpoint_activity_unavailable = true;
UNAVAILABLE_OVERLAY_FIXTURE.issues = [
  { severity: 'warn', message: 'Endpoint activity is unavailable for this range. Quota data is unaffected.' }
];

// Healthy idle configured endpoint: overlay succeeded, unavailable=false, so
// ordinary numeric zero activity and — quota placeholders render normally.
const HEALTHY_IDLE_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
HEALTHY_IDLE_FIXTURE.endpoint_activity = [
  activityRow('Healthy Idle · healthy.example', 'Healthy Idle', 'openai-compatible-healthy-idle', 'healthy.example', 'healthy-idle', 'acct-healthy-idle', false, '', 0, 0, 0, 0, 0, 0, 0, null, false, false)
];
HEALTHY_IDLE_FIXTURE.endpoint_activity_truncated = 0;
HEALTHY_IDLE_FIXTURE.endpoint_activity_unavailable = false;
HEALTHY_IDLE_FIXTURE.issues = [];

// Same display name, provider and hostname but distinct configured endpoints
// (different ports/base paths): opaque credential-free keyed endpoint
// discriminators (HMAC of the full non-userinfo canonical base identity; raw
// path text is never rendered) and opaque endpoint_id keep separate
// tiles/table rows with identical consistent labels and unmerged
// requests/tokens/cost.
const SAME_HOST_ENDPOINT_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
SAME_HOST_ENDPOINT_FIXTURE.endpoint_activity = [
  activityRow('Same · same.example · ep-3073eb440ac741f40000000000000000', 'Same', 'openai-compatible-same', 'same.example', 'same-port-a', 'acct-port-a', false, '', 5, 0, 0, 500, 400, 100, 0, 1.5, true, true, 'ep-port-8000', 'ep-3073eb440ac741f40000000000000000'),
  activityRow('Same · same.example · ep-6cafadf9de1224eb0000000000000000', 'Same', 'openai-compatible-same', 'same.example', 'same-port-b', 'acct-port-b', false, '', 7, 0, 0, 700, 600, 100, 0, 2.5, true, true, 'ep-port-9000', 'ep-6cafadf9de1224eb0000000000000000'),
  activityRow('Same · same.example · ep-261de182e58ec36c0000000000000000', 'Same', 'openai-compatible-same', 'same.example', 'same-path-a', 'acct-path-a', false, '', 11, 0, 0, 1100, 900, 200, 0, 3, true, true, 'ep-path-a', 'ep-261de182e58ec36c0000000000000000'),
  activityRow('Same · same.example · ep-1e4a3f1fcd6341650000000000000000', 'Same', 'openai-compatible-same', 'same.example', 'same-path-b', 'acct-path-b', false, '', 13, 0, 0, 1300, 1000, 300, 0, 4, true, true, 'ep-path-b', 'ep-1e4a3f1fcd6341650000000000000000')
];

// Standard /v1 vs /provider/v1 same-name/same-host collision: backend
// disambiguates with keyed opaque IDs; the view must consume the exact same
// final endpoint labels for tiles and table rows, never raw path text.
const STANDARD_COLLISION_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
STANDARD_COLLISION_FIXTURE.windows = [];
STANDARD_COLLISION_FIXTURE.endpoint_activity = [
  activityRow('Collide · collide.example · ep-11111111111111111111111111111111', 'Collide', 'openai-compatible-collide', 'collide.example', 'collide-v1-auth', 'acct-v1', false, '', 9, 0, 0, 900, 800, 100, 0, 1.25, true, true, 'ep-collide-v1-id', 'ep-11111111111111111111111111111111'),
  activityRow('Collide · collide.example · ep-22222222222222222222222222222222', 'Collide', 'openai-compatible-collide', 'collide.example', 'collide-provider-auth', 'acct-provider', false, '', 17, 0, 0, 1700, 1500, 200, 0, 2.5, true, true, 'ep-collide-provider-id', 'ep-22222222222222222222222222222222')
];
const STANDARD_COLLISION_LABELS = [
  'Collide · collide.example · ep-11111111111111111111111111111111',
  'Collide · collide.example · ep-22222222222222222222222222222222'
];

// Combined-set label regressions: configured built-in codex + retained
// history-only Codex share the canonical human name "Codex" but are distinct
// identities, so both final labels carry backend keyed suffixes and totals
// stay separate. Same-identity Pool/pool names canonicalize to one label.
const CODEX_HISTORY_LABEL_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
CODEX_HISTORY_LABEL_FIXTURE.windows = [];
CODEX_HISTORY_LABEL_FIXTURE.endpoint_activity = [
  activityRow('Codex · ep-33333333333333333333333333333333', 'Codex', 'codex', '', 'codex-config-auth', 'acct-codex-config', false, '', 3, 0, 0, 330, 300, 30, 0, 0, true, true, 'ep-33333333333333333333333333333333', 'ep-33333333333333333333333333333333'),
  activityRow('Codex · ep-44444444444444444444444444444444', 'Codex', 'Codex', '', 'codex-history-auth', 'acct-codex-history', false, '', 7, 0, 0, 770, 700, 70, 0, 0, true, true, 'ep-44444444444444444444444444444444', 'ep-44444444444444444444444444444444')
];
const CODEX_HISTORY_LABELS = [
  'Codex · ep-33333333333333333333333333333333',
  'Codex · ep-44444444444444444444444444444444'
];

const POOL_CANONICAL_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
POOL_CANONICAL_FIXTURE.windows = [];
POOL_CANONICAL_FIXTURE.endpoint_activity = [
  activityRow('Pool · pool.example', 'Pool', 'openai-compatible-pool', 'pool.example', 'pool-auth-a', 'acct-pool-a', false, '', 100, 0, 0, 1100, 1000, 100, 0, 0, true, true, 'ep-55555555555555555555555555555555', ''),
  activityRow('Pool · pool.example', 'Pool', 'openai-compatible-pool', 'pool.example', 'pool-auth-b', 'acct-pool-b', false, '', 200, 0, 0, 2200, 2000, 200, 0, 0, true, true, 'ep-55555555555555555555555555555555', '')
];

// Backend canonicalization registers hostname case variants (Pool.Example vs
// pool.example) under one endpoint_id with a single lowercased canonical host
// and one final label. This wire payload carries the raw hostname case
// variants for two distinct credentials while the final endpoint labels are
// the canonical backend output: the browser regression checks that tiles use
// that exact final label as both Active endpoint rows (never reconstructing a
// label from the host field), totals stay separate, and no raw hostname
// casing/path/secret/auth_index leaks into the rendered page.
const POOL_HOST_CASE_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
POOL_HOST_CASE_FIXTURE.windows = [];
POOL_HOST_CASE_FIXTURE.endpoint_activity = [
  activityRow('Pool · pool.example', 'Pool', 'openai-compatible-pool', 'Pool.Example', 'pool-host-case-auth-a', 'acct-host-case-a', false, '', 110, 0, 0, 11000, 10000, 1000, 0, 0.55, true, true, 'ep-88888888888888888888888888888888', ''),
  activityRow('Pool · pool.example', 'Pool', 'openai-compatible-pool', 'pool.example', 'pool-host-case-auth-b', 'acct-host-case-b', false, '', 220, 0, 0, 22000, 20000, 2000, 0, 1.1, true, true, 'ep-88888888888888888888888888888888', '')
];

// Rich distinct before/after payloads for the late-commit rollback test: every
// section (summary, quota/activity tiles, quota windows, accounts, models,
// issues, routes, legacy endpoints, active endpoint rows and period) is
// nonempty and differs between the two payloads.
const ROLLBACK_BEFORE = {
  summary: { requests: 41, failed: 1, canceled: 0, total_tokens: 4100, input_tokens: 3100, output_tokens: 1000, cache_read_tokens: 500, cache_creation_tokens: 0, success_rate: 97.6, cache_hit_rate: 12.2 },
  windows: [
    { vendor: 'CommandCode', window: 'weekly', used: 41, capacity: 100, reported: 2, accounts: 2, tightest_remaining: 59, cooldown_accounts: 0 },
    { vendor: 'Codex', window: 'monthly', used: 12, capacity: 100, reported: 2, accounts: 2, tightest_remaining: 88, cooldown_accounts: 1 }
  ],
  accounts: [
    { provider: 'openai-compatible-before', account: fixtureAccountValue('acct-before-one'), requests: 41, failed: 1, canceled: 0, total_tokens: 4100, input_tokens: 3100, output_tokens: 1000, cache_read_tokens: 500, cache_creation_tokens: 0, success_rate: 97.6, cache_hit_rate: 12.2, cost: 0.5, cost_known: true, cost_defined: true },
    { provider: 'openai-compatible-before', account: fixtureAccountValue('acct-before-two'), requests: 12, failed: 0, canceled: 0, total_tokens: 1200, input_tokens: 1000, output_tokens: 200, cache_read_tokens: 0, cache_creation_tokens: 0, success_rate: 100, cache_hit_rate: 0, cost: 0.2, cost_known: true, cost_defined: true }
  ],
  models: [
    { model: 'before-model-alpha', provider: 'openai-compatible-before', requests: 41, failed: 1, canceled: 0, total_tokens: 4100, input_tokens: 3100, output_tokens: 1000, cache_read_tokens: 500, cache_creation_tokens: 0, reasoning_tokens: 0, gen_latency_ms: 4100, gen_output_tokens: 1000, ttft_ms_sum: 205, ttft_rows: 41, success_rate: 97.6, cache_hit_rate: 12.2, output_tok_s: 50, avg_ttft_ms: 5, cost: 0.5, cost_known: true, cost_defined: true },
    { model: 'before-model-beta', provider: 'openai-compatible-before', requests: 12, failed: 0, canceled: 0, total_tokens: 1200, input_tokens: 1000, output_tokens: 200, cache_read_tokens: 0, cache_creation_tokens: 0, reasoning_tokens: 0, gen_latency_ms: 1200, gen_output_tokens: 200, ttft_ms_sum: 36, ttft_rows: 12, success_rate: 100, cache_hit_rate: 0, output_tok_s: 40, avg_ttft_ms: 3, cost: 0.2, cost_known: true, cost_defined: true }
  ],
  issues: [
    { severity: 'warn', message: 'Before rollback warning alpha' },
    { severity: 'bad', message: 'Before rollback warning beta' }
  ],
  routes: [
    { endpoint: 'GET /before/route-one', status: 'Before access one' },
    { endpoint: 'POST /before/route-two', status: 'Before access two' }
  ],
  endpoints: [
    { endpoint: 'GET /before/route-one', status: 'Before access one' },
    { endpoint: 'Before Upstream · before.example', status: 'Enabled upstream' }
  ],
  endpoint_activity: [
    activityRow('Before Generic · before.example', 'Before Generic', 'openai-compatible-before', 'before.example', 'before-cred-a', 'acct-before-one', false, '', 41, 1, 0, 4100, 3100, 1000, 500, 0.4, true, true, 'ep-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', ''),
    activityRow('Before Other · other.example', 'Before Other', 'openai-compatible-before', 'other.example', 'before-cred-b', 'acct-before-two', false, '', 12, 0, 0, 1200, 1000, 200, 0, 0.2, true, true, 'ep-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', ''),
    activityRow('Before Quota · quota.example', 'Before Quota', 'openai-compatible-before-q', 'quota.example', 'before-cred-c', 'acct-before-two', true, 'CommandCode', 12, 0, 0, 1200, 1000, 200, 0, 0.2, true, true, 'ep-cccccccccccccccccccccccccccccccc', '')
  ],
  endpoint_activity_truncated: 0,
  endpoint_activity_unavailable: false,
  period: '1d', history_start: '2024-12-10T10:40:00Z', history_latest: '2024-12-12T10:40:00Z'
};

const ROLLBACK_AFTER = {
  summary: { requests: 777, failed: 2, canceled: 1, total_tokens: 7777, input_tokens: 5000, output_tokens: 2777, cache_read_tokens: 1000, cache_creation_tokens: 77, success_rate: 96.8, cache_hit_rate: 13.4 },
  windows: [
    { vendor: 'CommandCode', window: 'monthly', used: 90, capacity: 100, reported: 1, accounts: 2, tightest_remaining: 10, cooldown_accounts: 1 },
    { vendor: 'Codex', window: 'weekly', used: 80, capacity: 100, reported: 1, accounts: 2, tightest_remaining: 20, cooldown_accounts: 0 }
  ],
  accounts: [
    { provider: 'openai-compatible-after', account: fixtureAccountValue('acct-after-one'), requests: 777, failed: 2, canceled: 1, total_tokens: 7777, input_tokens: 5000, output_tokens: 2777, cache_read_tokens: 1000, cache_creation_tokens: 77, success_rate: 96.8, cache_hit_rate: 13.4, cost: 7.77, cost_known: true, cost_defined: true }
  ],
  models: [
    { model: 'after-model-gamma', provider: 'openai-compatible-after', requests: 777, failed: 2, canceled: 1, total_tokens: 7777, input_tokens: 5000, output_tokens: 2777, cache_read_tokens: 1000, cache_creation_tokens: 77, reasoning_tokens: 0, gen_latency_ms: 7777, gen_output_tokens: 2777, ttft_ms_sum: 1555, ttft_rows: 777, success_rate: 96.8, cache_hit_rate: 13.4, output_tok_s: 60, avg_ttft_ms: 2, cost: 7.77, cost_known: true, cost_defined: true }
  ],
  issues: [
    { severity: 'bad', message: 'After late commit warning gamma' }
  ],
  routes: [
    { endpoint: 'GET /after/route-one', status: 'After access one' }
  ],
  endpoints: [
    { endpoint: 'GET /after/route-one', status: 'After access one' },
    { endpoint: 'After Upstream · after.example', status: 'Enabled upstream' }
  ],
  endpoint_activity: [
    activityRow('After Generic · after.example', 'After Generic', 'openai-compatible-after', 'after.example', 'after-cred-a', 'acct-after-one', false, '', 777, 2, 1, 7777, 5000, 2777, 1000, 7.77, true, true, 'ep-dddddddddddddddddddddddddddddddd', ''),
    activityRow('After Quota · after.example', 'After Quota', 'openai-compatible-after-q', 'after.example', 'after-cred-b', 'acct-after-one', true, 'Codex', 88, 0, 0, 8800, 7000, 1800, 0, 1.5, true, true, 'ep-eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee', '')
  ],
  endpoint_activity_truncated: 0,
  endpoint_activity_unavailable: false,
  period: 'all', history_start: '2024-12-11T10:40:00Z', history_latest: '2024-12-13T10:40:00Z'
};

const NARROW_DISCRIMINATOR_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
NARROW_DISCRIMINATOR_FIXTURE.windows = [];
NARROW_DISCRIMINATOR_FIXTURE.endpoint_activity = [
  activityRow('Very Long Shared Endpoint Prefix Name · long-shared-host.example · ep-66666666666666666666666666666666', 'Very Long Shared Endpoint Prefix Name', 'openai-compatible-narrow', 'long-shared-host.example', 'narrow-auth-a', 'acct-narrow-a', false, '', 5, 0, 0, 500, 400, 100, 0, 0, true, true, 'ep-66666666666666666666666666666666', 'ep-66666666666666666666666666666666'),
  activityRow('Very Long Shared Endpoint Prefix Name · long-shared-host.example · ep-77777777777777777777777777777777', 'Very Long Shared Endpoint Prefix Name', 'openai-compatible-narrow', 'long-shared-host.example', 'narrow-auth-b', 'acct-narrow-b', false, '', 7, 0, 0, 700, 600, 100, 0, 0, true, true, 'ep-77777777777777777777777777777777', 'ep-77777777777777777777777777777777')
];

// Security/collision regression fixture: path bases can contain dummy secret
// credentials and raw forms like /foo/bar vs /foo-bar normalize similarly in
// old display code. The view must render only opaque ep-<hash> discriminators
// identically in tiles and Active endpoints rows, never raw path/secret text.
// Actual hashes correspond to:
//   https://same.example/provider/v1/sk-dum...path -> ep-ed325ffafc31197a0000000000000000
//   https://same.example/foo/bar                  -> ep-9b504c7b483602e60000000000000000
//   https://same.example/foo-bar                  -> ep-d8e7a526149f99e20000000000000000
const DISCRIMINATOR_SECRET_FIXTURE = JSON.parse(JSON.stringify(FIXTURE));
DISCRIMINATOR_SECRET_FIXTURE.windows = [];
DISCRIMINATOR_SECRET_FIXTURE.endpoint_activity = [
  activityRow('Secret · same.example · ep-ed325ffafc31197a0000000000000000', 'Secret', 'openai-compatible-secret', 'same.example', 'secret-path-auth', 'acct-secret-path', false, '', 4, 0, 0, 400, 300, 100, 0, 1.25, true, true, 'ep-row-secret-path', 'ep-ed325ffafc31197a0000000000000000'),
  activityRow('SamePaths · same.example · ep-9b504c7b483602e60000000000000000', 'SamePaths', 'openai-compatible-samepaths', 'same.example', 'path-slash-auth', 'acct-slash', false, '', 17, 0, 0, 1700, 1400, 300, 0, 3.25, true, true, 'ep-row-foo-slash', 'ep-9b504c7b483602e60000000000000000'),
  activityRow('SamePaths · same.example · ep-d8e7a526149f99e20000000000000000', 'SamePaths', 'openai-compatible-samepaths', 'same.example', 'path-dash-auth', 'acct-dash', false, '', 19, 0, 0, 1900, 1500, 400, 0, 4.5, true, true, 'ep-row-foo-dash', 'ep-d8e7a526149f99e20000000000000000')
];
const DISCRIMINATOR_SECRET_RAW_PATH = '/provider/v1/sk-dum...path';
const DISCRIMINATOR_COLLISION_RAW_PATHS = ['/foo/bar', '/foo-bar'];

// High-cardinality active endpoints: built-in quota plus 15 usage-only
// activity tiles (12 extra configured endpoints) forces desktop/mobile
// wrapping. Activity cards must keep a readable minimum track width and sit
// in their own wrapping grid so controls, requests/tokens and quota tiles are
// never squeezed or overlapped.
const HIGH_CARD_ACTIVITY_FIXTURE = JSON.parse(JSON.stringify(ACTIVITY_FIXTURE));
HIGH_CARD_ACTIVITY_FIXTURE.endpoint_activity = HIGH_CARD_ACTIVITY_FIXTURE.endpoint_activity.concat(
  Array.from({ length: 12 }, (_, idx) => {
    const i = idx + 1;
    return activityRow('Endpoint ' + i + ' · ep' + i + '.example', 'Endpoint ' + i, 'openai-compatible-ep' + i,
      'ep' + i + '.example', 'hc-' + i, 'acct-hc-' + i, false, '', 5 + i, 0, 0, 500 + i * 10,
      300 + i * 5, 100, 100, 0.12, true, true, 'ep-high-card-' + String(i).padStart(2, '0'));
  }));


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
  await page.evaluate((fx) => { window.__strictActivityFixture = JSON.parse(JSON.stringify(fx)); }, TRUNCATED_ACTIVITY_FIXTURE);
  await page.screenshot({ path: path.join(outDir, 'toolbar-desktop.png') });

  const dom = await page.evaluate(() => {
    const summary = document.getElementById('summary');
    const refresh = document.getElementById('refresh');
    const period = document.getElementById('period');
    const logout = document.getElementById('forget');
    const kids = Array.from(summary.children).flatMap((k) => getComputedStyle(k).display === 'contents' ? Array.from(k.children) : [k]);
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
      tileRects: Array.from(summary.children).flatMap((k) => getComputedStyle(k).display === 'contents' ? Array.from(k.children) : [k]).map((k) => { const b = k.getBoundingClientRect(); return [Math.round(b.left), Math.round(b.top), Math.round(b.width), Math.round(b.height)]; }),
      tileHeightsEven: Array.from(summary.children).flatMap((k) => getComputedStyle(k).display === 'contents' ? Array.from(k.children) : [k]).every((k) => Math.abs(k.getBoundingClientRect().height - rb.height) < 1),
      tileTopsEven: Array.from(summary.children).flatMap((k) => getComputedStyle(k).display === 'contents' ? Array.from(k.children) : [k]).every((k) => Math.abs(k.getBoundingClientRect().top - rb.top) < 1),
      allSquares: [refresh, period.closest('label'), logout].every((k) => { const b = k.getBoundingClientRect(); return Math.abs(b.width - b.height) < 2; }),
      statWidthsEven: Array.from(summary.querySelectorAll('.stat')).every((k, _, a) => Math.abs(k.getBoundingClientRect().width - a[0].getBoundingClientRect().width) < 1),
      tileOverflow: Array.from(summary.children).flatMap((k) => getComputedStyle(k).display === 'contents' ? Array.from(k.children) : [k]).map((k) => [k.id || k.className, k.scrollWidth, k.clientWidth, k.scrollHeight, k.clientHeight]),
      noTileOverflow: Array.from(summary.children).flatMap((k) => getComputedStyle(k).display === 'contents' ? Array.from(k.children) : [k]).every((k) => k.scrollWidth <= k.clientWidth + 1 && k.scrollHeight <= k.clientHeight + 1),
      labelOverflow: { sw: refresh.scrollWidth, cw: refresh.clientWidth, sh: refresh.scrollHeight, ch: refresh.clientHeight },
      labelRect: { top: lrect.top, bottom: lrect.bottom, left: lrect.left, right: lrect.right },
      tileRect: { top: rb.top, bottom: rb.bottom, left: rb.left, right: rb.right },
      labelInsideTile: lrect.left >= rb.left && lrect.right <= rb.right && lrect.top >= rb.top && lrect.bottom <= rb.bottom,
      logoutRightmost: kids[kids.length - 1] === logout,
      allFitsRow: Array.from(summary.children).flatMap((k) => getComputedStyle(k).display === 'contents' ? Array.from(k.children) : [k]).every((k) => { const b = k.getBoundingClientRect(); return b.left >= sb.left - 1 && b.right <= sb.right + 1; }),
      oneRow: Array.from(summary.children).flatMap((k) => getComputedStyle(k).display === 'contents' ? Array.from(k.children) : [k]).every((k) => Math.abs(k.getBoundingClientRect().top - rb.top) < 2),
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
  expect('desktop payload renders exact built-in quota values 71% and 71.8%', dom.weeklySuffixes.map((x) => x.value).join('|') === '71%|71.8%', JSON.stringify(dom.weeklySuffixes));
  expect('weekly labels carry no parenthetical and suffixes share percentage line right-aligned', dom.weeklySuffixes.every((x) => x.noLabelParen && /^\([^)]+\)$/.test(x.suffix) && x.sameLine && x.valueLeft && x.suffixRight && x.inside && x.whiteSpace === 'nowrap'), JSON.stringify(dom.weeklySuffixes));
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
      windows: [], accounts: [], models: [], issues: [], routes: [], endpoint_activity: [], endpoint_activity_truncated: 0, endpoint_activity_unavailable: false, period: 'all', history_start: null, history_latest: null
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
      const snap = () => JSON.stringify({
        requests: document.getElementById('requests').textContent,
        tokens: document.getElementById('tokens').textContent,
        quotaTiles: document.getElementById('quotaTiles').innerHTML,
        activityTiles: document.getElementById('activityTiles').innerHTML,
        endpoints: document.getElementById('endpointWrap').innerHTML,
      });
      const before = snap();
      window.fetch = mkFetch;
      document.getElementById('refresh').click();
      await new Promise(function (r) { setTimeout(r, 30); });
      return {
        refresh: document.getElementById('refresh').disabled,
        period: document.getElementById('period').disabled,
        status: document.getElementById('status').textContent,
        preserved: snap() === before,
        activityCount: document.querySelectorAll('#activityTiles .activity').length,
        activityWarnings: document.querySelectorAll('#activityTiles .activity-truncation-note').length,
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
    const badAccount = clone(); badAccount.accounts = [{ provider: 'example-provider' }];
    out.badAccountEntry = await clickRefresh(function () { return respond(badAccount); });
    const badModel = clone(); badModel.models = [{ model: 'm', provider: 'example-provider' }];
    out.badModelEntry = await clickRefresh(function () { return respond(badModel); });
    const badIssue = clone(); badIssue.issues = [{ severity: 'warn' }];
    out.badIssueEntry = await clickRefresh(function () { return respond(badIssue); });
    const badActivity = clone(); badActivity.endpoint_activity = [{ provider: 'x' }];
        out.badActivityEntry = await clickRefresh(function () { return respond(badActivity); });
        const badRoute = clone(); badRoute.routes = [{ endpoint: 'GET /v1/models' }];
        out.badRouteEntry = await clickRefresh(function () { return respond(badRoute); });
        // Strict endpoint_activity_truncated: with real activity rows present,
        // missing/fractional/negative/string/null/NaN/Infinity counts must be
        // rejected rather than rendering capped data as complete.
        const strictClone = function () { var c = JSON.parse(JSON.stringify(window.__strictActivityFixture)); c.period = 'all'; return c; };
        const missingTruncated = strictClone(); delete missingTruncated.endpoint_activity_truncated;
        out.missingActivityTruncated = await clickRefresh(function () { return respond(missingTruncated); });
        const fractionalTruncated = strictClone(); fractionalTruncated.endpoint_activity_truncated = 0.5;
        out.fractionalActivityTruncated = await clickRefresh(function () { return respond(fractionalTruncated); });
        const negativeTruncated = strictClone(); negativeTruncated.endpoint_activity_truncated = -1;
        out.negativeActivityTruncated = await clickRefresh(function () { return respond(negativeTruncated); });
        const stringTruncated = strictClone(); stringTruncated.endpoint_activity_truncated = '7';
        out.stringActivityTruncated = await clickRefresh(function () { return respond(stringTruncated); });
        const nullTruncated = strictClone(); nullTruncated.endpoint_activity_truncated = null;
        out.nullActivityTruncated = await clickRefresh(function () { return respond(nullTruncated); });
        const nanTruncated = strictClone(); nanTruncated.endpoint_activity_truncated = NaN;
        out.nanActivityTruncated = await clickRefresh(function () { return respond(nanTruncated); });
        const infinityTruncated = strictClone(); infinityTruncated.endpoint_activity_truncated = Infinity;
        out.infinityActivityTruncated = await clickRefresh(function () { return respond(infinityTruncated); });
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
  for (const name of ['badPeriod', 'badWindowEntry', 'badAccountEntry', 'badModelEntry', 'badIssueEntry', 'badActivityEntry', 'badRouteEntry', 'missingHistoryStart', 'missingHistoryLatest', 'summaryMissingCacheCreation', 'summaryMistypedCacheCreation']) {
    const r = errPaths[name];
    expect(name + ' rejected (unexpected response, controls restored)', r.refresh === false && r.period === false && r.status === 'Dashboard returned an unexpected response.', JSON.stringify(r));
  }
  for (const name of ['missingActivityTruncated', 'fractionalActivityTruncated', 'negativeActivityTruncated', 'stringActivityTruncated', 'nullActivityTruncated', 'nanActivityTruncated', 'infinityActivityTruncated']) {
    const r = errPaths[name];
    expect(name + ' rejected before render; prior valid data preserved and no capped activity rendered as complete', r.refresh === false && r.period === false && r.status === 'Dashboard returned an unexpected response.' && r.preserved === true && r.activityCount === 0 && r.activityWarnings === 0, JSON.stringify(r));
  }
  expect('HTTP 500 clears busy + errors', errPaths.http500.refresh === false && errPaths.http500.period === false && errPaths.http500.status === 'Dashboard request failed (500).', JSON.stringify(errPaths.http500));
  expect('network reject clears busy + errors', errPaths.network.refresh === false && errPaths.network.period === false && errPaths.network.status === 'Could not reach the dashboard service.', JSON.stringify(errPaths.network));
  expect('401 forgets key and reports rejection', /Key rejected/.test(errPaths.unauthorized.status) && errPaths.unauthorized.refresh === false && errPaths.unauthorized.period === false, JSON.stringify(errPaths.unauthorized));
  expect('401 locks the view', errPaths.afterAuth.loginVisible === true && errPaths.afterAuth.summaryHidden === true && errPaths.afterAuth.refresh === false && errPaths.afterAuth.period === false, JSON.stringify(errPaths.afterAuth));
  expect('re-unlock after 401 works and controls usable', errPaths.relocked.loginHidden === true && errPaths.relocked.summaryVisible === true && errPaths.relocked.refresh === false && errPaths.relocked.period === false && /Updated just now/.test(errPaths.relocked.status), JSON.stringify(errPaths.relocked));

  // Period safety: a failed switch or a response for another period must
  // not leave new selector text above old rendered totals.
  const periodSafety = await page.evaluate(async (rb) => {
    const p = document.getElementById('period');
    const out = {};
    const beforeFx = JSON.parse(JSON.stringify(rb.before));
    const afterFx = JSON.parse(JSON.stringify(rb.after));
    window.__validFixture = JSON.parse(JSON.stringify(beforeFx));
    // 1. Successful switch to 1d (rendered period becomes 1d with the rich
    // BEFORE payload: nonempty tiles/panels/activity).
    window.fetch = function (url) {
      window.__calls.push(String(url));
      var m = /[?&]period=([^&]+)/.exec(String(url));
      var o = JSON.parse(JSON.stringify(beforeFx));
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
    // 6. Late commit-phase failure AFTER every live section replacement has
    // mutated the page. Distinct rich BEFORE/AFTER payloads populate quota
    // tiles/windows, activity tiles, accounts, models, issues, routes/legacy
    // endpoints and active endpoint rows; the AFTER payload is selected as
    // period=all. Rollback must restore every section exactly to BEFORE,
    // including selected period, tile/panel HTML, endpoint rows and lastData.
    window.fetch = function (url) {
      window.__calls.push(String(url));
      var o = JSON.parse(JSON.stringify(beforeFx));
      var m = /[?&]period=([^&]+)/.exec(String(url));
      if (m) o.period = decodeURIComponent(m[1]);
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(o); } });
    };
    p.value = '1d'; p.dispatchEvent(new Event('change', { bubbles: true }));
    await new Promise(function (r) { setTimeout(r, 40); });
    var beforeCommit = {
      requests: document.getElementById('requests').textContent,
      tokens: document.getElementById('tokens').textContent,
      quotaTiles: document.getElementById('quotaTiles').innerHTML,
      activityTiles: document.getElementById('activityTiles').innerHTML,
      quota: quotaWrap.innerHTML,
      accounts: accountsWrap.innerHTML,
      accountsText: accountsWrap.textContent,
      models: modelsWrap.innerHTML,
      issues: issuesWrap.innerHTML,
      endpoints: endpointWrap.innerHTML,
      value: p.value,
      status: document.getElementById('status').textContent,
      refreshDisabled: document.getElementById('refresh').disabled,
      periodDisabled: p.disabled,
      unlockDisabled: document.getElementById('unlock').disabled,
      loginHidden: document.getElementById('login').hidden,
      summaryHidden: document.getElementById('summary').hidden,
      accountsPressed: document.getElementById('accountsGroup').getAttribute('aria-pressed'),
    };
    // Guard: the BEFORE view must be fully populated before testing rollback.
    var beforePopulated = beforeCommit.quotaTiles.length > 0 && beforeCommit.activityTiles.length > 0 &&
      beforeCommit.quota.length > 0 && beforeCommit.accounts.length > 0 && beforeCommit.models.length > 0 &&
      beforeCommit.issues.length > 0 && beforeCommit.endpoints.length > 0 &&
      beforeCommit.requests !== '—' && beforeCommit.tokens !== '—' && /Updated just now/.test(beforeCommit.status);
    window.fetch = function (url) {
      window.__calls.push(String(url));
      var o = JSON.parse(JSON.stringify(afterFx));
      o.period = 'all';
      return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(o); } });
    };
    var origRC = Element.prototype.replaceChildren;
    var rcCount = 0;
    var lateSnapshot = null;
    Element.prototype.replaceChildren = function () {
      rcCount++;
      var result = origRC.apply(this, arguments);
      if (rcCount === 7) {
        // All seven live sections (quota tiles, activity tiles, quota,
        // accounts, models, issues, endpoints/routes) now contain AFTER.
        lateSnapshot = {
          requests: document.getElementById('requests').textContent,
          tokens: document.getElementById('tokens').textContent,
          quotaTiles: document.getElementById('quotaTiles').innerHTML,
          activityTiles: document.getElementById('activityTiles').innerHTML,
          quota: quotaWrap.innerHTML,
          accounts: accountsWrap.innerHTML,
          models: modelsWrap.innerHTML,
          issues: issuesWrap.innerHTML,
          endpoints: endpointWrap.innerHTML,
          value: p.value,
        };
        throw new Error('late commit boom');
      }
      return result;
    };
    p.value = 'all'; p.dispatchEvent(new Event('change', { bubbles: true }));
    await new Promise(function (r) { setTimeout(r, 40); });
    Element.prototype.replaceChildren = origRC;
    var lateMutated = !!lateSnapshot && {
      requests: lateSnapshot.requests !== beforeCommit.requests && lateSnapshot.requests === '777',
      tokens: lateSnapshot.tokens !== beforeCommit.tokens,
      quotaTiles: lateSnapshot.quotaTiles !== beforeCommit.quotaTiles,
      activityTiles: lateSnapshot.activityTiles !== beforeCommit.activityTiles,
      quota: lateSnapshot.quota !== beforeCommit.quota,
      accounts: lateSnapshot.accounts !== beforeCommit.accounts,
      models: lateSnapshot.models !== beforeCommit.models,
      issues: lateSnapshot.issues !== beforeCommit.issues,
      endpoints: lateSnapshot.endpoints !== beforeCommit.endpoints,
      periodWasAll: lateSnapshot.value === 'all',
    };
    out.commitError = {
      value: p.value, status: document.getElementById('status').textContent,
      refresh: document.getElementById('refresh').disabled, period: p.disabled,
      unlock: document.getElementById('unlock').disabled,
      loginHidden: document.getElementById('login').hidden,
      summaryHidden: document.getElementById('summary').hidden,
      rcCount: rcCount,
      beforePopulated: beforePopulated,
      lateMutationAllSections: !!lateMutated && lateMutated.requests && lateMutated.tokens &&
        lateMutated.quotaTiles && lateMutated.activityTiles && lateMutated.quota &&
        lateMutated.accounts && lateMutated.models && lateMutated.issues &&
        lateMutated.endpoints && lateMutated.periodWasAll,
      lateMutated: lateMutated,
      requestsRestored: document.getElementById('requests').textContent === beforeCommit.requests,
      tokensRestored: document.getElementById('tokens').textContent === beforeCommit.tokens,
      quotaTilesRestored: document.getElementById('quotaTiles').innerHTML === beforeCommit.quotaTiles,
      activityTilesRestored: document.getElementById('activityTiles').innerHTML === beforeCommit.activityTiles,
      quotaRestored: quotaWrap.innerHTML === beforeCommit.quota,
      accountsRestored: accountsWrap.innerHTML === beforeCommit.accounts,
      modelsRestored: modelsWrap.innerHTML === beforeCommit.models,
      issuesRestored: issuesWrap.innerHTML === beforeCommit.issues,
      endpointsRestored: endpointWrap.innerHTML === beforeCommit.endpoints,
      endpointRowsRestored: endpointWrap.textContent.indexOf('Before Generic · before.example') >= 0 &&
        endpointWrap.textContent.indexOf('Before Quota · quota.example') >= 0 &&
        endpointWrap.textContent.indexOf('After Generic · after.example') < 0 &&
        endpointWrap.textContent.indexOf('After Quota · after.example') < 0,
      routesRestored: endpointWrap.textContent.indexOf('GET /before/route-one') >= 0 &&
        endpointWrap.textContent.indexOf('GET /after/route-one') < 0,
      selectedPeriodRestored: p.value === beforeCommit.value && p.value === '1d',
      controlsRestored: document.getElementById('refresh').disabled === beforeCommit.refreshDisabled &&
        p.disabled === beforeCommit.periodDisabled &&
        document.getElementById('unlock').disabled === beforeCommit.unlockDisabled &&
        document.getElementById('login').hidden === beforeCommit.loginHidden &&
        document.getElementById('summary').hidden === beforeCommit.summaryHidden,
      controlsReenabled: !document.getElementById('refresh').disabled && !p.disabled && !document.getElementById('unlock').disabled,
      statusTerminal: document.getElementById('status').textContent === 'Dashboard returned an unexpected response.' &&
        !/Loading/.test(document.getElementById('status').textContent),
      beforeStatusHealthy: /Updated just now/.test(beforeCommit.status),
    };
    // Prior payload state (lastData) must be the BEFORE payload: switching
    // account grouping re-renders from lastData and must show BEFORE totals,
    // not AFTER's exclusively-after markers. Toggle back to the prior state.
    var acctBtn = document.getElementById('accountsGroup');
    acctBtn.click();
    var groupedText = accountsWrap.textContent;
    acctBtn.click();
    out.commitError.priorPayloadRestored = groupedText.indexOf('2 accounts') >= 0 &&
      groupedText.indexOf('53') >= 0 &&
      groupedText.indexOf('1 account') < 0 &&
      groupedText.indexOf('777') < 0 &&
      accountsWrap.textContent === beforeCommit.accountsText &&
      acctBtn.getAttribute('aria-pressed') === beforeCommit.accountsPressed;
    return out;
  }, { before: ROLLBACK_BEFORE, after: ROLLBACK_AFTER });
  expect('successful switch to 1d renders 1d', periodSafety.after1d.value === '1d' && /Updated just now/.test(periodSafety.after1d.status), JSON.stringify(periodSafety.after1d));
  expect('failed switch to All restores selector to 1d', periodSafety.failedAll.value === '1d' && periodSafety.failedAll.status === 'Dashboard request failed (500).' && periodSafety.failedAll.refresh === false && periodSafety.failedAll.period === false, JSON.stringify(periodSafety.failedAll));
  expect('response for wrong period rejected + selector restored', periodSafety.wrongPeriod.value === '1d' && periodSafety.wrongPeriod.status === 'Dashboard returned an unexpected response.' && periodSafety.wrongPeriod.refresh === false && periodSafety.wrongPeriod.period === false, JSON.stringify(periodSafety.wrongPeriod));
  expect('malformed history bound rejected, prior data preserved, selector restored', periodSafety.badBound.value === '1d' && periodSafety.badBound.status === 'Dashboard returned an unexpected response.' && periodSafety.badBound.refresh === false && periodSafety.badBound.period === false && periodSafety.badBound.requestsPreserved === true, JSON.stringify(periodSafety.badBound));
  expect('render error during period switch preserves prior panels + selector', periodSafety.renderError.value === '1d' && periodSafety.renderError.status === 'Dashboard returned an unexpected response.' && periodSafety.renderError.refresh === false && periodSafety.renderError.period === false && periodSafety.renderError.requestsPreserved === true && periodSafety.renderError.quotaPreserved === true, JSON.stringify(periodSafety.renderError));
  const ce = periodSafety.commitError;
  expect('late commit error fires only after all seven live section replacements mutated the rich BEFORE view', ce.beforePopulated === true && ce.beforeStatusHealthy === true && ce.lateMutationAllSections === true && ce.rcCount === 7, JSON.stringify(ce));
  expect('late commit error rolls back summary, both tile sections, every panel/table, endpoint rows/routes, period, controls and lastData exactly', ce.value === '1d' && ce.status === 'Dashboard returned an unexpected response.' && ce.refresh === false && ce.period === false && ce.unlock === false && ce.loginHidden === true && ce.summaryHidden === false && ce.controlsRestored === true && ce.controlsReenabled === true && ce.statusTerminal === true && ce.selectedPeriodRestored === true && ce.requestsRestored && ce.tokensRestored && ce.quotaTilesRestored && ce.activityTilesRestored && ce.quotaRestored && ce.accountsRestored && ce.modelsRestored && ce.issuesRestored && ce.endpointsRestored && ce.endpointRowsRestored && ce.routesRestored && ce.priorPayloadRestored, JSON.stringify(ce));
  expect('late commit rollback fixture: no page errors', pageErrors.length === 0, JSON.stringify(pageErrors));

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
    try {
          await m.waitForFunction(() => !document.getElementById('summary').hidden, null, { timeout: 5000 });
        } catch (e) {
          const info = await m.evaluate(() => ({
            status: document.getElementById('status').textContent,
            summaryHidden: document.getElementById('summary').hidden,
            activityHidden: document.getElementById('activityTiles').hidden,
            metrics: document.getElementById('summary').innerHTML.slice(0, 2000),
            activity: document.getElementById('activityTiles').innerHTML.slice(0, 1000)
          }));
          console.log('LOAD_FAIL ' + JSON.stringify({ fx: fx && fx.summary, info, errs }));
          throw e;
        }
        await m.waitForTimeout(50);
        return { m, errs };
          }
          async function measureWeekly(m) {
    return await m.evaluate(() => {
      const EPS = 0.01;
      const summary = document.getElementById('summary');
      const kids = Array.from(summary.children).flatMap((k) => {
        const d = getComputedStyle(k).display;
        if (d === 'contents') return Array.from(k.children);
        if (k.id === 'activityTiles' && d === 'grid') return Array.from(k.children);
        return [k];
      });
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
    expect(prefix + ': weekly suffixes share percentage line right-aligned and both fully visible inside tile clip', mob.weeklySuffixes.every((x) => /^\([^)]+\)$/.test(x.suffix) && x.sameLine && x.valueLeft && x.suffixRight && x.noOverlap && x.valueInsideClip && x.suffixInsideClip && x.rowScrollOk && x.whiteSpace === 'nowrap'), JSON.stringify(mob.weeklySuffixes));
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
  function expectedRows(width, tileCount = 2) {
      const sorted = (...a) => a.slice().sort();
      const tiles = Array.from({ length: tileCount }, (_, i) => 'quota-tile-' + i);
      const rows = [];
      if (width <= 380) {
        rows.push(sorted('refresh', 'period-control', 'forget'), sorted('requests', 'tokens'), sorted(tiles[0], tiles[1]));
        if (tiles[2]) rows.push(sorted(tiles[2]));
      } else if (width <= 900) {
        rows.push(sorted('refresh', 'period-control', 'requests', 'tokens', 'forget'), sorted(tiles[0], tiles[1]));
        if (tiles[2]) rows.push(sorted(tiles[2]));
      } else {
        rows.push(sorted('refresh', 'period-control', 'requests', 'tokens', ...tiles, 'forget'));
      }
      return rows;
    }
    function expectedDynamicRows(width, quotaKeys, activityKeys) {
      const sorted = (...a) => a.slice().sort();
      const rows = [];
      // Release A activity cards live in a separate wrapping grid (#activityTiles)
      // below the control/stat/quota/control flex row; at <=900px the built-in
      // quota tiles fall to their own 50% row before the activity grid.
      const avail = Math.min(width, 1180) - 32;
      const gridCols = Math.max(1, Math.floor((avail + 8) / 168));
      if (width <= 380) {
        rows.push(sorted('refresh', 'period-control', 'forget'));
        rows.push(sorted('requests', 'tokens'));
      } else if (width <= 900) {
        rows.push(sorted('refresh', 'period-control', 'requests', 'tokens', 'forget'));
      } else {
        rows.push(sorted('refresh', 'period-control', 'requests', 'tokens', ...quotaKeys, 'forget'));
        for (let i = 0; i < activityKeys.length; i += gridCols) rows.push(sorted(...activityKeys.slice(i, i + gridCols)));
        return rows;
      }
      for (let i = 0; i < quotaKeys.length; i += 2) rows.push(sorted(...quotaKeys.slice(i, i + 2)));
      for (let i = 0; i < activityKeys.length; i += gridCols) rows.push(sorted(...activityKeys.slice(i, i + gridCols)));
      return rows;
    }
    async function measureDynamic(m) {
      return await m.evaluate(() => {
        const EPS = 0.01;
        const summary = document.getElementById('summary');
        const kids = Array.from(summary.children).flatMap((k) => {
          const d = getComputedStyle(k).display;
          if (d === 'contents') return Array.from(k.children);
          if (k.id === 'activityTiles' && d === 'grid') return Array.from(k.children);
          return [k];
        });
        const items = kids.map((k) => {
          const b = k.getBoundingClientRect();
          const v = k.querySelector('.value');
          const label = k.querySelector('.label');
          const line = k.querySelector('.activity-line');
          return {
            key: k.id || (v && v.id) || (k.classList.contains('period-control') ? 'period-control' : (k.className || k.tagName)),
            top: b.top, left: b.left, right: b.right, bottom: b.bottom, w: b.width, h: b.height,
            sw: k.scrollWidth, cw: k.clientWidth, sh: k.scrollHeight, ch: k.clientHeight,
            hasMeter: !!k.querySelector('meter'), hasActivity: !!line,
            activityText: line ? line.textContent : '',
            value: v ? v.textContent : '',
            suffix: (k.querySelector('.window-suffix') || {}).textContent || '',
            label: label ? label.textContent : '',
            title: k.title || ''
          };
        });
        let overlap = 0;
        for (let i = 0; i < kids.length; i++) for (let j = i + 1; j < kids.length; j++) {
          const a = kids[i].getBoundingClientRect(), b = kids[j].getBoundingClientRect();
          if (a.left < b.right - EPS && b.left < a.right - EPS && a.top < b.bottom - EPS && b.top < a.bottom - EPS) overlap++;
        }
        const clip = (el) => { const b = el.getBoundingClientRect(), border = parseFloat(getComputedStyle(el).borderLeftWidth) || 0; return { left: b.left + border, right: b.right - border, top: b.top + border, bottom: b.bottom - border }; };
        const quota = items.filter((x) => x.key.startsWith('quota-tile-'));
        const activity = items.filter((x) => x.key.startsWith('activity-tile-'));
        const activityOk = activity.every((x) => {
          const card = document.getElementById(x.key);
          const line = card.querySelector('.activity-line');
          const lb = line.getBoundingClientRect(), cb = clip(card);
          return x.hasActivity && line.scrollWidth <= line.clientWidth + 1 &&
            lb.left >= cb.left - EPS && lb.right <= cb.right + EPS && lb.top >= cb.top - EPS && lb.bottom <= cb.bottom + EPS;
        });
        return { items, overlap, overflowX: summary.scrollWidth > summary.clientWidth,
          allEqualHeight: Math.max.apply(null, items.map((i) => i.h)) - Math.min.apply(null, items.map((i) => i.h)) <= EPS,
          noOverflow: items.every((i) => i.sh <= i.ch + 1 && i.sw <= i.cw + 1),
          quota, activity, activityOk };
      });
    }
    function checkDynamicGeometry(prefix, mob) {
      expect(prefix + ': no tile overlap', mob.overlap === 0, JSON.stringify(mob.items));
      expect(prefix + ': no horizontal overflow in metrics', !mob.overflowX, JSON.stringify(mob.items));
      expect(prefix + ': all tiles equal height', mob.allEqualHeight, JSON.stringify(mob.items));
      expect(prefix + ': no tile content overflow', mob.noOverflow, JSON.stringify(mob.items));
      expect(prefix + ': activity lines single-line and fully visible inside tile clip', mob.activityOk, JSON.stringify(mob.activity));
    }
  async function checkNarrow(width) {
    const normal = await loadPage(width, FIXTURE);
    await normal.m.screenshot({ path: path.join(outAbs, 'toolbar-w-' + width + '.png') });
    const mob = await measureWeekly(normal.m);
    expect('width ' + width + ': payload renders exact normal built-in values 71%|71.8%', mob.weeklySuffixes.map((x) => x.value).join('|') === '71%|71.8%', JSON.stringify(mob.weeklySuffixes));
    expect('width ' + width + ': intended row membership', JSON.stringify(rowGroups(mob)) === JSON.stringify(expectedRows(width)), JSON.stringify({ actual: rowGroups(mob), expected: expectedRows(width), items: mob.items }));
    checkWeeklyGeometry('width ' + width, mob);
    expect('width ' + width + ': no page errors', normal.errs.length === 0, JSON.stringify(normal.errs));
    await normal.m.close();

    const boundary = await loadPage(width, BOUNDARY);
    await boundary.m.screenshot({ path: path.join(outAbs, 'toolbar-w-' + width + '-boundary.png') });
    const mobB = await measureWeekly(boundary.m);
    expect('width ' + width + ': production renderer emits bounded widest text 999.9%+*', mobB.weeklySuffixes.map((x) => x.value).join('|') === '999.9%+*|999.9%+*', JSON.stringify(mobB.weeklySuffixes));
    expect('width ' + width + ' boundary: intended row membership', JSON.stringify(rowGroups(mobB)) === JSON.stringify(expectedRows(width, 2)), JSON.stringify({ actual: rowGroups(mobB), expected: expectedRows(width), items: mobB.items }));
    checkWeeklyGeometry('width ' + width + ' boundary 999.9%+*', mobB);
    expect('width ' + width + ' boundary: no page errors', boundary.errs.length === 0, JSON.stringify(boundary.errs));
    await boundary.m.close();
  }
  for (const w of [320, 380, 381, 390, 420, 650, 651, 900, 901]) await checkNarrow(w);

  const emptyPage = await loadPage(390, Object.assign({}, FIXTURE, { windows: [] }));
  const emptyState = await emptyPage.m.evaluate(() => ({
    tiles: document.getElementById('quotaTiles').children.length,
    text: document.getElementById('quotaWrap').textContent,
  }));
  expect('empty windows: no summary tiles and generic empty quota message', emptyState.tiles === 0 && /No quota windows available/.test(emptyState.text), JSON.stringify(emptyState));
  expect('empty windows: no page errors', emptyPage.errs.length === 0, JSON.stringify(emptyPage.errs));
  await emptyPage.m.close();

  const edgePage = await loadPage(390, EDGE_FIXTURE);
  expect('edge identifiers: no page errors', edgePage.errs.length === 0, JSON.stringify(edgePage.errs));
  await edgePage.m.click('#accountsGroup');
  await edgePage.m.click('#modelsGroup');
  const combined = await edgePage.m.evaluate(() => ({
    accounts: Array.from(document.querySelectorAll('#accountsWrap tbody tr')).map((tr) => Array.from(tr.children).map((td) => td.textContent)),
    models: Array.from(document.querySelectorAll('#modelsWrap tbody tr')).map((tr) => Array.from(tr.children).map((td) => td.textContent)),
  }));
  const acctRow = (name) => combined.accounts.find((r) => r[0] === name);
  const modelRow = (model, provider) => combined.models.find((r) => r[0] === model && r[1] === provider);
  expect('edge identifiers: combined account grouping keeps prototype and delimiter keys distinct', acctRow('__proto__') && acctRow('P|Q') && acctRow('P') && acctRow('__proto__')[2] === '12' && acctRow('P|Q')[2] === '12' && acctRow('P')[2] === '12', JSON.stringify(combined.accounts));
  expect('edge identifiers: combined model grouping keeps delimiter composite keys distinct', modelRow('m|x', 'p') && modelRow('m', 'x|p') && modelRow('m|x', 'p')[2] === '12' && modelRow('m', 'x|p')[2] === '12', JSON.stringify(combined.models));
  await edgePage.m.close();

  // Generic multi-vendor quota layout is deferred to Release B; Release A
  // keeps the built-in Codex/CommandCode quota tiles and usage-only activity.

    // ---- Dynamic endpoint activity: generic usage-only tiles, quota vs usage-only,
    // broadest window selection, prototype/delimiter safety, and add/remove on refresh.
    async function checkActivityPage(width, fx, expectedQuota, expectedActivity) {
      const page = await loadPage(width, fx);
      const mob = await measureDynamic(page.m);
      expect('width ' + width + ': activity fixture renders ' + expectedQuota + ' quota + ' + expectedActivity + ' activity tiles', mob.quota.length === expectedQuota && mob.activity.length === expectedActivity, JSON.stringify({ quota: mob.quota.map((x) => x.key), activity: mob.activity.map((x) => x.key) }));
      expect('width ' + width + ': activity tiles show requests/req and no meter', mob.activity.length === expectedActivity && mob.activity.every((x) => x.suffix === 'req' && !x.hasMeter && /^\d+$/.test(x.value)), JSON.stringify(mob.activity.map((x) => ({ key: x.key, value: x.value, suffix: x.suffix, hasMeter: x.hasMeter, text: x.activityText }))));
      expect('width ' + width + ': quota tiles render meters and percentages', mob.quota.length === expectedQuota && mob.quota.every((x) => x.hasMeter && /%$/.test(x.value)), JSON.stringify(mob.quota.map((x) => ({ key: x.key, value: x.value, hasMeter: x.hasMeter }))));
      expect('width ' + width + ': activity lines single-line, visible and inside tile clip', mob.activityOk, JSON.stringify(mob.activity));
      checkDynamicGeometry('width ' + width, mob);
      expect('width ' + width + ': intended dynamic row membership', JSON.stringify(rowGroups(mob)) === JSON.stringify(expectedDynamicRows(width, mob.quota.map((x) => x.key), mob.activity.map((x) => x.key))), JSON.stringify({ actual: rowGroups(mob), expected: expectedDynamicRows(width, mob.quota.map((x) => x.key), mob.activity.map((x) => x.key)) }));
      expect('width ' + width + ': no page errors', page.errs.length === 0, JSON.stringify(page.errs));
      await page.m.close();
    }
    for (const w of [1180, 390, 320]) await checkActivityPage(w, ACTIVITY_FIXTURE, 2, 3);

    const activityPage = await loadPage(390, ACTIVITY_FIXTURE);
    const activityState = await activityPage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      const activeRows = tables[1] ? Array.from(tables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : [];
      return {
        tiles: Array.from(document.querySelectorAll('#activityTiles .activity')).map((t) => ({
          label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent,
          suffix: t.querySelector('.window-suffix').textContent, line: t.querySelector('.activity-line').textContent,
          title: t.title, meter: !!t.querySelector('meter')
        })),
        rows: activeRows,
        quotaHeaders: Array.from(document.querySelectorAll('#quotaWrap thead th')).map((x) => x.textContent)
      };
    });
    expect('activity tiles: quota-backed built-ins do not get duplicate activity tiles', activityState.tiles.length === 3 && activityState.tiles.every((t) => t.label !== 'CCD1' && t.label !== 'Codex'), JSON.stringify(activityState.tiles));
    expect('activity tiles: generic usage-only endpoints (Joe AI, OpenRouter, Opencode) all appear with requests/req, tokens/success/cost and no meter', activityState.tiles.length === 3 && activityState.tiles[0].label === 'Joe AI · cc.joeai.live' && activityState.tiles[0].value === '622' && activityState.tiles[0].suffix === 'req' && !activityState.tiles[0].meter && activityState.tiles[0].line.includes('120.0k tok') && activityState.tiles[0].line.includes('99.5%') && activityState.tiles[0].line.includes('$1.25') && activityState.tiles[1].label === 'OpenRouter · openrouter.ai' && activityState.tiles[1].value === '40' && activityState.tiles[1].line.includes('5,000 tok') && activityState.tiles[1].line.includes('100.0%') && activityState.tiles[1].line.includes('$0.00') && activityState.tiles[2].label === 'Opencode · opencode.example' && activityState.tiles[2].value === '30' && activityState.tiles[2].line.includes('3,000 tok') && activityState.tiles[2].line.includes('$0.20'), JSON.stringify(activityState.tiles));
    expect('activity tiles: idle active endpoint has no tile but is in the active-endpoints table', !activityState.tiles.some((t) => t.label === 'Idle') && activityState.rows.some((r) => r[0] && r[0].includes('Idle · example.test')), JSON.stringify(activityState.rows));
    expect('activity table: built-in quota rows show quota vendor and generic usage-only rows show a dash', activityState.rows.some((r) => r[0] && r[0].includes('CCD1 · api.commandcode.ai') && r[4] === 'CommandCode' && r[5] === '80') && activityState.rows.some((r) => r[0] && r[0].includes('Opencode · opencode.example') && r[4] === '—' && r[3] === 'Enabled · usage only' && r[5] === '30') && activityState.rows.some((r) => r[0] && r[0].includes('Joe AI · cc.joeai.live') && r[4] === '—' && r[5] === '622') && activityState.rows.some((r) => r[0] && r[0].includes('Codex · 70a80745bb07b663') && r[4] === 'Codex'), JSON.stringify(activityState.rows));
    expect('activity table: quota matrix keeps built-in 5h/weekly/monthly columns and pool rows', activityState.quotaHeaders[0] === 'Pool' && activityState.quotaHeaders.includes('Weekly') && activityState.quotaHeaders.includes('Monthly') && activityState.quotaHeaders.includes('5h'), JSON.stringify(activityState.quotaHeaders));
    expect('activity fixture: no page errors', activityPage.errs.length === 0, JSON.stringify(activityPage.errs));
    await activityPage.m.close();

    // Generic custom-window layout is deferred to Release B; built-in
    // broadest-window selection is asserted in the activity fixture above.

    const collisionPage = await loadPage(390, COLLISION_FIXTURE);
    const collisionState = await collisionPage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      return {
        tiles: Array.from(document.querySelectorAll('#activityTiles .activity')).map((t) => ({ label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent, line: t.querySelector('.activity-line').textContent })),
        rows: tables[1] ? Array.from(tables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : []
      };
    });
    expect('collisions: prototype/delimiter providers stay distinct and aggregate per provider', collisionState.tiles.length === 4 && collisionState.tiles.some((t) => t.label === 'Proto · p.example' && t.value === '1') && collisionState.tiles.some((t) => t.label === 'Constructor · c.example' && t.value === '2') && collisionState.tiles.some((t) => t.label === 'P Q · pq.example' && t.value === '20' && t.line.includes('2 accts')) && collisionState.tiles.some((t) => t.label === 'P · p.example' && t.value === '8'), JSON.stringify(collisionState.tiles));
    const pqRows = collisionState.rows.filter((r) => r[1] === 'P|Q');
    expect('collisions: delimiter provider rows remain separate in the table', pqRows.length === 2 && pqRows[0][5] === '4' && pqRows[1][5] === '16' && collisionState.rows.some((r) => r[1] === '__proto__' && r[5] === '1') && collisionState.rows.some((r) => r[1] === 'constructor' && r[5] === '2') && collisionState.rows.some((r) => r[1] === 'P' && r[5] === '8'), JSON.stringify(collisionState.rows));
    expect('collisions: no page errors', collisionPage.errs.length === 0, JSON.stringify(collisionPage.errs));
    await collisionPage.m.close();

    // ---- B2 identity/view cases: same-name groups on different hosts,
    // generic Codex vs built-in Codex, and mixed success/failed auths ----
    const sameNamePage = await loadPage(390, SAME_NAME_FIXTURE);
    const sameNameState = await sameNamePage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      return {
        quotaTiles: Array.from(document.querySelectorAll('#quotaTiles .weekly')).map((t) => ({ label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent })),
        quotaPools: Array.from(document.querySelectorAll('#quotaWrap tbody tr')).map((tr) => tr.querySelector('th').textContent),
        activityTiles: Array.from(document.querySelectorAll('#activityTiles .activity')).map((t) => ({ label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent })),
        rows: tables[1] ? Array.from(tables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : []
      };
    });
    expect('same-name hosts: generic groups render no quota tiles/pools in Release A', sameNameState.quotaTiles.length === 0 && sameNameState.quotaPools.length === 0, JSON.stringify({ tiles: sameNameState.quotaTiles, pools: sameNameState.quotaPools }));
    expect('same-name hosts: rows keep their own host metadata and are usage-only', sameNameState.rows.some((r) => r[0] === 'Same · a.example' && r[3] === 'Enabled · usage only' && r[4] === '—' && r[5] === '10') && sameNameState.rows.some((r) => r[0] === 'Same · b.example' && r[3] === 'Enabled · usage only' && r[4] === '—' && r[5] === '20'), JSON.stringify(sameNameState.rows));
    expect('same-name hosts: usage-only activity tiles split by host, not display name', sameNameState.activityTiles.length === 4 && sameNameState.activityTiles.some((t) => t.label === 'Same · a.example' && t.value === '10') && sameNameState.activityTiles.some((t) => t.label === 'Same · b.example' && t.value === '20') && sameNameState.activityTiles.some((t) => t.label === 'Same · c.example' && t.value === '3') && sameNameState.activityTiles.some((t) => t.label === 'Same · d.example' && t.value === '4'), JSON.stringify(sameNameState.activityTiles));
    expect('same-name hosts: no page errors', sameNamePage.errs.length === 0, JSON.stringify(sameNamePage.errs));
    await sameNamePage.m.close();

    const codexCollisionPage = await loadPage(390, CODEX_COLLISION_FIXTURE);
    const codexCollisionState = await codexCollisionPage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      return {
        quotaTiles: Array.from(document.querySelectorAll('#quotaTiles .weekly')).map((t) => ({ label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent })),
        quotaPools: Array.from(document.querySelectorAll('#quotaWrap tbody tr')).map((tr) => tr.querySelector('th').textContent),
        rows: tables[1] ? Array.from(tables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : []
      };
    });
    expect('Codex collision: only the built-in Codex quota pool/tile renders in Release A', codexCollisionState.quotaTiles.length === 1 && codexCollisionState.quotaTiles.some((t) => t.label === 'Codex Usage' && t.value === '10%') && codexCollisionState.quotaPools.length === 1 && codexCollisionState.quotaPools.some((p) => p.startsWith('Codex1 Account')), JSON.stringify({ tiles: codexCollisionState.quotaTiles, pools: codexCollisionState.quotaPools }));
    expect('Codex collision: endpoint rows stay distinct and generic Codex is usage-only', codexCollisionState.rows.some((r) => r[1] === 'codex' && r[4] === 'Codex' && r[5] === '120') && codexCollisionState.rows.some((r) => r[0] === 'Codex · codex-generic.example' && r[1] === 'openai-compatible-codex' && r[3] === 'Enabled · usage only' && r[4] === '—' && r[5] === '80'), JSON.stringify(codexCollisionState.rows));
    expect('Codex collision: no page errors', codexCollisionPage.errs.length === 0, JSON.stringify(codexCollisionPage.errs));
    await codexCollisionPage.m.close();

    const missingWindowPage = await loadPage(390, MISSING_WINDOW_FIXTURE);
    const missingWindowState = await missingWindowPage.m.evaluate(() => {
      const table = document.querySelector('#quotaWrap table');
      return {
        headers: table ? Array.from(table.querySelectorAll('thead th')).map((x) => x.textContent) : [],
        rows: table ? Array.from(table.querySelectorAll('tbody tr')).map((tr) => ({
          pool: tr.querySelector('th').textContent,
          cells: Array.from(tr.children).slice(1).map((td) => ({
            text: td.textContent, missing: !!td.querySelector('.q-missing'), meter: !!td.querySelector('meter'),
            remain: !!td.querySelector('.q-remain'), sub: !!td.querySelector('.q-sub')
          }))
        })) : [],
        tiles: Array.from(document.querySelectorAll('#quotaTiles .weekly')).map((t) => ({
          label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent,
          suffix: t.querySelector('.window-suffix').textContent, meter: !!t.querySelector('meter') && !t.querySelector('meter').hidden
        })),
        controls: ['refresh', 'period', 'unlock', 'forget'].every((id) => !!document.getElementById(id)),
        local: Object.keys(localStorage).sort(),
        bodyHasRawAuth: /auth_index|synthetic-key|invalid-/.test(['summary', 'quotaWrap', 'accountsWrap', 'modelsWrap', 'issuesWrap', 'endpointWrap'].map((id) => (document.getElementById(id) || {}).textContent || '').join(' ')),
      };
    });
    const missingRow = (name) => missingWindowState.rows.find((r) => r.pool.trim().startsWith(name));
    const codexMissing = missingRow('Codex');
    const commandMissing = missingRow('CommandCode');
    const missingCell = (cell) => !!cell && cell.missing && cell.text === 'Not reported' && !cell.meter && !cell.remain && !cell.sub && !/[0-9%]/.test(cell.text);
    expect('missing windows: matrix keeps all built-in 5h/Weekly/Monthly columns and pool rows', JSON.stringify(missingWindowState.headers) === JSON.stringify(['Pool', '5h', 'Weekly', 'Monthly']) && !!codexMissing && !!commandMissing, JSON.stringify({ headers: missingWindowState.headers, rows: missingWindowState.rows.map((r) => r.pool) }));
    expect('missing windows: Codex 5h renders while absent weekly/monthly cells are explicit Not reported with no fake percent/capacity/meter', !!codexMissing && codexMissing.cells.length === 3 && codexMissing.cells[0].remain && !codexMissing.cells[0].missing && /^75\.0% left/.test(codexMissing.cells[0].text) && codexMissing.cells[0].meter && missingCell(codexMissing.cells[1]) && missingCell(codexMissing.cells[2]), JSON.stringify(codexMissing));
    expect('missing windows: CommandCode 5h/weekly render while absent monthly is explicit Not reported with no fake value', !!commandMissing && commandMissing.cells.length === 3 && /^90\.0% left/.test(commandMissing.cells[0].text) && commandMissing.cells[0].meter && /^70\.0% left/.test(commandMissing.cells[1].text) && commandMissing.cells[1].meter && missingCell(commandMissing.cells[2]), JSON.stringify(commandMissing));
    expect('missing windows: summary tiles keep reported 5h/weekly values and never fabricate a missing window', missingWindowState.tiles.length === 2 && missingWindowState.tiles.some((t) => t.label === 'Codex Usage' && t.value === '25%' && t.suffix === '(5h)' && t.meter) && missingWindowState.tiles.some((t) => t.label === 'CommandCode Usage' && t.value === '30%' && t.suffix === '(Weekly)' && t.meter) && !missingWindowState.tiles.some((t) => /Monthly/.test(t.suffix) || /Not reported/.test(t.value)), JSON.stringify(missingWindowState.tiles));
    expect('missing windows: controls/DOM/storage remain safe with no raw auth alias', missingWindowState.controls && missingWindowState.local.every((k) => ['cpa.pooled-usage.management-key', 'cpa.pooled-usage.grouping', 'cpa.pooled-usage.model-grouping'].includes(k)) && !missingWindowState.bodyHasRawAuth && missingWindowPage.errs.length === 0, JSON.stringify({ controls: missingWindowState.controls, local: missingWindowState.local, errs: missingWindowPage.errs }));

    const invalidMissingWindow = JSON.parse(JSON.stringify(MISSING_WINDOW_FIXTURE));
    invalidMissingWindow.windows = [{ vendor: 'Codex', window: '5h', used: 25, capacity: 100, reported: 1, accounts: 1, cooldown_accounts: 'bad' }];
    const missingPreserved = await missingWindowPage.m.evaluate(async (bad) => {
      const before = { quota: document.getElementById('quotaWrap').innerHTML, tiles: document.getElementById('quotaTiles').innerHTML };
      window.fetch = function () { return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(bad); } }); };
      document.getElementById('refresh').click();
      await new Promise((r) => setTimeout(r, 150));
      return {
        quotaPreserved: document.getElementById('quotaWrap').innerHTML === before.quota,
        tilesPreserved: document.getElementById('quotaTiles').innerHTML === before.tiles,
        status: document.getElementById('status').textContent,
        controlsEnabled: !document.getElementById('refresh').disabled && !document.getElementById('period').disabled,
        summaryVisible: !document.getElementById('summary').hidden,
        local: Object.keys(localStorage).sort(),
      };
    }, invalidMissingWindow);
    expect('missing windows: invalid refresh preserves prior valid view and controls/storage safety', missingPreserved.quotaPreserved && missingPreserved.tilesPreserved && /unexpected response/i.test(missingPreserved.status) && missingPreserved.controlsEnabled && missingPreserved.summaryVisible && missingPreserved.local.every((k) => ['cpa.pooled-usage.management-key', 'cpa.pooled-usage.grouping', 'cpa.pooled-usage.model-grouping'].includes(k)), JSON.stringify(missingPreserved));
    expect('missing windows: no page errors', missingWindowPage.errs.length === 0, JSON.stringify(missingWindowPage.errs));
    await missingWindowPage.m.close();

    const unreportedLongerPage = await loadPage(390, UNREPORTED_LONGER_FIXTURE);
    const unreportedLongerState = await unreportedLongerPage.m.evaluate(() => {
      const table = document.querySelector('#quotaWrap table');
      return {
        headers: table ? Array.from(table.querySelectorAll('thead th')).map((x) => x.textContent) : [],
        rows: table ? Array.from(table.querySelectorAll('tbody tr')).map((tr) => ({
          pool: tr.querySelector('th').textContent,
          cells: Array.from(tr.children).slice(1).map((td) => ({
            text: td.textContent, missing: !!td.querySelector('.q-missing'), meter: !!td.querySelector('meter'),
            remain: !!td.querySelector('.q-remain'), sub: !!td.querySelector('.q-sub')
          }))
        })) : [],
        tiles: Array.from(document.querySelectorAll('#quotaTiles .weekly')).map((t) => ({
          label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent,
          suffix: t.querySelector('.window-suffix').textContent, title: t.title,
          meter: !!t.querySelector('meter') && !t.querySelector('meter').hidden
        })),
        controls: ['refresh', 'period', 'unlock', 'forget'].every((id) => !!document.getElementById(id)),
        local: Object.keys(localStorage).sort(),
        bodyHasRawAuth: /auth_index|synthetic-key|invalid-/.test(['summary', 'quotaWrap', 'accountsWrap', 'modelsWrap', 'issuesWrap', 'endpointWrap'].map((id) => (document.getElementById(id) || {}).textContent || '').join(' ')),
      };
    });
    const unreportedRow = (name) => unreportedLongerState.rows.find((r) => r.pool.trim().startsWith(name));
    const unreportedCodex = unreportedRow('Codex');
    const unreportedCommand = unreportedRow('CommandCode');
    expect('unreported longer window: built-in columns stay visible and summary tiles use shorter reported readings, not a dash', JSON.stringify(unreportedLongerState.headers) === JSON.stringify(['Pool', '5h', 'Weekly', 'Monthly']) && unreportedLongerState.tiles.length === 2 && unreportedLongerState.tiles.some((t) => t.label === 'Codex Usage' && t.value === '20%' && t.suffix === '(5h)' && t.meter) && unreportedLongerState.tiles.some((t) => t.label === 'CommandCode Usage' && t.value === '40%' && t.suffix === '(Weekly)' && t.meter) && !unreportedLongerState.tiles.some((t) => /Monthly/.test(t.suffix) || t.value === '—' || t.value === 'Not reported' || /quota not reported/.test(t.title)), JSON.stringify(unreportedLongerState.tiles));
    expect('unreported longer window: matrix Codex 5h renders while present-unreported monthly cell is Not reported with no fake percent/capacity/meter', !!unreportedCodex && unreportedCodex.cells.length === 3 && /^80\.0% left/.test(unreportedCodex.cells[0].text) && unreportedCodex.cells[0].meter && missingCell(unreportedCodex.cells[1]) && missingCell(unreportedCodex.cells[2]), JSON.stringify(unreportedCodex));
    expect('unreported longer window: matrix CommandCode weekly renders while present-unreported monthly cell is Not reported with no fake value', !!unreportedCommand && unreportedCommand.cells.length === 3 && missingCell(unreportedCommand.cells[0]) && /^60\.0% left/.test(unreportedCommand.cells[1].text) && unreportedCommand.cells[1].meter && missingCell(unreportedCommand.cells[2]), JSON.stringify(unreportedCommand));
    expect('unreported longer window: controls/DOM/storage safety stays intact with no raw auth alias', unreportedLongerState.controls && unreportedLongerState.local.every((k) => ['cpa.pooled-usage.management-key', 'cpa.pooled-usage.grouping', 'cpa.pooled-usage.model-grouping'].includes(k)) && !unreportedLongerState.bodyHasRawAuth && unreportedLongerPage.errs.length === 0, JSON.stringify({ controls: unreportedLongerState.controls, local: unreportedLongerState.local, errs: unreportedLongerPage.errs }));

    const invalidUnreportedLonger = JSON.parse(JSON.stringify(UNREPORTED_LONGER_FIXTURE));
    invalidUnreportedLonger.windows = [{ vendor: 'Codex', window: 'monthly', used: 0, capacity: 100, reported: 'bad', accounts: 1, cooldown_accounts: 0 }];
    const unreportedPreserved = await unreportedLongerPage.m.evaluate(async (bad) => {
      const before = { quota: document.getElementById('quotaWrap').innerHTML, tiles: document.getElementById('quotaTiles').innerHTML };
      window.fetch = function () { return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(bad); } }); };
      document.getElementById('refresh').click();
      await new Promise((r) => setTimeout(r, 150));
      return {
        quotaPreserved: document.getElementById('quotaWrap').innerHTML === before.quota,
        tilesPreserved: document.getElementById('quotaTiles').innerHTML === before.tiles,
        status: document.getElementById('status').textContent,
        controlsEnabled: !document.getElementById('refresh').disabled && !document.getElementById('period').disabled,
        summaryVisible: !document.getElementById('summary').hidden,
        local: Object.keys(localStorage).sort(),
      };
    }, invalidUnreportedLonger);
    expect('unreported longer window: invalid payload preserves prior valid view and controls/storage safety', unreportedPreserved.quotaPreserved && unreportedPreserved.tilesPreserved && /unexpected response/i.test(unreportedPreserved.status) && unreportedPreserved.controlsEnabled && unreportedPreserved.summaryVisible && unreportedPreserved.local.every((k) => ['cpa.pooled-usage.management-key', 'cpa.pooled-usage.grouping', 'cpa.pooled-usage.model-grouping'].includes(k)), JSON.stringify(unreportedPreserved));
    expect('unreported longer window: no page errors', unreportedLongerPage.errs.length === 0, JSON.stringify(unreportedLongerPage.errs));
    await unreportedLongerPage.m.close();

    const mixedAuthPage = await loadPage(390, MIXED_AUTH_FIXTURE);
    const mixedAuthState = await mixedAuthPage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      return {
        activityTiles: Array.from(document.querySelectorAll('#activityTiles .activity')).map((t) => {
          const line = t.querySelector('.activity-line');
          const cardRect = t.getBoundingClientRect();
          return {
            label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent,
            suffix: t.querySelector('.window-suffix').textContent,
            line: line.textContent, title: t.title, aria: t.getAttribute('aria-label'), role: t.getAttribute('role'),
            scopeAttr: t.getAttribute('data-usage-scope'),
            excludedAuths: t.getAttribute('data-excluded-quota-auths'),
            excludedRequests: t.getAttribute('data-excluded-quota-requests'),
            meter: !!t.querySelector('meter'),
            lineFits: line.scrollWidth <= line.clientWidth + 1,
            tileFits: t.scrollWidth <= t.clientWidth + 1,
            cardWidth: cardRect.width
          };
        }),
        scopeNotes: Array.from(document.querySelectorAll('#activityTiles .activity-scope-note')).map((n) => ({ text: n.textContent, role: n.getAttribute('role') })),
        quotaText: document.getElementById('quotaWrap').textContent,
        rows: tables[1] ? Array.from(tables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : []
      };
    });
    const mixedTile = mixedAuthState.activityTiles[0] || {};
    expect('mixed auths: usage-only tile includes only the 200 usage-only requests/1 account and declares its scope', mixedAuthState.activityTiles.length === 1 && mixedTile.label === 'CCPool · c.example' && mixedTile.value === '200' && mixedTile.meter === false && mixedTile.suffix === 'usage-only req' && mixedTile.scopeAttr === 'usage-only-credentials' && mixedTile.excludedAuths === '2' && mixedTile.excludedRequests === '100' && mixedTile.role === 'group' && mixedTile.tileFits && mixedTile.lineFits, JSON.stringify(mixedAuthState.activityTiles));
    expect('mixed auths: tile line shows exact included usage-only tokens/cost, usage-only creds and points to Active endpoints table (never quota table)', /2,000 tok/.test(mixedTile.line) && /\$0\.40/.test(mixedTile.line) && /usage-only creds/.test(mixedTile.line) && /Active endpoints table/.test(mixedTile.line) && !/quota table/.test(mixedTile.line) && !/3,000 tok/.test(mixedTile.line) && !/\$1\.30/.test(mixedTile.line), JSON.stringify(mixedTile.line));
    expect('mixed auths: title and accessible label disclose usage-only scope, excluded quota sibling counts/requests/tokens/cost, Active endpoints destination and pooled-quota-only matrix', /Usage-only credential activity/.test(mixedTile.title) && /200 requests/.test(mixedTile.title) && /2,000 tokens/.test(mixedTile.title) && /\$0\.40/.test(mixedTile.title) && /1 usage-only credential/.test(mixedTile.title) && /excludes 100 requests/.test(mixedTile.title) && /1,000 tokens/.test(mixedTile.title) && /\$0\.90/.test(mixedTile.title) && /2 quota-backed sibling auths/.test(mixedTile.title) && /per-credential activity\/request\/token\/cost in the Active endpoints table/.test(mixedTile.title) && /quota matrix shows pooled quota only/.test(mixedTile.title) && !/quota table/.test(mixedTile.title) && mixedTile.aria === mixedTile.title, JSON.stringify(mixedTile.title));
    expect('mixed auths: visible mixed-auth scope note discloses excluded quota-backed sibling auth/request/token/cost scope and points to Active endpoints table with pooled-quota-only matrix', mixedAuthState.scopeNotes.length === 1 && mixedAuthState.scopeNotes[0].role === 'status' && /1 activity tile shows usage-only credential activity only/.test(mixedAuthState.scopeNotes[0].text) && /2 quota-backed sibling auths are excluded/.test(mixedAuthState.scopeNotes[0].text) && /100 requests/.test(mixedAuthState.scopeNotes[0].text) && /1,000 tokens/.test(mixedAuthState.scopeNotes[0].text) && /\$0\.90/.test(mixedAuthState.scopeNotes[0].text) && /per-credential activity\/request\/token\/cost in the Active endpoints table/.test(mixedAuthState.scopeNotes[0].text) && /quota matrix shows pooled quota only/.test(mixedAuthState.scopeNotes[0].text) && !/quota table/.test(mixedAuthState.scopeNotes[0].text), JSON.stringify(mixedAuthState.scopeNotes));
    expect('mixed auths: built-in CommandCode pool keeps both accounts but reports 1 Reporting', mixedAuthState.quotaText.includes('2 Accounts') && mixedAuthState.quotaText.includes('1 Reporting'), mixedAuthState.quotaText.slice(0, 240));
    expect('mixed auths: reporting auth is quota-backed, failed auth stays usage-only', mixedAuthState.rows.some((r) => r[0] === 'CCPool · c.example' && r[2] === fixtureAccountValue('acct-good') && r[3] === 'Enabled · quota' && r[4] === 'CommandCode' && r[5] === '100') && mixedAuthState.rows.some((r) => r[2] === fixtureAccountValue('acct-bad') && r[3] === 'Enabled · usage only' && r[4] === '—' && r[5] === '200'), JSON.stringify(mixedAuthState.rows));
    expect('mixed auths: underdefined pricing marker/explanation on included usage-only visible line, title and accessible label', /\$0\.40\*/.test(mixedTile.line) && /pricing underdefined/.test(mixedTile.line) && /\$0\.40\* \(pricing underdefined; unpriced usage counted as \$0\)/.test(mixedTile.title) && /1 usage-only credential/.test(mixedTile.title) && /\$0\.90\* \(pricing underdefined; unpriced usage counted as \$0\)/.test(mixedTile.title) && mixedTile.aria === mixedTile.title, JSON.stringify(mixedTile));
    expect('mixed auths: underdefined pricing marker/explanation on excluded quota-backed visible scope note, title and accessible label', mixedAuthState.scopeNotes.length === 1 && /excluded \(100 requests, 1,000 tokens, \$0\.90\* \(pricing underdefined; unpriced usage counted as \$0\)\)/.test(mixedAuthState.scopeNotes[0].text) && /\$0\.90\* \(pricing underdefined; unpriced usage counted as \$0\)/.test(mixedTile.title) && /\$0\.90\* \(pricing underdefined; unpriced usage counted as \$0\)/.test(mixedTile.aria), JSON.stringify({ scope: mixedAuthState.scopeNotes, title: mixedTile.title }));
    expect('mixed auths: Active endpoints cost cells keep underdefined * markers for excluded quota and included usage-only rows', mixedAuthState.rows.some((r) => r[2] === fixtureAccountValue('acct-good') && r[8] === '$0.90*') && mixedAuthState.rows.some((r) => r[2] === fixtureAccountValue('acct-bad') && r[8] === '$0.40*'), JSON.stringify(mixedAuthState.rows));
    expect('mixed auths: idle zero-usage quota sibling counts in scope but stays cost-neutral (active underdefined subtotal/marker not erased)', mixedTile.excludedAuths === '2' && mixedTile.excludedRequests === '100' && /\$0\.40\* \(pricing underdefined\)/.test(mixedTile.line) && /\$0\.90\* \(pricing underdefined; unpriced usage counted as \$0\)/.test(mixedTile.title) && /\$0\.90\* \(pricing underdefined; unpriced usage counted as \$0\)/.test(mixedAuthState.scopeNotes[0].text) && !/cost unknown/.test(mixedTile.title) && !/cost unknown/.test(mixedAuthState.scopeNotes[0].text) && mixedAuthState.rows.length === 3 && mixedAuthState.rows.some((r) => r[2] === fixtureAccountValue('acct-idle') && r[3] === 'Enabled · quota' && r[4] === 'CommandCode' && r[5] === '0' && r[6] === '—' && r[7] === '0' && r[8] === '—'), JSON.stringify({ tile: mixedTile, scope: mixedAuthState.scopeNotes, rows: mixedAuthState.rows }));
    expect('mixed auths: no page errors', mixedAuthPage.errs.length === 0, JSON.stringify(mixedAuthPage.errs));
    await mixedAuthPage.m.close();

    // Unavailable endpoint activity: missing history / overlay failure must
    // render unknown metrics as — (never verified zero), keep configured rows
    // and quota metadata, and show explicit warning/availability notes.
    const missingUnavailablePage = await loadPage(390, UNAVAILABLE_MISSING_HISTORY_FIXTURE);
    const missingUnavailableState = await missingUnavailablePage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      return {
        activityTiles: document.querySelectorAll('#activityTiles .activity').length,
        activityUnavailableNotes: Array.from(document.querySelectorAll('#activityTiles .activity-unavailable-note')).map((n) => ({ text: n.textContent, role: n.getAttribute('role') })),
        endpointUnavailableNotes: Array.from(document.querySelectorAll('#endpointWrap .endpoint-unavailable-note')).map((n) => ({ text: n.textContent, role: n.getAttribute('role') })),
        truncationNotes: Array.from(document.querySelectorAll('#endpointWrap .endpoint-truncation-note')).map((n) => n.textContent),
        issues: document.getElementById('issuesWrap').textContent,
        rows: tables.length ? Array.from(tables[tables.length - 1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : [],
        summaryRequests: document.getElementById('requests').textContent,
        summaryTokens: document.getElementById('tokens').textContent
      };
    });
    expect('unavailable missing history: activity area/table show availability warning, no zero activity tiles, and configured rows preserve labels/quota metadata', missingUnavailableState.activityTiles === 0 && missingUnavailableState.activityUnavailableNotes.length === 1 && missingUnavailableState.activityUnavailableNotes[0].role === 'status' && /unavailable/.test(missingUnavailableState.activityUnavailableNotes[0].text) && /unknown, not zero/.test(missingUnavailableState.activityUnavailableNotes[0].text) && missingUnavailableState.endpointUnavailableNotes.length === 1 && /unknown, not zero/.test(missingUnavailableState.endpointUnavailableNotes[0].text) && /EasyCPA request history is unavailable/.test(missingUnavailableState.issues) && /Endpoint activity is unavailable/.test(missingUnavailableState.issues) && missingUnavailableState.rows.length === 2 && missingUnavailableState.rows[0][0] === 'Idle generic · idle.example' && missingUnavailableState.rows[0][3] === 'Enabled · usage only' && missingUnavailableState.rows[0][4] === '—' && missingUnavailableState.rows[1][0] === 'Quota idle · quota.example' && missingUnavailableState.rows[1][3] === 'Enabled · quota' && missingUnavailableState.rows[1][4] === 'CommandCode', JSON.stringify(missingUnavailableState));
    expect('unavailable missing history: request/success/token/cost table metrics render as — instead of misleading zero', missingUnavailableState.rows.every((r) => r[5] === '—' && r[6] === '—' && r[7] === '—' && r[8] === '—') && missingUnavailableState.summaryRequests !== '0' && missingUnavailableState.summaryTokens !== '0', JSON.stringify(missingUnavailableState));
    expect('unavailable missing history: no page errors', missingUnavailablePage.errs.length === 0, JSON.stringify(missingUnavailablePage.errs));
    await missingUnavailablePage.m.close();

    const overlayUnavailablePage = await loadPage(390, UNAVAILABLE_OVERLAY_FIXTURE);
    const overlayUnavailableState = await overlayUnavailablePage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      return {
        activityTiles: document.querySelectorAll('#activityTiles .activity').length,
        activityUnavailableNotes: Array.from(document.querySelectorAll('#activityTiles .activity-unavailable-note')).map((n) => ({ text: n.textContent, role: n.getAttribute('role') })),
        endpointUnavailableNotes: Array.from(document.querySelectorAll('#endpointWrap .endpoint-unavailable-note')).map((n) => ({ text: n.textContent, role: n.getAttribute('role') })),
        truncationNotes: Array.from(document.querySelectorAll('#endpointWrap .endpoint-truncation-note')).map((n) => n.textContent),
        issues: document.getElementById('issuesWrap').textContent,
        accountsText: document.getElementById('accountsWrap').textContent,
        modelsText: document.getElementById('modelsWrap').textContent,
        quotaText: document.getElementById('quotaWrap').textContent,
        rows: tables.length ? Array.from(tables[tables.length - 1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : [],
        summaryRequests: document.getElementById('requests').textContent,
        summaryTokens: document.getElementById('tokens').textContent
      };
    });
    expect('unavailable overlay timeout: nonzero summary/accounts/models/quota and truncation survive while zero endpoints render as unknown —', Number(overlayUnavailableState.summaryRequests.replace(/,/g, '')) === FIXTURE.summary.requests && Number(overlayUnavailableState.summaryTokens.replace(/,/g, '')) === FIXTURE.summary.total_tokens && overlayUnavailableState.accountsText.includes(fixtureAccountValue('acct-example')) && /example-model/.test(overlayUnavailableState.modelsText) && /CommandCode/.test(overlayUnavailableState.quotaText) && /Endpoint activity is unavailable/.test(overlayUnavailableState.issues) && overlayUnavailableState.activityTiles === 0 && overlayUnavailableState.activityUnavailableNotes.length === 1 && overlayUnavailableState.endpointUnavailableNotes.length === 1 && overlayUnavailableState.truncationNotes.length === 1 && /Showing 2 active endpoint rows; 4 rows omitted \(truncated\)/.test(overlayUnavailableState.truncationNotes[0]) && overlayUnavailableState.rows.length === 2 && overlayUnavailableState.rows.every((r) => r[5] === '—' && r[6] === '—' && r[7] === '—' && r[8] === '—'), JSON.stringify(overlayUnavailableState));
    expect('unavailable overlay timeout: no page errors', overlayUnavailablePage.errs.length === 0, JSON.stringify(overlayUnavailablePage.errs));
    await overlayUnavailablePage.m.close();

    const healthyIdlePage = await loadPage(390, HEALTHY_IDLE_FIXTURE);
    const healthyIdleState = await healthyIdlePage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      return {
        activityTiles: document.querySelectorAll('#activityTiles .activity').length,
        activityUnavailableNotes: document.querySelectorAll('#activityTiles .activity-unavailable-note').length,
        endpointUnavailableNotes: document.querySelectorAll('#endpointWrap .endpoint-unavailable-note').length,
        truncationNotes: document.querySelectorAll('#endpointWrap .endpoint-truncation-note').length,
        issues: document.getElementById('issuesWrap').textContent,
        rows: tables.length ? Array.from(tables[tables.length - 1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : []
      };
    });
    expect('healthy idle endpoint (overlay succeeded): normal numeric zero/idle rendering, no unavailable notes/warnings, unchanged summary', healthyIdleState.rows.length === 1 && healthyIdleState.rows[0][0] === 'Healthy Idle · healthy.example' && healthyIdleState.rows[0][3] === 'Enabled · usage only' && healthyIdleState.rows[0][4] === '—' && healthyIdleState.rows[0][5] === '0' && healthyIdleState.rows[0][6] === '—' && healthyIdleState.rows[0][7] === '0' && healthyIdleState.rows[0][8] === '—' && healthyIdleState.activityUnavailableNotes === 0 && healthyIdleState.endpointUnavailableNotes === 0 && healthyIdleState.truncationNotes === 0 && healthyIdleState.activityTiles === 0 && !/unavailable/i.test(healthyIdleState.issues), JSON.stringify(healthyIdleState));
    expect('healthy idle endpoint: no page errors', healthyIdlePage.errs.length === 0, JSON.stringify(healthyIdlePage.errs));
    await healthyIdlePage.m.close();

    // Ordinary non-mixed underpriced activity cards must show the warning
    // and pricing explanation without hover, wrapping inside auto-height cards
    // at narrow two-column width instead of clipping a fixed-height footer.
    const underdefPage = await loadPage(390, UNDERDEFINED_ACTIVITY_FIXTURE);
    const underdefState = await underdefPage.m.evaluate(() => {
      const grid = document.getElementById('activityTiles');
      const gridRect = grid.getBoundingClientRect();
      const cards = Array.from(grid.querySelectorAll('.activity')).map((card) => {
        const line = card.querySelector('.activity-line');
        const lr = line.getBoundingClientRect();
        const cr = card.getBoundingClientRect();
        const lineStyle = getComputedStyle(line);
        const cardStyle = getComputedStyle(card);
        const hit = document.elementFromPoint(lr.left + Math.min(lr.width / 2, 40), lr.top + lr.height / 2);
        return {
          lineText: line.textContent,
          title: card.title,
          aria: card.getAttribute('aria-label'),
          lineWhiteSpace: lineStyle.whiteSpace,
          lineOverflow: lineStyle.overflow,
          lineOverflowWrap: lineStyle.overflowWrap,
          cardOverflow: cardStyle.overflow,
          cardHeight: cr.height,
          cardRect: { left: cr.left, top: cr.top, right: cr.right, bottom: cr.bottom, width: cr.width, height: cr.height },
          lineRect: { left: lr.left, top: lr.top, right: lr.right, bottom: lr.bottom, width: lr.width, height: lr.height },
          lineInsideCard: lr.left >= cr.left - 1 && lr.right <= cr.right + 1 && lr.top >= cr.top - 1 && lr.bottom <= cr.bottom + 1,
          cardInsideGrid: cr.left >= gridRect.left - 1 && cr.right <= gridRect.right + 1 && cr.top >= gridRect.top - 1 && cr.bottom <= gridRect.bottom + 1,
          lineInsideGrid: lr.left >= gridRect.left - 1 && lr.right <= gridRect.right + 1 && lr.top >= gridRect.top - 1 && lr.bottom <= gridRect.bottom + 1,
          lineNotClipped: line.scrollWidth <= line.clientWidth + 1 && line.scrollHeight <= line.clientHeight + 1,
          cardNotClipped: card.scrollWidth <= card.clientWidth + 1 && card.scrollHeight <= card.clientHeight + 1,
          lineHit: !!hit && (line === hit || line.contains(hit)),
        };
      });
      return {
        cardCount: cards.length,
        gridRect: { left: gridRect.left, top: gridRect.top, right: gridRect.right, bottom: gridRect.bottom, width: gridRect.width, height: gridRect.height },
        gridColumns: getComputedStyle(grid).gridTemplateColumns,
        gridNoHorizontalOverflow: grid.scrollWidth <= grid.clientWidth + 1,
        cards,
      };
    });
    expect('ordinary underpriced activity cards: narrow two-column layout shows warning marker and explanation visibly inside auto-height card/grid bounds', underdefState.cardCount === 2 && underdefState.gridColumns.trim().split(/\s+/).length === 2 && underdefState.gridNoHorizontalOverflow && underdefState.cards.every((c) => /\$0\.(40|20)\*/.test(c.lineText) && /\(pricing underdefined\)/.test(c.lineText) && /\(pricing underdefined; unpriced usage counted as \$0\)/.test(c.title) && c.aria === c.title && c.lineInsideCard && c.cardInsideGrid && c.lineInsideGrid && c.lineNotClipped && c.cardNotClipped && c.lineHit && c.cardHeight > 54 && c.lineWhiteSpace === 'normal' && c.lineOverflow === 'visible' && c.lineOverflowWrap === 'anywhere' && c.cardOverflow === 'visible') && Math.abs(underdefState.cards[0].cardRect.top - underdefState.cards[1].cardRect.top) <= 1 && underdefState.cards[1].cardRect.left > underdefState.cards[0].cardRect.right, JSON.stringify(underdefState));
    expect('ordinary underpriced activity cards: no page errors', underdefPage.errs.length === 0, JSON.stringify(underdefPage.errs));
    await underdefPage.m.close();

    const sameHostPage = await loadPage(390, SAME_HOST_ENDPOINT_FIXTURE);
    const sameHostState = await sameHostPage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      return {
        activityTiles: Array.from(document.querySelectorAll('#activityTiles .activity')).map((t) => ({
          label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent,
          line: t.querySelector('.activity-line').textContent, title: t.title
        })),
        rows: tables[1] ? Array.from(tables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : []
      };
    });
    const sameHostValues = sameHostState.activityTiles.map((t) => t.value).sort();
    const sameHostLabels = ['Same · same.example · ep-3073eb440ac741f40000000000000000', 'Same · same.example · ep-6cafadf9de1224eb0000000000000000', 'Same · same.example · ep-261de182e58ec36c0000000000000000', 'Same · same.example · ep-1e4a3f1fcd6341650000000000000000'];
    const sameHostLabelSet = sameHostState.activityTiles.map((t) => t.label).sort();
    const sameHostSortedLabels = sameHostLabels.slice().sort();
    expect('same-host endpoints: opaque endpoint_id + full-base opaque discriminator split same name/provider/host into four unmerged tiles', sameHostState.activityTiles.length === 4 && JSON.stringify(sameHostLabelSet) === JSON.stringify(sameHostSortedLabels) && JSON.stringify(sameHostValues) === JSON.stringify(['11', '13', '5', '7']) && sameHostState.activityTiles.some((t) => t.label === sameHostLabels[0] && t.value === '5' && t.line.includes('500 tok') && t.line.includes('$1.50')) && sameHostState.activityTiles.some((t) => t.label === sameHostLabels[1] && t.value === '7' && t.line.includes('700 tok') && t.line.includes('$2.50')) && sameHostState.activityTiles.some((t) => t.label === sameHostLabels[2] && t.value === '11' && t.line.includes('1,100 tok') && t.line.includes('$3.00')) && sameHostState.activityTiles.some((t) => t.label === sameHostLabels[3] && t.value === '13' && t.line.includes('1,300 tok') && t.line.includes('$4.00')), JSON.stringify(sameHostState.activityTiles));
    const sameHostRowsByLabel = {};
    sameHostState.rows.forEach((r) => { sameHostRowsByLabel[r[0]] = r; });
    expect('same-host endpoints: every activity tile label matches its Active endpoints table row via the same credential-free discriminator', sameHostLabels.every((label) => !!sameHostRowsByLabel[label] && sameHostState.activityTiles.some((t) => t.label === label) && sameHostRowsByLabel[label][1] === 'openai-compatible-same' && sameHostRowsByLabel[label][3] === 'Enabled · usage only' && sameHostRowsByLabel[label][4] === '—'), JSON.stringify({ tiles: sameHostState.activityTiles.map((t) => t.label), rows: sameHostState.rows.map((r) => r[0]) }));
    expect('same-host endpoints: active rows stay separate with unmerged requests/tokens/cost and matching accounts', sameHostState.rows.length === 4 && sameHostRowsByLabel[sameHostLabels[0]][2] === fixtureAccountValue('acct-port-a') && sameHostRowsByLabel[sameHostLabels[0]][5] === '5' && sameHostRowsByLabel[sameHostLabels[0]][7] === '500' && sameHostRowsByLabel[sameHostLabels[0]][8] === '$1.50' && sameHostRowsByLabel[sameHostLabels[1]][2] === fixtureAccountValue('acct-port-b') && sameHostRowsByLabel[sameHostLabels[1]][5] === '7' && sameHostRowsByLabel[sameHostLabels[1]][7] === '700' && sameHostRowsByLabel[sameHostLabels[1]][8] === '$2.50' && sameHostRowsByLabel[sameHostLabels[2]][2] === fixtureAccountValue('acct-path-a') && sameHostRowsByLabel[sameHostLabels[2]][5] === '11' && sameHostRowsByLabel[sameHostLabels[2]][7] === '1,100' && sameHostRowsByLabel[sameHostLabels[2]][8] === '$3.00' && sameHostRowsByLabel[sameHostLabels[3]][2] === fixtureAccountValue('acct-path-b') && sameHostRowsByLabel[sameHostLabels[3]][5] === '13' && sameHostRowsByLabel[sameHostLabels[3]][7] === '1,300' && sameHostRowsByLabel[sameHostLabels[3]][8] === '$4.00', JSON.stringify(sameHostState.rows));
    expect('same-host endpoints: no duplicate labels, only opaque ep- hash discriminators and no raw path/credential text in labels', new Set(sameHostLabelSet).size === 4 && sameHostState.activityTiles.every((t) => / · ep-[0-9a-f]{32}$/.test(t.label) && !/same-port-|same-path-|port-8000|port-9000|path-a|path-b/.test(t.label.replace('same.example', ''))) && sameHostState.rows.every((r) => / · ep-[0-9a-f]{32}$/.test(r[0]) && !/same-port-|same-path-|port-8000|port-9000|path-a|path-b/.test(r[0].replace('same.example', ''))), JSON.stringify({ tiles: sameHostState.activityTiles.map((t) => t.label), rows: sameHostState.rows.map((r) => r[0]) }));
    expect('same-host endpoints: no page errors', sameHostPage.errs.length === 0, JSON.stringify(sameHostPage.errs));
    await sameHostPage.m.close();

    // ---- Standard /v1 vs /provider/v1 backend-label collision regression ----
    const stdPage = await loadPage(390, STANDARD_COLLISION_FIXTURE);
    const stdState = await stdPage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      return {
        pageText: document.body.textContent,
        tiles: Array.from(document.querySelectorAll('#activityTiles .activity')).map((t) => ({
          label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent,
          line: t.querySelector('.activity-line').textContent
        })),
        rows: tables[1] ? Array.from(tables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : []
      };
    });
    const stdRowsByLabel = {};
    stdState.rows.forEach((r) => { stdRowsByLabel[r[0]] = r; });
    expect('standard-path collision: distinct backend labels are used verbatim by tiles and Active endpoints rows', stdState.tiles.length === 2 && stdState.rows.length === 2 && JSON.stringify(stdState.tiles.map((t) => t.label).sort()) === JSON.stringify(STANDARD_COLLISION_LABELS.slice().sort()) && STANDARD_COLLISION_LABELS.every((label) => !!stdRowsByLabel[label] && stdState.tiles.some((t) => t.label === label)), JSON.stringify({ tiles: stdState.tiles, rows: stdState.rows }));
    const stdLabelText = stdState.tiles.map((t) => t.label + ' ' + t.line).join(' ') + ' ' + Object.keys(stdRowsByLabel).join(' ');
    expect('standard-path collision: totals stay separate and labels expose no raw /v1 or /provider/v1 path text', stdRowsByLabel[STANDARD_COLLISION_LABELS[0]][5] === '9' && stdRowsByLabel[STANDARD_COLLISION_LABELS[0]][7] === '900' && stdRowsByLabel[STANDARD_COLLISION_LABELS[0]][8] === '$1.25' && stdRowsByLabel[STANDARD_COLLISION_LABELS[1]][5] === '17' && stdRowsByLabel[STANDARD_COLLISION_LABELS[1]][7] === '1,700' && stdRowsByLabel[STANDARD_COLLISION_LABELS[1]][8] === '$2.50' && !stdLabelText.includes('/v1') && !stdLabelText.includes('/provider/v1'), JSON.stringify({ tiles: stdState.tiles, rows: stdState.rows }));
    expect('standard-path collision: no page errors', stdPage.errs.length === 0, JSON.stringify(stdPage.errs));
    await stdPage.m.close();

    // ---- Combined-set codex/Codex label collision + Pool/pool canonical label ----
    const codexHistoryPage = await loadPage(390, CODEX_HISTORY_LABEL_FIXTURE);
    const codexHistoryState = await codexHistoryPage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      return {
        payload: JSON.stringify(window.__dashboardPayload || {}),
        tiles: Array.from(document.querySelectorAll('#activityTiles .activity')).map((t) => ({ label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent, disc: t.getAttribute('data-endpoint-discriminator') })),
        rows: tables[1] ? Array.from(tables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : [],
        credentials: Array.from(document.querySelectorAll('#endpointWrap table')).length ? Array.from(tables[1].tBodies[0].rows).map((tr) => tr.children[2].textContent) : []
      };
    });
    const codexHistoryRowsByLabel = {};
    codexHistoryState.rows.forEach((r) => { codexHistoryRowsByLabel[r[0]] = r; });
    expect('codex/Codex combined labels: distinct backend suffixed labels render identically in tiles and table rows', codexHistoryState.tiles.length === 2 && codexHistoryState.rows.length === 2 && JSON.stringify(codexHistoryState.tiles.map((t) => t.label).sort()) === JSON.stringify(CODEX_HISTORY_LABELS.slice().sort()) && CODEX_HISTORY_LABELS.every((label) => !!codexHistoryRowsByLabel[label] && codexHistoryState.tiles.some((t) => t.label === label && t.disc === label.slice(label.lastIndexOf(' · ') + 3))), JSON.stringify({ tiles: codexHistoryState.tiles, rows: codexHistoryState.rows }));
    expect('codex/Codex combined labels: totals stay separate and no raw auth_index is used', codexHistoryState.tiles.some((t) => t.label === CODEX_HISTORY_LABELS[0] && t.value === '3') && codexHistoryState.tiles.some((t) => t.label === CODEX_HISTORY_LABELS[1] && t.value === '7') && codexHistoryRowsByLabel[CODEX_HISTORY_LABELS[0]][5] === '3' && codexHistoryRowsByLabel[CODEX_HISTORY_LABELS[0]][7] === '330' && codexHistoryRowsByLabel[CODEX_HISTORY_LABELS[1]][5] === '7' && codexHistoryRowsByLabel[CODEX_HISTORY_LABELS[1]][7] === '770' && CODEX_HISTORY_LABEL_FIXTURE.endpoint_activity.length === 2 && CODEX_HISTORY_LABEL_FIXTURE.endpoint_activity.every((e) => /^cred-[0-9a-f]{32}$/.test(e.credential_id) && !Object.prototype.hasOwnProperty.call(e, 'auth_index')) && CODEX_HISTORY_LABEL_FIXTURE.endpoint_activity[0].credential_id !== CODEX_HISTORY_LABEL_FIXTURE.endpoint_activity[1].credential_id && !JSON.stringify(codexHistoryState).includes('auth_index'), JSON.stringify(codexHistoryState));
    expect('codex/Codex combined labels: no page errors', codexHistoryPage.errs.length === 0, JSON.stringify(codexHistoryPage.errs));
    await codexHistoryPage.m.close();

    const poolCanonicalPage = await loadPage(390, POOL_CANONICAL_FIXTURE);
    const poolCanonicalState = await poolCanonicalPage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      return {
        tiles: Array.from(document.querySelectorAll('#activityTiles .activity')).map((t) => ({ label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent })),
        rows: tables[1] ? Array.from(tables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : [],
        credentials: Array.from(document.querySelectorAll('#endpointWrap table')).length ? Array.from(tables[1].tBodies[0].rows).map((tr) => tr.children[2].textContent) : []
      };
    });
    expect('Pool/pool canonical identity: one shared canonical label and one aggregated activity tile', poolCanonicalState.tiles.length === 1 && poolCanonicalState.tiles[0].label === 'Pool · pool.example' && poolCanonicalState.tiles[0].value === '300', JSON.stringify(poolCanonicalState.tiles));
    expect('Pool/pool canonical identity: both table rows consume the exact tile label with separate totals and keyed accounts', poolCanonicalState.rows.length === 2 && poolCanonicalState.rows.every((r) => r[0] === 'Pool · pool.example') && poolCanonicalState.rows[0][5] === '100' && poolCanonicalState.rows[1][5] === '200' && poolCanonicalState.rows[0][7] === '1,100' && poolCanonicalState.rows[1][7] === '2,200' && poolCanonicalState.rows[0][2] === fixtureAccountValue('acct-pool-a') && poolCanonicalState.rows[1][2] === fixtureAccountValue('acct-pool-b'), JSON.stringify(poolCanonicalState));
    expect('Pool/pool canonical identity: fixture credential_ids are distinct keyed opaque IDs, never raw auth_index', POOL_CANONICAL_FIXTURE.endpoint_activity.length === 2 && POOL_CANONICAL_FIXTURE.endpoint_activity.every((e) => /^cred-[0-9a-f]{32}$/.test(e.credential_id) && !Object.prototype.hasOwnProperty.call(e, 'auth_index')) && POOL_CANONICAL_FIXTURE.endpoint_activity[0].credential_id !== POOL_CANONICAL_FIXTURE.endpoint_activity[1].credential_id, JSON.stringify(POOL_CANONICAL_FIXTURE.endpoint_activity));
    expect('Pool/pool canonical identity: no raw auth_index in payload or page', !JSON.stringify(poolCanonicalState).includes('auth_index'), JSON.stringify(poolCanonicalState));
    expect('Pool/pool canonical identity: no page errors', poolCanonicalPage.errs.length === 0, JSON.stringify(poolCanonicalPage.errs));
    await poolCanonicalPage.m.close();

    const poolHostCasePage = await loadPage(390, POOL_HOST_CASE_FIXTURE);
    const poolHostCaseState = await poolHostCasePage.m.evaluate((fx) => {
      const tables = document.querySelectorAll('#endpointWrap table');
      const rowNodes = tables[1] ? Array.from(tables[1].tBodies[0].rows) : [];
      return {
        pageText: Array.from(document.querySelectorAll('#summary, .section')).map((n) => n.textContent).join(' '),
        tiles: Array.from(document.querySelectorAll('#activityTiles .activity')).map((t) => ({ label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent })),
        rows: rowNodes.map((tr) => Array.from(tr.children).map((td) => td.textContent)),
        activityText: Array.from(document.querySelectorAll('#activityTiles .activity')).map((n) => n.textContent).join(' ') + ' ' + (tables[1] ? tables[1].textContent : ''),
        endpointIds: fx.endpoint_activity.map((e) => e.endpoint_id),
      };
    }, POOL_HOST_CASE_FIXTURE);
    expect('Pool host-case canonical identity: one shared lowercase-host label and one aggregated activity tile', poolHostCaseState.tiles.length === 1 && poolHostCaseState.tiles[0].label === 'Pool · pool.example' && poolHostCaseState.tiles[0].value === '330', JSON.stringify(poolHostCaseState.tiles));
    expect('Pool host-case canonical identity: tile label exactly matches both table row labels with separate per-credential totals', poolHostCaseState.rows.length === 2 && poolHostCaseState.rows.every((r) => r[0] === poolHostCaseState.tiles[0].label) && poolHostCaseState.rows[0][5] === '110' && poolHostCaseState.rows[1][5] === '220' && poolHostCaseState.rows[0][7] === '11,000' && poolHostCaseState.rows[1][7] === '22,000' && poolHostCaseState.rows[0][2] === fixtureAccountValue('acct-host-case-a') && poolHostCaseState.rows[1][2] === fixtureAccountValue('acct-host-case-b'), JSON.stringify(poolHostCaseState));
    expect('Pool host-case canonical identity: endpoint IDs match, credentials are distinct keyed IDs, no raw host casing/path/secret/auth_index appears', poolHostCaseState.endpointIds.length === 2 && poolHostCaseState.endpointIds.every((id) => id === 'ep-88888888888888888888888888888888') && POOL_HOST_CASE_FIXTURE.endpoint_activity.length === 2 && POOL_HOST_CASE_FIXTURE.endpoint_activity.every((e) => /^cred-[0-9a-f]{32}$/.test(e.credential_id) && !Object.prototype.hasOwnProperty.call(e, 'auth_index')) && POOL_HOST_CASE_FIXTURE.endpoint_activity[0].host === 'Pool.Example' && POOL_HOST_CASE_FIXTURE.endpoint_activity[1].host === 'pool.example' && POOL_HOST_CASE_FIXTURE.endpoint_activity[0].credential_id !== POOL_HOST_CASE_FIXTURE.endpoint_activity[1].credential_id && !JSON.stringify(poolHostCaseState).includes('Pool.Example') && !JSON.stringify(poolHostCaseState).includes('auth_index') && !poolHostCaseState.activityText.includes('https://') && !poolHostCaseState.activityText.includes('/v1') && !poolHostCaseState.activityText.includes('secret'), JSON.stringify(poolHostCaseState));
    expect('Pool host-case canonical identity: no page errors', poolHostCasePage.errs.length === 0, JSON.stringify(poolHostCasePage.errs));
    await poolHostCasePage.m.close();

    // ---- Narrow viewport: discriminator suffix must be visibly inside tile/row boxes ----
    const narrowDiscPage = await loadPage(320, NARROW_DISCRIMINATOR_FIXTURE);
    const narrowDiscState = await narrowDiscPage.m.evaluate(() => {
      function suffixInfo(el, suffix, box) {
        const text = el.textContent || '';
        if (!suffix || text.indexOf(suffix) < 0) return { found: false, suffix };
        const range = document.createRange();
        let foundNode = false;
        const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node; node = walker.nextNode()) {
          const at = node.nodeValue.indexOf(suffix);
          if (at >= 0) {
            range.setStart(node, at);
            range.setEnd(node, at + suffix.length);
            foundNode = true;
            break;
          }
        }
        if (!foundNode) return { found: false, suffix };
        const rects = Array.from(range.getClientRects()).filter((r) => r.width > 0 && r.height > 0);
        const b = box.getBoundingClientRect();
        const inside = rects.length > 0 && rects.every((r) => r.left >= b.left - 1 && r.right <= b.right + 1 && r.top >= b.top - 1 && r.bottom <= b.bottom + 1 && r.width > 0 && r.height > 0);
        const lb = el.getBoundingClientRect();
        return {
          found: true, suffix, rects: rects.length, inside,
          boxW: b.width, boxH: b.height, labelW: lb.width, labelH: lb.height,
          first: rects[0] ? { left: rects[0].left, right: rects[0].right, top: rects[0].top, bottom: rects[0].bottom } : null
        };
      }
      const tables = document.querySelectorAll('#endpointWrap table');
      const tileNodes = Array.from(document.querySelectorAll('#activityTiles .activity'));
      const rowNodes = tables[1] ? Array.from(tables[1].tBodies[0].rows) : [];
      return {
        viewport: { w: window.innerWidth, h: window.innerHeight },
        tiles: tileNodes.map((t) => {
          const label = t.querySelector('.label');
          const disc = t.getAttribute('data-endpoint-discriminator') || '';
          return {
            text: label.textContent, disc, labelWhiteSpace: getComputedStyle(label).whiteSpace,
            labelInBox: suffixInfo(label, label.textContent, t),
            discInBox: suffixInfo(label, disc, t),
            fits: t.scrollWidth <= t.clientWidth + 1 && t.scrollHeight <= t.clientHeight + 1
          };
        }),
        rows: rowNodes.map((tr) => {
          const cell = tr.children[0];
          const disc = cell.getAttribute('data-endpoint-discriminator') || '';
          return {
            text: cell.textContent, disc, labelWhiteSpace: getComputedStyle(cell).whiteSpace,
            labelInBox: suffixInfo(cell, cell.textContent, cell),
            discInBox: suffixInfo(cell, disc, cell)
          };
        })
      };
    });
    const narrowTileDiscs = narrowDiscState.tiles.map((t) => t.disc);
    const narrowRowDiscs = narrowDiscState.rows.map((r) => r.disc);
    expect('narrow visibility: two distinct opaque suffixes render in tiles and table rows at 320px', narrowDiscState.tiles.length === 2 && narrowDiscState.rows.length === 2 && narrowTileDiscs.every((d) => /^ep-[0-9a-f]{32}$/.test(d)) && JSON.stringify(narrowTileDiscs.slice().sort()) === JSON.stringify(narrowRowDiscs.slice().sort()) && new Set(narrowTileDiscs).size === 2, JSON.stringify(narrowDiscState));
    expect('narrow visibility: discriminator suffix is visibly inside every tile bounding box without ellipsis clipping', narrowDiscState.tiles.every((t) => t.labelInBox.found && t.labelInBox.inside && t.discInBox.found && t.discInBox.inside && t.fits && t.labelWhiteSpace !== 'nowrap'), JSON.stringify(narrowDiscState.tiles));
    expect('narrow visibility: discriminator suffix is visibly inside every Active endpoints row/cell bounding box', narrowDiscState.rows.every((r) => r.labelInBox.found && r.labelInBox.inside && r.discInBox.found && r.discInBox.inside), JSON.stringify(narrowDiscState.rows));
    expect('narrow visibility: tile labels exactly match the table row labels', narrowDiscState.tiles.every((t) => narrowDiscState.rows.some((r) => r.text === t.text)), JSON.stringify({ tiles: narrowDiscState.tiles.map((t) => t.text), rows: narrowDiscState.rows.map((r) => r.text) }));
    expect('narrow visibility: no page errors', narrowDiscPage.errs.length === 0, JSON.stringify(narrowDiscPage.errs));
    await narrowDiscPage.m.close();

    // ---- Secret-path and normalize-similar raw path discriminator regressions ----
    const discriminatorPage = await loadPage(390, DISCRIMINATOR_SECRET_FIXTURE);
    const discriminatorState = await discriminatorPage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      return {
        pageText: document.body.textContent,
        tiles: Array.from(document.querySelectorAll('#activityTiles .activity')).map((t) => ({
          label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent,
          line: t.querySelector('.activity-line').textContent, title: t.title
        })),
        rows: tables[1] ? Array.from(tables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : []
      };
    });
    const secretLabels = [
      'Secret · same.example · ep-ed325ffafc31197a0000000000000000',
      'SamePaths · same.example · ep-9b504c7b483602e60000000000000000',
      'SamePaths · same.example · ep-d8e7a526149f99e20000000000000000'
    ];
    const secretRowsByLabel = {};
    discriminatorState.rows.forEach((r) => { secretRowsByLabel[r[0]] = r; });
    const fixturePayload = JSON.stringify(DISCRIMINATOR_SECRET_FIXTURE) + JSON.stringify(discriminatorState);
    const secretDiscriminators = secretLabels.map((label) => label.slice(label.lastIndexOf(' · ') + 3));
    const secretProviders = ['openai-compatible-secret', 'openai-compatible-samepaths', 'openai-compatible-samepaths'];
    expect('secret-path endpoints: only opaque ep- hash labels render (dummy secret path/raw paths absent from fixture payload, endpoint JSON and DOM text)', secretDiscriminators.every((id) => /^ep-[0-9a-f]{32}$/.test(id) && fixturePayload.includes(id)) && secretLabels.every((label) => discriminatorState.tiles.some((t) => t.label === label) && !!secretRowsByLabel[label]) && !fixturePayload.includes(DISCRIMINATOR_SECRET_RAW_PATH) && !fixturePayload.includes('sk-dum') && !fixturePayload.includes('/provider/v1') && !fixturePayload.includes('/foo/bar') && !fixturePayload.includes('/foo-bar') && !discriminatorState.pageText.includes(DISCRIMINATOR_SECRET_RAW_PATH) && !discriminatorState.pageText.includes('sk-dum') && !discriminatorState.pageText.includes('/foo/bar') && !discriminatorState.pageText.includes('/foo-bar'), JSON.stringify({ labels: secretLabels, discriminators: secretDiscriminators, payloadContainsSecret: fixturePayload.includes('sk-dum'), tiles: discriminatorState.tiles }));
    expect('secret-path endpoints: opaque discriminator is present, distinct and identical between every tile and Active endpoints row', discriminatorState.tiles.length === 3 && discriminatorState.rows.length === 3 && new Set(discriminatorState.tiles.map((t) => t.label)).size === 3 && new Set(secretDiscriminators).size === 3 && secretLabels.every((label, i) => discriminatorState.tiles.some((t) => t.label === label) && secretRowsByLabel[label][0] === label && secretRowsByLabel[label][1] === secretProviders[i] && secretRowsByLabel[label][3] === 'Enabled · usage only' && secretRowsByLabel[label][4] === '—'), JSON.stringify({ tiles: discriminatorState.tiles.map((t) => ({ label: t.label, title: t.title })), rows: discriminatorState.rows.map((r) => r[0]) }));
    expect('secret-path endpoints: normalize-similar raw paths (/foo/bar vs /foo-bar) stay separate with distinct opaque labels and separate requests/tokens/cost', secretRowsByLabel[secretLabels[1]][2] === fixtureAccountValue('acct-slash') && secretRowsByLabel[secretLabels[1]][5] === '17' && secretRowsByLabel[secretLabels[1]][7] === '1,700' && secretRowsByLabel[secretLabels[1]][8] === '$3.25' && secretRowsByLabel[secretLabels[2]][2] === fixtureAccountValue('acct-dash') && secretRowsByLabel[secretLabels[2]][5] === '19' && secretRowsByLabel[secretLabels[2]][7] === '1,900' && secretRowsByLabel[secretLabels[2]][8] === '$4.50' && secretRowsByLabel[secretLabels[0]][2] === fixtureAccountValue('acct-secret-path') && secretRowsByLabel[secretLabels[0]][5] === '4' && secretRowsByLabel[secretLabels[0]][7] === '400' && secretRowsByLabel[secretLabels[0]][8] === '$1.25' && discriminatorState.tiles.some((t) => t.label === secretLabels[1] && t.value === '17' && t.line.includes('1,700 tok') && t.line.includes('$3.25')) && discriminatorState.tiles.some((t) => t.label === secretLabels[2] && t.value === '19' && t.line.includes('1,900 tok') && t.line.includes('$4.50')), JSON.stringify({ tiles: discriminatorState.tiles, rows: discriminatorState.rows }));
    expect('secret-path endpoints: no page errors', discriminatorPage.errs.length === 0, JSON.stringify(discriminatorPage.errs));
    await discriminatorPage.m.close();

    // ---- High-cardinality active endpoints: separate wrapping activity grid ----
    async function highCardStateFor(width) {
      const page = await loadPage(width, HIGH_CARD_ACTIVITY_FIXTURE);
      await page.m.screenshot({ path: path.join(outAbs, 'high-card-w-' + width + '.png') });
      const state = await page.m.evaluate(() => {
        const EPS = 0.01;
        const summary = document.getElementById('summary');
        const flatten = (root) => Array.from(root.children).flatMap((k) => {
          const d = getComputedStyle(k).display;
          if (d === 'contents') return Array.from(k.children);
          if (k.id === 'activityTiles' && d === 'grid') return Array.from(k.children);
          return [k];
        });
        const kids = flatten(summary);
        const items = kids.map((k) => {
          const b = k.getBoundingClientRect();
          const line = k.querySelector('.activity-line');
          return {
            key: k.id || (k.querySelector('.value') && k.querySelector('.value').id) || (k.classList.contains('period-control') ? 'period-control' : k.className),
            top: b.top, left: b.left, right: b.right, bottom: b.bottom, w: b.width, h: b.height,
            label: k.querySelector('.label') ? k.querySelector('.label').textContent : '',
            value: k.querySelector('.value') ? k.querySelector('.value').textContent : '',
            line: line ? line.textContent : '',
            lineFits: !line || line.scrollWidth <= line.clientWidth + 1,
            contentFits: k.scrollWidth <= k.clientWidth + 1 && k.scrollHeight <= k.clientHeight + 1
          };
        });
        let overlap = 0;
        for (let i = 0; i < kids.length; i++) for (let j = i + 1; j < kids.length; j++) {
          const a = kids[i].getBoundingClientRect(), b = kids[j].getBoundingClientRect();
          if (a.left < b.right - EPS && b.left < a.right - EPS && a.top < b.bottom - EPS && b.top < a.bottom - EPS) overlap++;
        }
        const sr = summary.getBoundingClientRect();
        const controls = ['refresh', 'period', 'forget'].map((id) => {
          const el = document.getElementById(id);
          const box = (id === 'period' ? el.closest('.period-control') : el);
          const b = box.getBoundingClientRect();
          const cx = b.left + b.width / 2, cy = b.top + b.height / 2;
          const hit = document.elementFromPoint(cx, cy);
          return {
            id, w: b.width, h: b.height, disabled: !!el.disabled,
            visible: b.width > 0 && b.height > 0 && b.top >= sr.top - EPS && b.bottom <= sr.bottom + EPS &&
              b.left >= sr.left - EPS && b.right <= sr.right + EPS && b.top >= 0 && b.bottom <= window.innerHeight,
            hit: !!hit && (el === hit || el.contains(hit) || box === hit || box.contains(hit))
          };
        });
        const stats = ['requests', 'tokens'].map((id) => {
          const value = document.getElementById(id), box = value.parentElement, b = box.getBoundingClientRect();
          return { id, w: b.width, value: value.textContent, label: box.querySelector('.label').textContent };
        });
        const quota = Array.from(document.querySelectorAll('#quotaTiles .weekly')).map((k) => {
          const b = k.getBoundingClientRect();
          return { w: b.width, label: k.querySelector('.label').textContent, value: k.querySelector('.value').textContent, meter: !!k.querySelector('meter') };
        });
        const activity = items.filter((i) => i.key.startsWith('activity-tile-'));
        const primaryBottoms = items.filter((i) => !i.key.startsWith('activity-tile-')).map((i) => i.bottom);
        const primaryBottom = Math.max.apply(null, primaryBottoms);
        const grid = document.getElementById('activityTiles');
        const gr = grid.getBoundingClientRect();
        const rows = new Set(activity.map((i) => Math.round(i.top))).size;
        const gridStyle = getComputedStyle(grid);
        return {
          summaryOverflowX: summary.scrollWidth > summary.clientWidth + 1,
          pageOverflowX: document.documentElement.scrollWidth > window.innerWidth + 1,
          overlap, controls, stats, quota, activity,
          activityRows: rows,
          gridDisplay: gridStyle.display,
          gridColumns: gridStyle.gridTemplateColumns.split(' ').filter(Boolean).length,
          gridBelowPrimary: gr.top >= primaryBottom - EPS,
          gridWidth: gr.width,
          summaryWidth: summary.clientWidth
        };
      });
      await page.m.close();
      return { state, errs: page.errs };
    }
    for (const w of [320, 380, 381, 390, 420, 650, 651, 900, 901, 1180]) {
      const hc = await highCardStateFor(w);
      const s = hc.state;
      const prefix = 'high-card width ' + w;
      expect(prefix + ': no page errors', hc.errs.length === 0, JSON.stringify(hc.errs));
      expect(prefix + ': no horizontal overflow in summary or page', !s.summaryOverflowX && !s.pageOverflowX, JSON.stringify({ summaryOverflowX: s.summaryOverflowX, pageOverflowX: s.pageOverflowX }));
      expect(prefix + ': no tile overlap with many active endpoints', s.overlap === 0, JSON.stringify(s.activity));
      expect(prefix + ': all 15 usage-only activity tiles render readable nonempty labels/values/lines at >=160px min width', s.activity.length === 15 && s.activity.every((x) => x.label.trim() && x.value.trim() && x.line.trim() && x.lineFits && x.contentFits && x.w >= 160 - 0.5), JSON.stringify({ count: s.activity.length, widths: s.activity.map((x) => x.w), activity: s.activity }));
      expect(prefix + ': summary/stat/quota cards keep readable widths and nonempty values', s.stats.length === 2 && s.stats.every((x) => x.w >= 72 && x.label.trim() && x.value.trim()) && s.quota.length === 2 && s.quota.every((x) => x.w >= 130 && x.label.trim() && x.value.trim() && x.meter), JSON.stringify({ stats: s.stats, quota: s.quota }));
      expect(prefix + ': refresh/period/logout controls remain visible, enabled and hit-test reachable', s.controls.length === 3 && s.controls.every((x) => x.visible && x.hit && x.w >= 54 && x.h >= 54 && !x.disabled), JSON.stringify({ controls: s.controls, summaryWidth: s.summaryWidth }));
      expect(prefix + ': activity tiles wrap in a separate grid below primary quota/stat controls', s.gridDisplay === 'grid' && s.gridBelowPrimary && s.activityRows >= 3 && s.gridColumns >= 1, JSON.stringify({ display: s.gridDisplay, cols: s.gridColumns, rows: s.activityRows, gridBelowPrimary: s.gridBelowPrimary, gridWidth: s.gridWidth }));
    }

    // Sticky-toolbar scroll regression: a high-cardinality activity grid has
    // its own vertical scroll region; scrolling it to the bottom must not
    // move or hide Refresh, period selector, or Log out in the primary sticky
    // control region.
    const scrollPage = await loadPage(390, HIGH_CARD_ACTIVITY_FIXTURE);
    const scrollState = await scrollPage.m.evaluate(async () => {
      const EPS = 0.01;
      const summary = document.getElementById('summary');
      const grid = document.getElementById('activityTiles');
      const controlState = () => ['refresh', 'period', 'forget'].map((id) => {
        const el = document.getElementById(id);
        const box = (id === 'period' ? el.closest('.period-control') : el);
        const b = box.getBoundingClientRect();
        const sr = summary.getBoundingClientRect();
        const cx = b.left + b.width / 2, cy = b.top + b.height / 2;
        const hit = document.elementFromPoint(cx, cy);
        return {
          id, left: b.left, top: b.top, width: b.width, height: b.height,
          disabled: !!el.disabled,
          visible: b.width > 0 && b.height > 0 && b.top >= sr.top - EPS && b.bottom <= sr.bottom + EPS &&
            b.left >= sr.left - EPS && b.right <= sr.right + EPS && b.top >= 0 && b.bottom <= window.innerHeight,
          hit: !!hit && (el === hit || el.contains(hit) || box === hit || box.contains(hit)),
        };
      });
      const state = () => {
        const gr = grid.getBoundingClientRect();
        const sr = summary.getBoundingClientRect();
        const last = grid.lastElementChild ? grid.lastElementChild.getBoundingClientRect() : null;
        return {
          gridScrollTop: grid.scrollTop, gridClientHeight: grid.clientHeight, gridScrollHeight: grid.scrollHeight,
          gridTop: gr.top, gridBottom: gr.bottom,
          lastTop: last ? last.top : null, lastBottom: last ? last.bottom : null,
          summaryScrollTop: summary.scrollTop, summaryScrollHeight: summary.scrollHeight, summaryClientHeight: summary.clientHeight,
          summaryTop: sr.top, summaryBottom: sr.bottom,
          controls: controlState(),
        };
      };
      const before = state();
      grid.scrollTop = grid.scrollHeight;
      await new Promise((r) => setTimeout(r, 40));
      const after = state();
      const controlsStable = before.controls.every((b, i) => {
        const a = after.controls[i];
        return a.id === b.id && Math.abs(a.left - b.left) <= EPS && Math.abs(a.top - b.top) <= EPS &&
          Math.abs(a.width - b.width) <= EPS && Math.abs(a.height - b.height) <= EPS;
      });
      const gridStyle = getComputedStyle(grid);
      const summaryStyle = getComputedStyle(summary);
      return {
        before, after, controlsStable,
        gridOverflowY: gridStyle.overflowY, summaryOverflowY: summaryStyle.overflowY,
        summaryMaxHeight: summaryStyle.maxHeight, summaryPosition: summaryStyle.position,
        scrollable: before.gridScrollHeight > before.gridClientHeight + 1,
        scrolledToBottom: after.gridScrollTop > 0 && after.gridScrollTop > before.gridScrollTop &&
          Math.abs((after.gridScrollTop + after.gridClientHeight) - after.gridScrollHeight) <= 2,
        lastTileInsideBottom: after.lastTop !== null && after.lastBottom <= after.gridBottom + 1 && after.lastBottom >= after.gridTop - 1,
        noOuterScroll: after.summaryScrollTop === 0 &&
          Math.abs(after.summaryTop - before.summaryTop) <= EPS && Math.abs(after.summaryBottom - before.summaryBottom) <= EPS,
        controlsVisibleAfter: after.controls.every((c) => c.visible && c.hit && !c.disabled),
      };
    });
    expect('sticky activity scroll: high-cardinality grid has its own scroll region and actually scrolls to bottom', scrollState.scrollable && scrollState.scrolledToBottom && scrollState.gridOverflowY === 'auto' && scrollState.lastTileInsideBottom, JSON.stringify(scrollState));
    expect('sticky activity scroll: summary is sticky but does not scroll primary controls out; Refresh/period/Log out stay visible and hit-testable', scrollState.summaryPosition === 'sticky' && scrollState.summaryOverflowY === 'visible' && scrollState.summaryMaxHeight === 'none' && scrollState.noOuterScroll && scrollState.controlsStable && scrollState.controlsVisibleAfter && scrollState.after.controls.length === 3, JSON.stringify(scrollState));
    expect('sticky activity scroll: no page errors', scrollPage.errs.length === 0, JSON.stringify(scrollPage.errs));
    await scrollPage.m.close();

    const truncatedPage = await loadPage(390, TRUNCATED_ACTIVITY_FIXTURE);
    const truncatedState = await truncatedPage.m.evaluate(() => {
      const tables = document.querySelectorAll('#endpointWrap table');
      return {
        activityNotes: Array.from(document.querySelectorAll('#activityTiles .activity-truncation-note')).map((n) => ({ text: n.textContent, role: n.getAttribute('role') })),
        tiles: Array.from(document.querySelectorAll('#activityTiles .activity')).map((t) => ({
          label: t.querySelector('.label').textContent, value: t.querySelector('.value').textContent,
          line: t.querySelector('.activity-line').textContent, title: t.title
        })),
        endpointNote: (document.querySelector('#endpointWrap .endpoint-truncation-note') || {}).textContent || '',
        rows: tables[1] ? Array.from(tables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : []
      };
    });
    const noteText = truncatedState.activityNotes.map((n) => n.text).join(' | ');
    expect('truncated activity: visible partial/omitted count notice is rendered', truncatedState.activityNotes.length === 1 && truncatedState.activityNotes[0].role === 'status' && /partial/i.test(noteText) && noteText.includes('7') && /omitted/i.test(noteText) && /truncated/i.test(noteText), JSON.stringify(truncatedState.activityNotes));
    expect('truncated activity: nonzero usage tiles are marked partial instead of pretending complete', truncatedState.tiles.length === 3 && truncatedState.tiles.some((t) => t.label === 'Joe AI · cc.joeai.live' && t.value === '622*' && /partial/i.test(t.line) && /7/.test(t.title) && /omitted|truncated/i.test(t.title)) && truncatedState.tiles.some((t) => t.label === 'OpenRouter · openrouter.ai' && t.value === '40*' && /partial/i.test(t.line)) && truncatedState.tiles.some((t) => t.label === 'Opencode · opencode.example' && t.value === '30*' && /partial/i.test(t.line)), JSON.stringify(truncatedState.tiles));
    expect('truncated activity: endpoint section surfaces omitted row count alongside nonzero rows', /Showing 6 active endpoint rows/.test(truncatedState.endpointNote) && /7/.test(truncatedState.endpointNote) && /omitted|truncated/i.test(truncatedState.endpointNote) && truncatedState.rows.some((r) => r[5] === '622') && truncatedState.rows.some((r) => r[5] === '40'), JSON.stringify({ endpointNote: truncatedState.endpointNote, rows: truncatedState.rows }));
    expect('truncated activity: no page errors', truncatedPage.errs.length === 0, JSON.stringify(truncatedPage.errs));
    await truncatedPage.m.close();

    const dynamicPage = await loadPage(390, ACTIVITY_FIXTURE);
    async function refreshWith(page, payload) {
      await page.evaluate((p) => {
        window.__next = p;
        window.fetch = function (url) {
          window.__calls.push(String(url));
          var m = /[?&]period=([^&]+)/.exec(String(url));
          var out = JSON.parse(JSON.stringify(window.__next));
          if (m) out.period = decodeURIComponent(m[1]);
          return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(out); } });
        };
      }, payload);
      await page.evaluate(() => document.getElementById('refresh').click());
          await page.waitForFunction(() => /Updated just now/.test(document.getElementById('status').textContent), null, { timeout: 2000 });
      await page.waitForTimeout(50);
    }
    const dynamicSnapshot = () => dynamicPage.m.evaluate(() => ({
      activity: document.querySelectorAll('#activityTiles .activity').length,
      quota: document.querySelectorAll('#quotaTiles .weekly').length,
      text: document.getElementById('endpointWrap').textContent,
      quotaText: document.getElementById('quotaWrap').textContent,
      status: document.getElementById('status').textContent
    }));
    let dyn = await dynamicSnapshot();
    expect('dynamic: initial built-in quota tiles + usage-only activity tiles render', dyn.activity === 3 && dyn.quota === 2 && dyn.text.includes('Joe AI') && dyn.text.includes('CCD1') && dyn.text.includes('Opencode') && dyn.quotaText.includes('CommandCode') && !dyn.quotaText.includes('Opencode'), JSON.stringify({ activity: dyn.activity, quota: dyn.quota, quotaText: dyn.quotaText.slice(0, 160) }));
        await refreshWith(dynamicPage.m, DISCONNECT_FIXTURE);
        dyn = await dynamicSnapshot();
        expect('disconnect/removal: activity tiles, endpoint rows and quota row disappear on refresh', dyn.activity === 1 && dyn.quota === 1 && !dyn.text.includes('Joe AI') && !dyn.text.includes('CCD1') && !dyn.text.includes('Opencode') && !dyn.quotaText.includes('CommandCode') && !dyn.quotaText.includes('Opencode') && dyn.text.includes('OpenRouter'), JSON.stringify({ activity: dyn.activity, quota: dyn.quota, text: dyn.text.slice(0, 240), quotaText: dyn.quotaText.slice(0, 240) }));
        await refreshWith(dynamicPage.m, ACTIVITY_FIXTURE);
        dyn = await dynamicSnapshot();
        expect('dynamic: restore restores activity/endpoint/quota state', dyn.activity === 3 && dyn.quota === 2 && dyn.text.includes('Opencode') && !dyn.quotaText.includes('Opencode'), JSON.stringify({ activity: dyn.activity, quota: dyn.quota, quotaText: dyn.quotaText.slice(0, 160) }));
    expect('dynamic refresh: no page errors', dynamicPage.errs.length === 0, JSON.stringify(dynamicPage.errs));
    await dynamicPage.m.close();

    // Keyed identifier consumer migration: the bundled view renders current
    // process-local keyed IDs opaquely, keeps no ID mapping in browser
    // storage, survives rotating IDs on a fresh payload, and rejects a legacy
    // payload lacking keyed IDs instead of restoring an unkeyed digest alias.
    const allowedStorageKeys = ['cpa.pooled-usage.management-key', 'cpa.pooled-usage.grouping', 'cpa.pooled-usage.model-grouping'];
    const keyedPage = await loadPage(390, KEYED_CONSUMER_FIXTURE);
    async function keyedSnapshot() {
      return await keyedPage.m.evaluate(async () => {
        const endpointTables = document.querySelectorAll('#endpointWrap table');
        const activityRows = Array.from(document.querySelectorAll('#activityTiles .activity'));
        const endpointRows = endpointTables[1] ? Array.from(endpointTables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : [];
        return {
          summaryHidden: document.getElementById('summary').hidden,
          tileCount: activityRows.length,
          tileLabels: activityRows.map((r) => r.querySelector('.label').textContent),
          tileValues: activityRows.map((r) => r.querySelector('.value').textContent),
          endpointRows,
          accountsText: document.getElementById('accountsWrap').textContent,
          status: document.getElementById('status').textContent,
          storage: {
            local: Object.keys(localStorage).sort().map((k) => [k, localStorage.getItem(k)]),
            session: Object.keys(sessionStorage).sort().map((k) => [k, sessionStorage.getItem(k)]),
            cacheKeys: (window.caches ? await caches.keys() : []),
            cookie: document.cookie,
          },
        };
      });
    }
    function storageHasNoIds(snapshot, ids) {
      const serialized = JSON.stringify(snapshot.storage);
      return snapshot.storage.local.every(([k, v]) => allowedStorageKeys.includes(k) && !ids.some((id) => String(v).includes(id))) &&
        !/(?:ep-|cred-)[0-9a-f]{32}/.test(serialized) && !/[0-9a-f]{32}/.test(serialized) &&
        snapshot.storage.session.length === 0 && snapshot.storage.cacheKeys.length === 0 && snapshot.storage.cookie === '';
    }
    const keyedBefore = await keyedSnapshot();
    const keyedFixtureIds = [
      KEYED_ACCOUNT, KEYED_ENDPOINT_ID,
      KEYED_CONSUMER_FIXTURE.endpoint_activity[0].credential_id,
      KEYED_CONSUMER_FIXTURE.endpoint_activity[1].credential_id,
    ];
    const rotatedFixtureIds = [
      ROTATED_KEYED_CONSUMER_FIXTURE.accounts[0].account,
      ROTATED_KEYED_CONSUMER_FIXTURE.endpoint_activity[0].endpoint_id,
      ROTATED_KEYED_CONSUMER_FIXTURE.endpoint_activity[0].credential_id,
      ROTATED_KEYED_CONSUMER_FIXTURE.endpoint_activity[1].credential_id,
    ];
    expect('keyed consumer: fresh production-shaped keyed payload renders one grouped tile and keyed accounts/credentials', keyedBefore.summaryHidden === false && keyedBefore.tileCount === 1 && keyedBefore.tileLabels[0] === 'Keyed · a.example' && keyedBefore.tileValues[0] === '30' && keyedBefore.endpointRows.length === 2 && keyedBefore.endpointRows.every((r) => r[0] === 'Keyed · a.example' && r[2] === KEYED_ACCOUNT) && keyedBefore.accountsText.includes(KEYED_ACCOUNT) && storageHasNoIds(keyedBefore, keyedFixtureIds), JSON.stringify(keyedBefore));
    expect('keyed consumer: rotated fixture uses new valid keyed IDs and no ID mapping is persisted', rotatedFixtureIds[0] !== KEYED_ACCOUNT && rotatedFixtureIds[1] !== KEYED_ENDPOINT_ID && rotatedFixtureIds[2] !== keyedFixtureIds[2] && rotatedFixtureIds.every((id) => /^(?:ep-|cred-)?[0-9a-f]{32}$/.test(id)) && storageHasNoIds(keyedBefore, rotatedFixtureIds), JSON.stringify({ rotatedFixtureIds }));
    await refreshWith(keyedPage.m, ROTATED_KEYED_CONSUMER_FIXTURE);
    const keyedAfter = await keyedSnapshot();
    expect('keyed consumer: simulated restart rotation re-renders new opaque IDs correctly without stale mapping', keyedAfter.tileCount === 1 && keyedAfter.tileValues[0] === '30' && keyedAfter.endpointRows.length === 2 && keyedAfter.endpointRows.every((r) => r[2] === rotatedFixtureIds[0]) && keyedAfter.accountsText.includes(rotatedFixtureIds[0]) && !keyedAfter.accountsText.includes(KEYED_ACCOUNT) && keyedAfter.storage.session.length === 0 && keyedAfter.storage.cacheKeys.length === 0 && keyedAfter.storage.cookie === '' && storageHasNoIds(keyedAfter, [...keyedFixtureIds, ...rotatedFixtureIds]), JSON.stringify(keyedAfter));
    async function rejectKeyedPayload(invalidPayload) {
      return await keyedPage.m.evaluate(async (p) => {
        const before = {
          endpointHtml: document.getElementById('endpointWrap').innerHTML,
          activityHtml: document.getElementById('activityTiles').innerHTML,
          accountsText: document.getElementById('accountsWrap').textContent,
        };
        window.fetch = function (url) {
          window.__calls.push(String(url));
          return Promise.resolve({ status: 200, ok: true, json: function () { return Promise.resolve(JSON.parse(JSON.stringify(p))); } });
        };
        document.getElementById('refresh').click();
        await new Promise((r) => setTimeout(r, 60));
        const endpointTables = document.querySelectorAll('#endpointWrap table');
        const endpointRows = endpointTables[1] ? Array.from(endpointTables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : [];
        return {
          status: document.getElementById('status').textContent,
          refresh: document.getElementById('refresh').disabled,
          period: document.getElementById('period').disabled,
          endpointPreserved: document.getElementById('endpointWrap').innerHTML === before.endpointHtml,
          activityPreserved: document.getElementById('activityTiles').innerHTML === before.activityHtml,
          accountsPreserved: document.getElementById('accountsWrap').textContent === before.accountsText,
          endpointRows,
          bodyHasLegacyAlias: /deadbeef|a1b2c3d4|cafebabe|0123456789abcdef01234567/.test(document.body.textContent + ' ' + document.getElementById('endpointWrap').innerHTML),
          local: Object.keys(localStorage).sort().map((k) => [k, localStorage.getItem(k)]),
          session: Object.keys(sessionStorage).sort().map((k) => [k, sessionStorage.getItem(k)]),
        };
      }, invalidPayload);
    }
    const invalidKeyedCases = Object.assign({ legacyLacksKeyedFields: LEGACY_UNKEYED_CONSUMER_FIXTURE }, INVALID_KEYED_FIELD_FIXTURES);
    for (const [caseName, payload] of Object.entries(invalidKeyedCases)) {
      const r = await rejectKeyedPayload(payload);
      expect('keyed consumer: ' + caseName + ' is rejected, prior valid dashboard preserved, no legacy alias/ID rendered or persisted', r.status === 'Dashboard returned an unexpected response.' && r.refresh === false && r.period === false && r.endpointPreserved && r.activityPreserved && r.accountsPreserved && r.endpointRows.length === 2 && r.endpointRows.every((row) => row[2] === rotatedFixtureIds[0]) && r.bodyHasLegacyAlias === false && r.session.length === 0 && r.local.every(([k, v]) => allowedStorageKeys.includes(k) && !/(?:deadbeef|a1b2c3d4|cafebabe|0123456789abcdef01234567|11111111111111111111111111111111|66666666666666666666666666666666)/.test(String(v))), JSON.stringify(r));
    }
    const validEdgePage = await loadPage(390, VALID_KEYED_EDGE_FIXTURE);
    const validEdgeState = await validEdgePage.m.evaluate(() => {
      const endpointTables = document.querySelectorAll('#endpointWrap table');
      const activityRows = Array.from(document.querySelectorAll('#activityTiles .activity'));
      const endpointRows = endpointTables[1] ? Array.from(endpointTables[1].tBodies[0].rows).map((tr) => Array.from(tr.children).map((td) => td.textContent)) : [];
      return {
        summaryHidden: document.getElementById('summary').hidden,
        tileCount: activityRows.length,
        tileValues: activityRows.map((r) => r.querySelector('.value').textContent),
        endpointRows,
        accountsText: document.getElementById('accountsWrap').textContent,
      };
    });
    expect('keyed consumer: valid empty discriminator and Unattributed account are accepted', validEdgeState.summaryHidden === false && validEdgeState.tileCount === 1 && validEdgeState.tileValues[0] === '30' && validEdgeState.endpointRows.length === 2 && validEdgeState.endpointRows.some((r) => r[2] === KEYED_ACCOUNT) && validEdgeState.endpointRows.some((r) => r[2] === 'Unattributed') && validEdgeState.accountsText.includes('Unattributed'), JSON.stringify(validEdgeState));
    expect('keyed consumer: no page errors', keyedPage.errs.length === 0 && validEdgePage.errs.length === 0, JSON.stringify({ keyed: keyedPage.errs, edge: validEdgePage.errs }));
    await validEdgePage.m.close();
    await keyedPage.m.close();
    await browser.close();

  console.log(fails === 0 ? 'ALL_PASS' : 'FAILURES=' + fails);
  process.exit(fails === 0 ? 0 : 1);
})().catch((e) => { console.error('FAIL', (e && e.stack) || e); process.exit(1); });
