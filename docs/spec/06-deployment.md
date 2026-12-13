# 06 — Packaging and deployment

- **DEP-1** The container runs as a non-root user with a read-only root
  filesystem, no added capabilities (`drop: [ALL]`), no privilege escalation
  and the `RuntimeDefault` seccomp profile. The only writable paths are
  `emptyDir` volumes for the clone work directory and `/tmp`.
- **DEP-2** Cluster-wide RBAC is limited to: read `deployments.apps`; read
  `kustomizations`; read and patch `gitrepositories`; full control of
  `imagerepositories`, `imagepolicies`, `imageupdateautomations`; read
  `fluxinstances` (to tailor setup instructions, WEB-15); create
  `subjectaccessreviews`; create and patch `events`.
- **DEP-3** Secret access is not cluster-wide: `get` on `secrets` is granted
  by a `Role` in each namespace listed in `gitSecretNamespaces` (default
  `flux-system`), which is where GitRepository credentials live.
- **DEP-4** The OIDC client secret and session key are supplied through a
  Kubernetes Secret (created by the chart or referenced by name) and reach
  the process as environment variables, never as command-line arguments.
- **DEP-5** The chart exposes the web listener through a `Service` and an
  optional `Ingress`, and wires liveness and readiness probes to the health
  endpoint.
- **DEP-6** The workload runs a single replica with the `Recreate` strategy,
  because the status store and clone cache are per-process.
- **DEP-7** With no OIDC issuer configured the chart refuses to render unless
  `insecureNoAuth` is explicitly set, so an unauthenticated UI is never the
  accidental default.
