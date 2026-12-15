# ADR 0006: Multi-node data tier

- Status: Proposed; not yet implemented or verified
- Date: 2026-12-15

## Context

One PostgreSQL instance and one JetStream peer on one node have no data-tier
high availability. Merely adding nodes or replicas does not prove recovery or
preservation of committed data.

## Proposed direction

Evaluate CloudNativePG with a primary and replicas, and a three-peer JetStream
cluster with replicated streams. Place replicas across failure domains and
present explicit readiness and missing prerequisites in Administration.
Applications use stable service names rather than node addresses.

## Required verification before adoption

Specify synchronous commit and failover semantics, quorum, storage, backup,
point-in-time restore and capacity requirements. Test primary and peer failure,
acknowledged-data preservation and recovery, including adverse partitions.
Verify Keycloak replication and module role provisioning independently. A
single-node installation must remain clearly identified as non-HA.
