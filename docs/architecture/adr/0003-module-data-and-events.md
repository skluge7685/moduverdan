# ADR 0003: Isolated module data and event-based exchange

- Status: Accepted
- Date: 2026-12-13

## Context

Modules need persistence and cross-module integration without creating hidden
runtime coupling or allowing one module to corrupt another module's data.

## Decision

Give each module a PostgreSQL schema and role with no write access to another
module's schema. Use versioned NATS JetStream events for cross-module
communication. Consumers must be idempotent. Any direct database interface is
explicitly approved, narrowly granted, and documented; module-to-module HTTP is
not allowed.

## Consequences

Event contracts need compatibility rules, durable consumer configuration, and
operational monitoring. Cross-module workflows are asynchronous unless an
approved database interface is granted.
