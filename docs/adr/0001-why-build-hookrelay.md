# ADR-0001: Why build HookRelay when River and Svix exist?

- Status: accepted
- Date: 2026-12-11

## Context

Reliable webhook delivery is a problem most SaaS products end up solving: retries,
backoff, signatures, receivers that are down for hours, endpoints that should be turned
off, and the question "did customer X get event Y?". Good tools already exist:

- **River** (Go + Postgres) is a mature job queue: transactional enqueue, a rescuer for
  stuck jobs, a cleaner, retries, a UI. A River job that POSTs a webhook covers most of
  what HookRelay does, inside your own application.
- **Svix** is a webhook delivery product (hosted, with an open-source server), with
  signing, retries, a customer portal and much more.

HookRelay is a personal project. Its purpose is to study the delivery problem end to end
and to have a codebase small enough that every decision in it can be explained.

## Decision

Build a deliberately small, readable, Postgres-only service that implements the
Standard Webhooks delivery semantics (signing, retry schedule, status policy, SSRF
protection) with the minimum machinery: one binary, one datastore, no generic job
framework, no plugin system.

Say plainly in the README that River and Svix exist and are better choices for
production use.

## Alternatives

- **River + a webhook handler.** The right answer for an application that needs to send
  webhooks. Rejected here only because the goal is to build and understand the queue
  mechanics (leases, fencing, reaping, shutdown), not to use them.
- **Svix (hosted or self-hosted).** The right answer for a team that wants webhooks as a
  product. Rejected for the same reason.
- **Build on Redis/Kafka.** Adds a second datastore and the failure modes between the two
  (see ADR-0003) without a measured need.

## Consequences

- HookRelay will lag River and Svix on features, maturity and operational tooling, and
  that is accepted. No production use is claimed.
- As a service with a REST API (rather than an in-process library), it is
  language-agnostic for publishers, which is the one structural difference from River.
- The scope stays small: no ordering, priorities, cron, or Redis.

## What would change my mind

If this ever needed to carry real traffic, the honest move is to replace the engine with
River (if embedded in a Go app) or adopt Svix (if a service is wanted), not to grow
HookRelay into a competitor.
