# ADR 0001: Independently deployable platform services

- Status: Accepted
- Date: 2026-12-13

## Context

The platform must evolve gateway, shell, module management, support, and MCP
without requiring a single coordinated application release. Modules must also
be independently deployable.

## Decision

Keep the gateway, web shell, module manager, support, and MCP as separate
deployable services. Use Go for platform services and the operator; use React,
TypeScript, and Vite for the web shell and module frontends. Share versioned
contracts, not service implementation code or private database tables.

## Consequences

Services can be released independently, but APIs and event schemas need explicit
versioning and compatibility tests. Local development and deployment require
orchestration for multiple components.
