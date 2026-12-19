# 06 — Packaging and deployment

- **DEP-1** The container runs as a non-root user with a read-only root
  filesystem, no added capabilities (`drop: [ALL]`), no privilege escalation
  and the `RuntimeDefault` seccomp profile. The only writable paths are
  `emptyDir` volumes for the clone work directory and `/tmp`.
- **DEP-2** Cluster-wide RBAC is limited to: read `deployments.apps`,
  `statefulsets.apps`, `daemonsets.apps` and `cronjobs.batch` (DSC-19); read
  `kustomizations`, `helmreleases` and `ocirepositories` (DSC-10); read and
  patch `gitrepositories`; full control of `imagerepositories`,
  `imagepolicies`, `imageupdateautomations`; read `fluxinstances` (DSC-12,
  and to tailor setup instructions, WEB-15); create `subjectaccessreviews`;
  create, patch and list `events` (listing is for FLX-19); get and list
  `canaries.flagger.app` for rollout observation (WEB-24).
- **DEP-3** Secret access is not cluster-wide: `get` on `secrets` is granted
  by a `Role` in each namespace listed in `gitSecretNamespaces` (default
  `flux-system`), which is where GitRepository credentials live. A Secret
  listed in `gitSecrets` as `<namespace>/<name>` (default none) is granted
  by a `Role` in its namespace that names it in `resourceNames`, so that
  nothing else in that namespace can be read; one `Role` carries every name
  of a namespace, a namespace listed whole is not narrowed by a name in it,
  and an entry of any other form fails the rendering.
- **DEP-4** The OIDC client secret and session key are supplied through a
  Kubernetes Secret (created by the chart or referenced by name) and reach
  the process as environment variables, never as command-line arguments.
- **DEP-5** The chart exposes the web listener through a `Service` and an
  optional `Ingress`, and wires liveness and readiness probes to the health
  endpoint.
- **DEP-6** The workload runs a single replica with the `Recreate` strategy,
  because the status store and clone cache are per-process.
- **DEP-7** With no OIDC issuer configured the chart refuses to render unless
  `insecureNoAuth` or `lanMode.enabled` (DEP-13) is explicitly set, so an
  unauthenticated UI is never the accidental default.
- **DEP-8** CI publishes the image to `ghcr.io/kingdonb/flux-retro` for
  `linux/amd64` and `linux/arm64`, and only after the checks pass. A commit
  on `main` is published as `main-<sha8>-<unix time>`, Flux's sortable-tag
  convention, so the newest build is selected with the filter
  `^main-[a-f0-9]+-(?P<ts>[0-9]+)`, extracting `$ts`, in ascending numerical
  order. A Git tag `vX.Y.Z` is published as `X.Y.Z`. A tag that is not a
  semantic version is refused. Published tags are never moved: there is no
  `latest`, and a release that is already published is not replaced. One
  workflow does all of it, so what is published is what was
  tested. A tag publishes only after the end-to-end run
  (`hack/e2e/run.sh`: real Flux in a kind cluster, flux-retro installed from
  the chart) passes on that commit as well, so a release or a candidate is
  never made from a commit that does not install. A pull request and a commit
  on `main` do not run it. It can be started by hand on any branch, and a run
  started by hand publishes nothing.
- **DEP-9** A pull request runs the same checks and builds the same image for
  the same platforms, and pushes nothing: it does not log in to the registry,
  and its image is named `pr-<number>-<sha8>-<unix time>`, which the filter
  for `main` does not select. Every image build, whether or not it is pushed,
  starts the image once before the multi-platform build, and keeps two caches
  for the next build: BuildKit's layers, and the Go module and build caches
  that the Dockerfile mounts. The checks keep Go's caches too. A Go cache is
  kept once per `go.sum`, and a run whose `go.sum` is new starts from the
  closest one it may read. A run on a tag reads caches and saves none: a
  cache is read only by the ref that saved it and by refs that start from
  `main`, so nothing could read a tag's. A newer push to a pull request
  cancels the run before it; a run on `main` or on a tag is never cancelled
  once started.
- **DEP-10** The chart's `version` and `appVersion` are the same semantic
  version, and a Git tag `vX.Y.Z` is refused unless both are `X.Y.Z`, so that
  the chart at a release tag installs the image built from that tag.
- **DEP-11** A release also publishes the chart, as an OCI artifact at
  `ghcr.io/kingdonb/flux-retro/chart` with the version as its tag, after the
  image it installs and never before. A chart version that is already
  published is not replaced. Every run, pull requests included, packages the
  chart and installs it with Helm from a registry under that name, so a chart
  that cannot be installed is found before a release; only a release tag
  pushes it.
- **DEP-12** With `httpRoute.enabled` the chart renders one Gateway API
  `HTTPRoute` (`gateway.networking.k8s.io/v1`) that attaches the Service to a
  Gateway that already exists: the given `parentRefs`, the given `hostnames`,
  and every path to the Service's port. The chart creates no Gateway.
  Rendering fails without a parent, without a host name (such a route would
  answer for every name the Gateway serves, and for its bare address), or
  together with `insecureNoAuth`, whose loopback listener no Gateway can
  reach. No route is rendered by default.
- **DEP-13** With `lanMode.enabled` the chart starts flux-retro in LAN mode
  (AUTH-10) on the pod's address, behind the Service, answering for the host
  names of the route and of the ingress, where enabled, and for
  `lanMode.hosts`. The OIDC client secret is not passed. Rendering fails when
  there is no host name to answer for, together with `insecureNoAuth` or an
  OIDC issuer, and together with `ingress.tls`.
- **DEP-14** Sign-in is offered over HTTPS only, because the session cookie
  is only sent over HTTPS. With OIDC, rendering fails unless
  `oidc.redirectURL` starts with `https://`, and the message says where TLS
  comes from: an HTTPS listener of the Gateway, chosen with `sectionName` in
  `httpRoute.parentRefs`, or an ingress with TLS. The chart has no setting
  that lets cookies travel over plain HTTP; `insecureCookies`, which was one,
  is refused by name. TLS ends before flux-retro, which keeps listening on
  plain HTTP behind the Service.
- **DEP-15** `oidc.caBundle` names a ConfigMap or a Secret in the release's
  namespace, and the key in it (`ca.crt` unless set), that holds the
  certificates of a private CA. The chart mounts that key read-only and
  passes the file as `--oidc-ca-file` (AUTH-13), so the certificates are
  trusted for the issuer and for nothing else. Rendering fails when both a
  ConfigMap and a Secret are named, or the key is empty. Nothing is mounted
  by default, in LAN mode or with `insecureNoAuth`.
- **DEP-16** `hostAliases` is passed to the pod as it is, so a name such as
  the issuer's can resolve, for flux-retro alone, to an address the pod can
  reach: on a home network a public name often resolves to an address that
  cannot be reached from inside it. Nothing is set by default.
- **DEP-17** A release tag is refused, before the end-to-end run and so
  before anything is published, unless its commit is one that `main` built:
  a run of the workflow, started by a push to `main`, for that exact commit,
  which has finished and passed. A commit `main` never built, one whose
  run on `main` is still going, and one whose run failed or was cancelled
  are each refused with a message that says which.
- **DEP-18** `readOnly: true` installs a read-only instance (CTL-23): the
  chart passes `--read-only`. Its `ClusterRole` is the kinds of DEP-2 with
  `get`, `list` and `watch` and no other verb, without `events`, and with
  `create` on `subjectaccessreviews` only when people sign in (not with
  `insecureNoAuth` or `lanMode`). No `Role` or `RoleBinding` for Secrets
  (DEP-3) is rendered, whatever `gitSecretNamespaces` lists, so no rule
  anywhere lets the instance read a Secret; rendering fails when
  `gitSecrets` names one. `readOnly` is `false` by default, and does not
  change how people get in (DEP-7). A read-only release under another
  release name shares no `ClusterRole`, `ClusterRoleBinding`, `Role` or
  `RoleBinding` name with the release beside it.
