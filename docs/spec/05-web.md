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
- **AUTH-10** `--lan-mode` is for a network that is trusted: there is no
  sign-in, and every request is the `--lan-user` identity with full access.
  Unlike AUTH-9 it may listen on any address. It is refused together with
  `--insecure-no-auth` or an OIDC issuer, and without `--lan-hosts`, so there
  is always exactly one way in. In this mode every request, for a page or for
  the API, is refused unless its `Host` is one of `--lan-hosts` or a loopback
  name, so that a page on another site cannot reach flux-retro by pointing a
  name of its own at the address; and it is refused when it arrived over
  HTTPS, as TLS on the listener or `X-Forwarded-Proto: https` says, because
  an HTTPS address is one people reach from farther away, and that calls for
  sign-in. A change still needs the CSRF token (AUTH-7).
- **AUTH-11** Signing out ends the session, not only the browser's copy of
  it. Every session has an ID, and `POST /auth/logout` remembers the ID of
  the session it was sent, so that the same cookie, sent again by anyone, is
  no session. A session without an ID is no session. The IDs are kept in
  memory until their sessions would have expired, so a restart forgets them.
- **AUTH-12** Where the issuer's discovery document names an
  `end_session_endpoint`, signing out ends the session at the issuer too.
  `POST /auth/logout` then answers `200` with the address the browser must
  go to next: that endpoint, with `client_id`, with flux-retro's own page as
  `post_logout_redirect_uri` (the redirect URL with the path `/`), and with
  the ID token as `id_token_hint`. The ID token is kept from sign-in for
  this alone, sealed like the session, in a cookie of its own that the
  browser sends only to `/auth/logout`; the access and refresh tokens are
  never kept. When that cookie is missing the address goes without the hint,
  and it is for the issuer to ask the person. For an issuer without the
  endpoint no ID token is kept and sign-out answers `204`. The page goes to
  the address it is given, and to itself otherwise.
- **AUTH-13** `--oidc-ca-file` names a file of PEM certificates that are
  trusted, besides the system's, for every request flux-retro makes to the
  issuer: discovery, signing keys and the code exchange. It is for an issuer
  whose certificate comes from a private CA. flux-retro does not start when
  the file cannot be read or holds no certificate.
- **AUTH-14** When the user name is the `email` claim, a token whose
  `email_verified` is present and not `true` is rejected, as kube-apiserver
  rejects it, and the refusal names both ways on: verify the address at the
  issuer, or take the user name from another claim. A token as Pocket ID
  issues it signs in with `--oidc-username-claim=preferred_username`: the
  audience is a list, the user name is in `preferred_username`, the groups
  are in `groups` by name, and `email_verified` is `false` until the address
  is verified there.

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
  token, whether auth is disabled, and the mode: `oidc`, `lan` (AUTH-10) or
  `none` (AUTH-9).
- **WEB-2** `GET /api/v1/workloads` returns every visible Deployment in the
  watched namespaces with: namespace, name, source (managed, Kustomization,
  GitRepository, URL, branch, path, writable, reason), tracked, automated,
  locked (with who and why), in-sync, whether the user can write, the
  controller's reasons, a pending change if any, and per container: name,
  image, tag, digest, selected, policy, latest tag, candidate tags, status
  and message.
- **WEB-3** Container status is one of `untracked`, `scanning` (policy not
  resolved yet), `error` (policy or repository not ready, with Flux's
  message), `up-to-date`, `update-available`, or `automated` (automated and
  not locked). The latest tag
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
  automation would immediately undo it, and for a locked one (ANN-16).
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
- **WEB-11** `PUT /api/v1/workloads/{namespace}/{name}/lock` with
  `{"locked": bool, "message": string?}` performs *set lock* (GIT-15)
  authored by the user, who is recorded as `P/locked_user`, and answers `202`.
- **WEB-12** Any write endpoint called with `?dryRun=true` validates exactly
  as the real request would, commits nothing, records no pending change, and
  answers `200` with the plan: repository, branch, commit subject, author,
  whether anything would change, and the file differences of GIT-13.
- **WEB-13** `POST /api/v1/releases` with
  `{"updates": [{"namespace", "name", "container", "tag"}]}` performs
  *release many* (GIT-14): one commit per repository and branch. Every update
  is validated as in WEB-6 and WEB-7 first; if any is refused the whole
  request is refused and nothing is committed. It answers `202` with the
  commits.
- **WEB-14** `GET /api/v1/history` returns flux-retro's commits — those whose
  subject starts with `flux-retro: ` — from the branches of the visible
  workloads' sources, newest first: SHA, time, author, action, the workloads
  named, the tag changes of FLX-15, and whether Flux has applied the commit.
  A commit is listed only if it names at least one workload and every
  namespace it names is one the user may view. A repository that cannot be
  read is reported next to the entries instead of failing the request.
- **WEB-15** `GET /api/v1/setup` returns the setup steps in order: Flux is
  installed; the image controllers are installed (CTL-13's kinds are served
  and both controllers are available); each source's credentials can push
  (GIT-17); a workload is tracked. Each step is `done`, `todo`, or — when an
  earlier step is not done either — `blocked`, and carries an explanation
  and, when it is the one to do, instructions tailored to how Flux was installed — a flux-operator
  `FluxInstance`, `flux bootstrap`, or a plain install. For an SSH source the
  instructions include the public key to register. The response also says
  whether the controller is running. When the user sees Deployments but none
  whose manifest can be written back, the push step does not wait in silence:
  it says how many there are and why they cannot be changed (rendered by a
  HelmRelease, not applied by a Flux Kustomization, or from a source that
  cannot be pushed to) and what kind of workload can be. A blocked step says
  what it is for; it never reports progress, since the step before it is not
  done.

## UI

A single embedded page with no build step and no third-party requests. It has
three views: Deploy, History and Setup.

- **UI-1** Deploy lists workloads in one table, one row per container,
  identified as `namespace:deployment/name`, with image, current tag, latest
  tag, policy, a lock indicator, an automation indicator and an update
  control. A tag is shown as *current* when it is the latest and *behind*
  otherwise. Summary counts (workloads, automated, locked, updates, problems)
  head the view; they and a text filter narrow the list.
- **UI-2** Every change is confirmed in a dialog that names the repository
  and branch that will be committed to and the user it is committed as.
- **UI-3** "Update" offers the candidate tags and a free-text tag, and calls
  WEB-6. It is unavailable for automated and for locked workloads.
- **UI-4** A control the user may not use, or that cannot work right now, is
  disabled and says why ("read-only", the lock, automation). A workload that
  can never be changed from here (no writable source) says why once, under
  its name (the discovery reason), and its rows offer no update control at
  all. "Set tag…" is a button, like "Update".
- **UI-5** A pending change is shown on its row with the short commit SHA
  until it clears. The list refreshes on its own.
- **UI-6** The policy of a tracked workload can be edited; saving calls WEB-4.
- **UI-7** Selecting a workload opens its detail: where it is declared,
  Automate, Lock and tracking controls, the controller's notices, per
  container the known tags each with a Release control, and the workload's
  own history.
- **UI-8** A workload can be locked, with an optional reason, and unlocked
  (WEB-11). A locked workload shows who locked it and why.
- **UI-9** Before anything is committed the dialog shows the dry-run plan
  (WEB-12): the files and lines that will change. The commit button appears
  only for a plan that changes something.
- **UI-10** A row can be selected when it has an update that can be released
  by hand; no other row has a checkbox, and when no row can be selected the
  selection column is absent. "Update all" offers every container with an
  available update that the user may change, among the workloads the search
  and filter show — or only the selected ones — and releases them together
  with WEB-13.
- **UI-11** History lists the entries of WEB-14: when, who, what, the tag
  changes, the short SHA, and whether Flux has applied it.
- **UI-12** Setup renders WEB-15 as a numbered guide with copyable commands,
  highlights the first step that is not done, refreshes on its own and moves
  on when a step completes. While setup is incomplete Deploy shows a call to
  action naming that step; when the image controllers are missing, Setup is
  the landing view.
- **UI-13** When there is no sign-in the page says so next to the user's name
  on every view, `LAN mode` (AUTH-10) or `auth disabled` (AUTH-9), with what
  that means, and offers no sign-out.
