# ADR 0002: Versioned module manifest and trust checks

- Status: Accepted
- Date: 2026-12-13

## Context

Modules can be installed from GitHub Releases or uploaded bundles. A manifest
must describe their images, compatibility, UI, permissions, migrations,
events, resources, and health checks without granting implicit trust.

## Decision

Every module release carries a versioned JSON manifest validated against the
repository's JSON Schema. Installation validates compatibility and requested
permissions and verifies image/bundle signatures before an administrator can
approve it. The manifest is descriptive input, not authorization: the platform
enforces granted permissions server-side.

## Consequences

Manifest changes require schema versioning and compatibility policy. Unsigned,
invalid, or over-privileged artifacts fail closed and produce an explicit
diagnostic.
