# Dashboard contract (pool-usage plugin)

Management route: `/v0/management/plugins/pool-usage/dashboard` (GET, management auth).

Response JSON:
{
  "windows": [...],   // existing /quota contract, unchanged
  "usage": {
    "5h":  { "requests": N, "total_tokens": N, "failed": N },
    "24h": { ... },
    "7d":  { ... }
  },
  "endpoints": [ { "endpoint": "...", "status": "..." } ],
  "accounts": [ { "auth_index": "...", "requests": N, "total_tokens": N } ],
  "issues": [ "..." ]
}

Rules:
- Read-only. No keys/prompts/raw bodies.
- Management auth via core management API route registration (not client credential).
- SQLite usage.db read-only; path inferred relative to config or explicit setting.
- /quota unchanged.