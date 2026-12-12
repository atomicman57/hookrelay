# ADR-0004: Delivery semantics

Status: accepted for the local implementation.

## Context

An HTTP success and its database completion cannot commit atomically. Receivers can
fail transiently, reject a subscription permanently, or stay down for days.

## Decision

Delivery is at least once within a finite retry budget and unordered. Receivers
must deduplicate on the stable message UUID in `webhook-id`. Exhausted deliveries
are dead until manually replayed; eventual delivery is not guaranteed.

Standard Webhooks HMAC-SHA256 signs `id.timestamp.body`. Rotation returns a new
`whsec_` secret once, archives each previous current secret with its own 24-hour
expiry, and signs with all unexpired keys. GET never returns keys. Sealed old keys
are deleted by maintenance after expiry. Repeated rotations preserve the original
expiry of previously archived keys. Rotation returns 409 if it would exceed the
sender's 16-signature bound, preserving every unexpired key.

2xx succeeds. 410 is permanent and disables the endpoint. Redirects are refused;
3xx, other 4xx/5xx, network errors, timeouts and handler panics retry. The classifier
honours Retry-After for 429/502/503/504. Scheduling uses the longer of a jittered
schedule delay and capped Retry-After. The default ten-attempt schedule is
0, 5s, 5m, 30m, 2h, 5h, 10h, 14h, 20h, 24h, with 20% jitter on retry delays.
Manual replay grants a fresh budget without resetting attempt history, per ADR-0002.

Five consecutive endpoint failures open a database circuit for one minute. Further
failures double the cooldown up to one hour; a success resets all health fields.
After cooldown the next claim batch can probe, rather than exactly one request.
Already-claimed calls may finish while the circuit is open; their failures do not
advance the breaker (a late success still closes it). Continuous failure for
`DisableAfter`, five days by default, disables the endpoint on a failed completion.
Endpoint recovery re-enables it, resets health, and requeues qualifying dead rows.
Single-delivery retry leaves endpoint health unchanged.

The sender enforces HTTPS, dial-time IP filtering, no redirects and no environment
proxy. The explicit local-development flag permits HTTP/private targets while still
blocking metadata and reserved/transition ranges. Logs and attempt errors exclude
payloads, receiver snippets, signing secrets and API keys. Accepted failure
attempts can retain a bounded, sender-redacted receiver snippet in the database,
normalized to valid UTF-8 without NUL bytes. Treat those audit rows as sensitive.

## Alternatives

Exactly-once transport is unavailable without receiver cooperation. Treating every
4xx as permanent would lose deliveries during receiver deployment/configuration
errors. An in-memory breaker would disagree across replicas. A single-probe breaker
would need additional coordinated endpoint reservation. An outbound proxy could
centralize SSRF policy at the cost of another required service.

## Consequences

Duplicate side effects remain possible. Receivers must authenticate before acting
and store deduplication IDs. Dead deliveries and their audit history expire under
retention. Listing uses bounded UUID cursor pagination without snapshot isolation.
The rate limit is per API replica, and endpoint probes may run concurrently.

## What would change my mind

A receiver contract with explicit permanent status codes could narrow retries.
Measured outage amplification could justify a single-probe reservation. A production
network policy may require a dedicated egress proxy. No production deployment or
benchmark result is claimed here.
