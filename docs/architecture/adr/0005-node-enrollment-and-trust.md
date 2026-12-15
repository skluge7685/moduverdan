# ADR 0005: Node enrollment and trust

- Status: Accepted for the boundaries below; enrollment and decommission are
  implemented, live-cluster decommission verification and some items are open
  (see [node-manager.md](../node-manager.md))
- Date: 2026-12-15

## Context

An administrator needs to add hosts without giving the platform permanent SSH
access or exposing the Kubernetes API to the internet. Enrollment executes
privileged operations on an untrusted, possibly misidentified host.

## Decision

- A separately deployed node-manager owns enrollment state and its own database
  role and schema. The gateway authenticates and authorizes requests; the
  node-manager independently verifies the caller's permissions. Neither the UI
  nor cluster-internal networking is an authorization boundary.
- A host is registered, inspected read-only, explicitly approved, bootstrapped
  and verified. Failed checks block approval. A Kubernetes Ready condition alone
  does not establish platform readiness; the node must pass the canaries in the
  work queue. Every operation and decision is audited without credentials.
- SSH targets are restricted to operator-configured CIDRs; pod, service,
  loopback, link-local and metadata addresses are excluded. Resolve once, reject
  unsafe answers, and connect only to a validated, pinned IP and requested port.
  An administrator must independently confirm the SSH host key before any
  credential is sent; changed keys require new confirmation.
- Credentials travel only over authenticated TLS, exist only for the run, and
  are discarded on completion or timeout. Never persist or log them. Go's
  garbage collector and copies prevent a guarantee of complete memory erasure;
  encrypted buffers and best-effort clearing are defense in depth, not proof.
- External hosts are agents only. They need a separately established
  host-to-host private tunnel for access to the API. Flannel's
  `wireguard-native` encrypts pod traffic; it does not by itself protect the
  agent's initial connection to the API. The tunnel topology, key management
  and connectivity must be verified before external enrollment is enabled.
- K3s supports expiring bootstrap tokens for agents. Use the secure token format
  with the cluster CA hash, a maximum 15-minute lifetime, and revoke it when
  possible. A token is not inherently bound to one node: limiting its exposure
  and lifetime does not prove single-node use. Server enrollment remains disabled
  until a separately reviewed control-plane join and credential design exists.
- Host bootstrap must use one verified implementation shared with the manual
  path. The current bootstrap script uses an install script and does not
  satisfy all enrollment criteria; it must not be invoked as though it does.

## Consequences

The node-manager implements enrollment and decommission from Administration
(see [node-manager.md](../node-manager.md)). Sudo for non-root SSH users, the
approval API, a private API tunnel for external nodes, server enrollment and
live-cluster verification of decommission remain open.

Sources: [K3s token documentation](https://docs.k3s.io/cli/token),
[K3s networking](https://docs.k3s.io/networking/basic-network-options).
