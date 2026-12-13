# ADR 0004: Node 1 bootstrap and high availability

- Status: Accepted
- Date: 2026-12-13

## Context

Node 1 is both the VS Code Remote SSH development host and the first K3s test
node. This is a single-node starting point and cannot provide control-plane or
stateful-service high availability.

## Decision

Keep Node 1 suitable for development and test deployments. Automate idempotent
preflight and K3s joining for later hosts, but let Kubernetes schedule workloads
from declared requests and placement constraints. Do not claim HA until
additional server nodes, quorum, backups, and restore drills are configured and
verified.

## Consequences

Initial deployments have a single-node failure domain. The production transition
requires an explicit HA runbook and tested stateful-service recovery.
