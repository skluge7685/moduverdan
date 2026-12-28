# ADR 0006: Multi-node data tier

- Status: Accepted for PostgreSQL on two nodes; JetStream (three peers) and
  Keycloak (two replicas) are deployed on two nodes, without node-level HA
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

## PostgreSQL decision and trade-offs

PostgreSQL runs as a CloudNativePG `Cluster` with two instances (anti-affinity
per node, synchronous replication with `dataDurability: required`). Clients use
the `postgres` Service, which selects the primary.

- With `required` durability, writes block while no standby acknowledges them.
  Losing the standby node stops writes until it returns. This trades
  availability for zero data loss.
- The old init script revoked `CONNECT` on the application database from
  `PUBLIC`. The cluster now grants `CONNECT` to `platform`, `reference` and
  `node_manager` and revokes it from `PUBLIC`. The live database was changed by
  hand, because init SQL runs only at initdb.
- No backups (barman or `ScheduledBackup`) are configured yet. The old setup had
  none either.
- The `node_manager` role is a managed role of the cluster. Its password comes
  from the `postgres-node-manager` Secret, which `scripts/k8s-secrets.sh` creates
  from the `node-manager-database` Secret.
- Cutover from the single StatefulSet used `pg_dump -Fc`, the old PVC
  `data-postgres-0` kept for rollback. Restore failed first on missing roles
  and a populated Keycloak database, so re-run it after creating the roles and
  recreating empty databases.

## Required verification before adoption

Specify synchronous commit and failover semantics, quorum, storage, backup,
point-in-time restore and capacity requirements. Test primary and peer failure,
acknowledged-data preservation and recovery, including adverse partitions.
Verify Keycloak replication and module role provisioning independently. A
single-node installation must remain clearly identified as non-HA.
