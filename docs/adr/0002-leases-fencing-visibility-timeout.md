# ADR-0002: Leases, attempt fencing and replay budgets

Status: accepted for the local implementation.

## Context

Workers can die during HTTP calls or finish after a reaper reclaimed their lease.
A retry must preserve audit history. Resetting `attempt` on replay could let a stale
completion match a new claim and collide with `UNIQUE(delivery_id, attempt)`.

## Decision

A short `SKIP LOCKED` statement claims at most the worker's free slots, increments
`attempt`, and sets a visibility timeout of twice the HTTP attempt timeout. No
transaction spans a handler call. There is no heartbeat. Every replica runs a
reaper in batches of 100; expired claims consume retry budget, including crashes.

A completion matches delivery ID, attempt and `state='running'`. Its audit row,
state change and endpoint-health transition commit together. The delivery update locks the claim before the endpoint row lock serializes
health changes. Endpoint recovery uses the same delivery-before-endpoint order.
The reaper skips a delivery while its completion transaction holds that lock. A lost fence changes neither audit nor endpoint health.

Migration 0002 adds `budget_base`. Manual retry and endpoint recovery preserve
`attempt`, set `budget_base=attempt`, and insert a replay audit in the same SQL
statement. Claims, retry scheduling and reaping use `attempt-budget_base` against
the configured budget. Replaying twice while queued is a conflict for single
retry and requeues zero rows for endpoint recovery.

Graceful shutdown is the deliberate exception to monotonic claim numbers. Stop
claiming, drain for `SoftStop`, cancel work, wait for cooperative handlers, then
release under a bounded `WithoutCancel` context. An interrupted claim is not
finished or audited; only such claims may decrement `attempt`. A guard refuses
to decrement any number already in `delivery_attempts`. This preserves the original
shutdown contract without reusing an audited attempt. Custom handlers must honour
context cancellation. A handler that ignores cancellation cannot have both a bounded
shutdown and guaranteed goroutine termination.

## Alternatives

A distinct monotonic lease token plus a budget counter avoids even the shutdown
exception, but changes the public attempt/shutdown contract. A heartbeat supports
long jobs at the cost of another lifecycle and database writes. Resetting attempts
on replay is unsafe. Generic queues such as River, Asynq and Faktory are better
choices when their broader job model is needed.

## Consequences

Receivers can observe duplicates when a worker dies after sending. Fencing protects
storage, not external side effects. Audit records include accepted completions;
stale completions and crashed/abandoned calls have no attempt row. Replay audits
and attempt rows expire with their delivery. A failed completion transaction leaves
the lease for recovery. Schema rollback drops replay metadata and rotation history;
it does not reset surviving attempt numbers.

## What would change my mind

Legitimate long-running handlers would require lease extension. A need to retain
every abandoned claim, or run uncooperative handlers, would require a distinct
lease token and stronger process isolation. Neither is claimed today.
