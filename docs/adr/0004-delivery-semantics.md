# ADR-0004: Delivery semantics

- Status: proposed (stub; to be completed with build step 5)

## Decision (intended)

Follow Standard Webhooks v1:

- **At-least-once, unordered.** `webhook-id` (the message id) is stable across retries
  so receivers can dedupe. Ordering per endpoint is a non-goal.
- **Signing:** HMAC-SHA256 over `id.timestamp.body`, `whsec_` secrets, space-separated
  signature list during rotation (old secret signs for 24 h).
- **Status policy:** 2xx success; 3xx failure (redirects not followed); 410 Gone →
  permanent + disable endpoint; 429/502/503/504 → retry honouring `Retry-After` (capped);
  other 4xx/5xx, network errors and timeouts → retry.
- **Schedule:** 0, 5 s, 5 m, 30 m, 2 h, 5 h, 10 h, 14 h, 20 h, 24 h with ±20 % jitter, then
  dead (~3 days); dead deliveries can be retried or recovered since a timestamp.
- **Circuit breaker in the database**, per endpoint, so all workers share it and the
  claim query skips open circuits; auto-disable after 5 days of continuous failure.
- **SSRF:** dial-time IP filtering, https only, no redirects, no proxy.

To write: why 4xx is retryable, why the breaker lives in Postgres rather than in memory
(e.g. gobreaker per process), the smokescreen proxy alternative, and what would change
my mind.
