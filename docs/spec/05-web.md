# 05 — Web: API, login, authorization, UI

## Authentication (OIDC)

- **AUTH-1** Login uses the OIDC Authorization Code flow with PKCE (`S256`),
  a random `state` and a random `nonce`. The three values travel in a
  short-lived encrypted cookie scoped to the callback path.
- **AUTH-2** The callback rejects a missing or mismatched `state`, an error
  response from the provider, a token response without an ID token, an ID
  token that fails signature/issuer/audience/expiry verification, and a
  mismatched `nonce`. The PKCE verifier is sent on the code exchange.
- **AUTH-3** A session is an AES-256-GCM sealed cookie: `HttpOnly`,
  `SameSite=Lax`, `Secure` unless `--insecure-cookies`. It holds identity
  claims and an expiry — never the provider's tokens. A cookie that is
  tampered with, sealed with another key, or expired is treated as no session.
- **AUTH-4** Sessions last `--session-ttl` (default 8h). The key comes from
  `SESSION_KEY` (base64, 32 bytes); without it a random key is generated at
  start and sessions do not survive a restart.
- **AUTH-5** The username is taken from `--oidc-username-claim` (default
  `email`) and groups from `--oidc-groups-claim` (default `groups`), with
  optional `--oidc-username-prefix` / `--oidc-groups-prefix`, mirroring the
  kube-apiserver flags so identities line up with cluster RBAC. A token
  without the username claim is rejected.
- **AUTH-6** Unauthenticated API requests get `401` with a JSON body;
  unauthenticated page requests are redirected to `/auth/login`. After login
  the user returns to the local path they asked for; absolute or
  scheme-relative return targets are ignored.
- **AUTH-7** State-changing requests must carry the session's CSRF token in
  `X-CSRF-Token`; otherwise `403`. The token is issued via `GET /api/v1/me`.
- **AUTH-8** `POST /auth/logout` clears the session cookie.
- **AUTH-9** `--insecure-no-auth` disables login for local development: every
  request is the `--dev-user` identity with full access. It is refused unless
  the web listener is bound to a loopback address.

## Authorization

Authorization is delegated to Kubernetes RBAC through `SubjectAccessReview`
for the signed-in user's username and groups. flux-retro keeps no permission
model of its own.

- **AUTHZ-1** A user sees a workload when they may `list` `deployments.apps`
  in its namespace.
- **AUTHZ-2** A user may change a workload (automation, tracking, tag) when
  they may `patch` that `deployments.apps` object. Otherwise `403`.
- **AUTHZ-3** Decisions are cached per user for at most 30 seconds.
- **AUTHZ-4** A failed review (API error) denies.

## API

JSON over HTTP under `/api/v1`. Errors are `{"error": {"code", "message"}}`.

- **WEB-1** `GET /api/v1/me` returns the user's name, email, groups, CSRF
  token and whether auth is disabled.
- **WEB-2** `GET /api/v1/workloads` returns every visible Deployment in the
  watched namespaces with: namespace, name, source (managed, Kustomization,
  GitRepository, URL, branch, path, writable, reason), tracked, automated,
  in-sync, whether the user can write, the controller's reasons, a pending
  change if any, and per container: name, image, tag, digest, selected,
  policy, latest tag, candidate tags, status and message.
- **WEB-3** Container status is one of `untracked`, `scanning` (policy not
  resolved yet), `error` (policy or repository not ready, with Flux's
  message), `up-to-date`, `update-available`, or `automated`. The latest tag
  is the policy's `status.latestRef.tag`; candidates are that tag plus the
  repository's `status.lastScanResult.latestTags`, de-duplicated.
- **WEB-4** `PUT /api/v1/workloads/{namespace}/{name}/automation` with
  `{"automated": bool, "policy": string?}` performs *set automation* (GIT-10)
  authored by the user and answers `202` with the commit SHA.
  `{"automated": false}` on an untracked workload starts tracking it.
- **WEB-5** `DELETE /api/v1/workloads/{namespace}/{name}/automation` removes
  all `P/` annotations and markers (untrack) and answers `202`.
- **WEB-6** `POST /api/v1/workloads/{namespace}/{name}/image` with
  `{"container", "tag"}` performs *set tag* (GIT-11) authored by the user and
  answers `202`. It is refused with `409` for an automated workload, where
  automation would immediately undo it.
- **WEB-7** Write requests are validated before any Git work: unknown
  workload `404`; no writable source `409` with the discovery reason; invalid
  policy or tag `400`; bodies over 64 KiB or not JSON `400`.
- **WEB-8** A write that Git layers refuse (GIT-12) answers `422` with the
  reasons. A write that made no change answers `200` with the current head.
- **WEB-9** After a successful write the server requests a reconcile of the
  GitRepository (CTL-11) and remembers the change as *pending* for the
  workload until the live Deployment reflects it or 10 minutes pass.
- **WEB-10** Every response carries `Content-Security-Policy` (self only, no
  framing), `X-Content-Type-Options: nosniff` and `Referrer-Policy:
  no-referrer`. API responses are `Cache-Control: no-store`.

## UI

A single embedded page with no build step and no third-party requests.

- **UI-1** Workloads are listed grouped by namespace, one row per container,
  with current tag, latest tag, status, the automation checkbox and an
  "update" control. A text filter and a status filter narrow the list.
- **UI-2** Ticking or unticking the checkbox asks for confirmation that names
  the repository and branch that will be committed to, then calls WEB-4.
- **UI-3** "Update" offers the candidate tags and a free-text tag, and calls
  WEB-6. It is unavailable for automated workloads.
- **UI-4** Controls a user may not use, or that cannot work, are disabled and
  say why (the discovery reason or "read-only").
- **UI-5** A pending change is shown on its row with the short commit SHA
  until it clears. The list refreshes on its own.
- **UI-6** The policy of a tracked workload can be edited; saving calls WEB-4.
