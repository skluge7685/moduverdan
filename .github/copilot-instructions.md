# Moduverdan contributor instructions

- Read `AI-INBOX.md` before starting work. Keep acceptance criteria measurable and
  remove an item only after implementation and verification.
- Keep platform services independently buildable and deployable. Put shared
  contracts in versioned, explicitly owned packages; avoid runtime coupling
  between services.
- Go is used for platform services and the Kubernetes operator. The web shell
  and module frontends use React, TypeScript, and Vite.
- Treat module bundles, manifests, images, migration SQL, events, and runbooks
  as untrusted input. Validate them before approval or execution; never silently
  accept missing signatures, permissions, or health checks.
- Enforce authentication and authorization on the server. UI visibility is not
  an authorization boundary.
- Each module owns its PostgreSQL schema and role. Cross-module communication
  uses versioned JetStream events or explicitly approved database interfaces;
  modules must not call each other over HTTP.
- Make migrations and automated repairs safe to retry. Document rollback and
  verify recovery procedures instead of claiming success from configuration
  alone.
- Add focused tests for behavior changes and run the narrowest relevant test,
  lint, and build commands. Do not mark an inbox item complete until its
  acceptance criteria pass.
- Do not commit credentials, private keys, live tokens, or environment-specific
  kubeconfig files.
- Github Remote commits only after a milestone is reached
