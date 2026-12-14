# Dashboard contract (pool-usage plugin)

Management route: `/v0/management/plugins/pool-usage/dashboard` (GET, management auth).
Query: `?period=5h|1d|1w|1mo` (default `1d`).

Response JSON:
{
  "windows": [...],   // existing /quota contract, unchanged
  "summary": { "requests": N, "failed": N, "canceled": N, "total_tokens": N, "input_tokens": N, "output_tokens": N, "cache_read_tokens": N, "success_rate": N|null, "cache_hit_rate": N|null },
  "accounts": [ { "provider": "...", "account": "8-hex-digest|Unattributed", "requests": N, "failed": N, "canceled": N, "total_tokens": N, "input_tokens": N, "output_tokens": N, "cache_read_tokens": N, "cache_creation_tokens": N, "success_rate": N|null, "cache_hit_rate": N|null, "cost": N|null, "cost_known": bool, "cost_defined": bool } ],
  "models": [ { "model": "...", "provider": "...", "requests": N, "failed": N, "canceled": N, "total_tokens": N, "input_tokens": N, "output_tokens": N, "cache_read_tokens": N, "cache_creation_tokens": N, "reasoning_tokens": N, "success_rate": N|null, "cache_hit_rate": N|null, "avg_ttft_ms": N|null, "output_tok_s": N|null, "gen_latency_ms": N, "gen_output_tokens": N, "ttft_ms_sum": N, "ttft_rows": N, "cost": N|null, "cost_known": bool, "cost_defined": bool } ],
  "endpoints": [ { "endpoint": "...", "status": "..." } ],
  "issues": [ { "severity": "warn|bad", "message": "..." } ],
  "period": "1d",
  "history_start": "...", "history_latest": "..."
}

Rules:
- Read-only sqlite (usage.db); /quota unchanged.
- `models` is always an array (empty when the period has no usage or the per-model read degraded). Token sums cover all rows; tok/s is computed over eligible generation rows only, matching the core's usage_rollups_30m tps_* definitions. `gen_latency_ms`/`gen_output_tokens` are summed eligible duration/output needed to recombine tok/s when combining providers.
- `cost` starts from a $0.00 base (v0.2.32, user-directed): configured `model_prices` rates (`*_configured`) add on top, while a missing price row or unconfigured component contributes $0 instead of dashing the row. For `accounts`, every model slice sums the same way (unpriced slices add $0), so an account with any usage always has a known total; `cache_creation_tokens` is summed for exact pricing even though the account table does not display it. `cost_known:false`/`cost:null` remains only for degrade paths (read failure / unseen account), rendered as `—`. `cost_defined` (v0.2.33, option A free signal) is true when pricing is exact: a found price row is authoritative and defines the cost iff it covers every used component (even for `:free` ids — a partially priced `:free` model stays underdefined); only when NO row is found does the generic `:free` suffix on the usage model id apply (naming convention, no per-model list; missing-row `:free` usage is defined-free at $0.00). Missing/incomplete non-`:free` pricing is underdefined (`cost_defined:false`, UI `*`, unpriced usage counted as $0); account `cost_defined` is false if any slice is underdefined.
- A per-model read failure degrades to an empty `models` plus a warning issue; account/summary data is unaffected. An account-cost failure leaves account costs unknown plus a warning; account rows are unaffected.
- Failure warnings (v0.2.34) are descriptive per status: `HTTP <code>: <n> failed requests in this range (<hint>).` Standard 500–504 use their RFC 9110 meanings; 520–526 (unassigned in the IANA registry) use Cloudflare's edge meanings worded about the *upstream* (failure mode only, never asserting Cloudflare). 530 is an envelope (cause is a 1xxx code in the response body, and the dashboard never renders raw bodies), so 530 and any other 5xx fall back to generic "upstream server error" — the numeric code in the warning still distinguishes them.