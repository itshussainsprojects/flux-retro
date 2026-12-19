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
  scheme-relative return targets are ignored, and so is a target with a
  control character in it, which a browser would drop to read another
  host.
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
- **AUTH-15** The name and the address from the issuer become the author of
  commits (GIT-4), so they are made fit for it first: control characters
  and line breaks become spaces, `<` and `>` are dropped, and runs of
  spaces are one. An address is used only when it is a single plain
  address and `email_verified`, where the token has it, is `true`;
  otherwise the user name stands in for it, as it does for a name that is
  left empty. A person who may edit their own name at the issuer cannot
  add a line to a commit, nor sign one with an address nobody verified.
- **AUTH-16** Each sign-in is logged, at info, with the user name and the
  groups as Kubernetes will be asked about them, prefixes included, and
  nothing else of the token: not the address, not the token itself. A
  refused sign-in is not logged as one. Whoever runs flux-retro can then
  see a group that arrives spelled otherwise than a binding names it.

## Authorization

Authorization is delegated to Kubernetes RBAC through `SubjectAccessReview`
for the signed-in user's username and groups. flux-retro keeps no permission
model of its own.

- **AUTHZ-1** A user sees a Deployment when they may `list`
  `deployments.apps` in its namespace, and a chart or a FluxInstance
  likewise. A StatefulSet, DaemonSet or CronJob is seen as AUTHZ-7 says.
- **AUTHZ-2** A user may change a Deployment (automation, tracking, tag)
  when they may `patch` that `deployments.apps` object. Otherwise `403`.
  Other kinds: AUTHZ-6, AUTHZ-7.
- **AUTHZ-5** A pod workload rendered by a HelmRelease (DSC-2), of any
  kind, is changed by changing the HelmRelease, so the user must also be
  allowed to `patch` that `helmreleases.helm.toolkit.fluxcd.io` object.
  Otherwise `403`, and the workload is listed as one they cannot write.
- **AUTHZ-6** A chart is changed by whoever may `patch` its
  `ocirepositories.source.toolkit.fluxcd.io` object, a FluxInstance by
  whoever may `patch` its `fluxinstances.fluxcd.controlplane.io` object.
  Permission on a Deployment of the same name counts for nothing, and a
  kind that is not a workload's is refused without asking.
- **AUTHZ-7** A StatefulSet, DaemonSet or CronJob is seen by whoever may
  `list` `statefulsets.apps`, `daemonsets.apps` or `cronjobs.batch` in its
  namespace, and changed by whoever may `patch` that object. Permission on
  a Deployment of the same name counts for nothing: who may list
  Deployments only sees no row of another kind, a write to one is `404`
  for them, and the history (WEB-14) leaves out a commit that names one:
  in a line of its message, or by the name of its policy (FLX-22), which
  says the kind also when the workload is gone or not seen. What holds a
  shared line (FLX-21) does not depend on who looks: a container that
  shares its line with one of a kind the user may not list still names
  that holder. Nor does a plan's `notes` (WEB-21, WEB-22) name one or its
  images: that the values of a release keep a tag only such a workload
  runs is said without naming it. AUTHZ-5 holds for each of them.
- **AUTHZ-3** Decisions are cached per user for at most 30 seconds.
- **AUTHZ-4** A failed review (API error) denies.

## API

JSON over HTTP under `/api/v1`. Errors are `{"error": {"code", "message"}}`.

- **WEB-1** `GET /api/v1/me` returns the user's name, email, groups, CSRF
  token, whether auth is disabled, and the mode: `oidc`, `lan` (AUTH-10) or
  `none` (AUTH-9).
- **WEB-2** `GET /api/v1/workloads` returns every visible workload (WEB-17) in the
  watched namespaces with: namespace, name, source (managed, Kustomization,
  GitRepository, the HelmRelease when a chart renders it, URL, branch, path,
  writable, reason, and why a release, chart or FluxInstance failed, DSC-16
  and DSC-22), tracked, automated,
  locked (with who and why), in-sync, whether the user can write, the
  controller's reasons, a pending change if any, and per container: name,
  image, tag, digest, selected, policy, latest tag, candidate tags, status
  and message.
- **WEB-3** Container status is one of `untracked`, `scanning` (policy not
  resolved yet), `error` (policy or repository not ready, with Flux's
  message), `up-to-date`, `update-available`, or `automated` (automated and
  not locked). The latest tag
  is the policy's `status.latestRef.tag`; candidates are that tag plus the
  repository's `status.lastScanResult.latestTags`, de-duplicated and without
  tags that are attached to an image and are not versions (FLX-20). `newest`
  is the tag of the container's second policy (FLX-17) when that is a later
  version than the latest tag, or when the policy selects nothing; it is
  then the first candidate. `needsCredentials` is set on an `error` whose
  cause is the registry refusing to list tags: the repository's reason is
  `AuthenticationFailed`, or its message says unauthorized, denied or
  forbidden.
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
  workload until the live object reflects it or 10 minutes pass.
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
- **WEB-16** The plan of WEB-12 also says what the change will set running,
  as `rollout`: one entry for each container, with `workload`, `container`,
  `image`, `from` (the tag running now), `to` (the tag that will run) and
  `by`. A tag change gives `by: "commit"` and the tag asked for. A change
  that leaves a container marked (automate, unlock an automated workload, a
  new policy for an automated one) gives `by: "automation"`, `policy` (the
  expression Flux will select with) and as `to` the version Flux will write
  without asking again: the latest of an `ImagePolicy` the container already
  has that selects with that same policy, its own or the one of FLX-17.
  Where no such policy has reported a version since it last changed, `to` is
  absent; flux-retro asks no registry. `older: true` marks a `to` that is an
  earlier version than `from`. A change that sets nothing running (track
  only, stop automating, lock, untrack) has an empty `rollout`.
- **WEB-17** A workload in WEB-2 has a `kind`: `Deployment`,
  `StatefulSet`, `DaemonSet`, `CronJob` (the pod workloads, DSC-19),
  `OCIRepository` (a chart) or `FluxInstance`. A chart or FluxInstance has
  one entry in `containers`, its version line (ANN-19), with the name being
  scanned as `image` and the version as `tag`; `follows` is the range it
  follows by itself (DSC-11), in which case `tag` is the version in use; a
  chart lists the HelmReleases that install it in `usedBy`; and one with no
  version to change (DSC-11) is reported as not writable, with the reason.
  Every write endpoint takes `?kind=` to name a workload that is not a
  Deployment, and an update in WEB-13 takes `kind`; with none the workload
  is a Deployment, and anything but these six kinds is `400`. A name is
  looked up among the workloads of that kind only. A workload that follows
  a range is refused with `409` and `FollowsRange`. A change that is
  waiting (WEB-9), its trail (WEB-24), the history (WEB-14, whose entries
  name the kind) and the commit lines tell workloads of one name and
  different kinds apart. Versions of a FluxInstance are spelled as
  Git spells its version: with a leading `v` or without.
- **WEB-18** A FluxInstance carries `flux`: the version `running`; the `cap`
  of FLX-19; the `components` that are not rows (DSC-12); whether it is
  `inGit`; the `operator` (DSC-14) with its version, its HelmRelease,
  whether that is in Git, and its chart's row; and `install`, which is
  - `paired` when the FluxInstance and the OCIRepository of the operator's
    chart are both in Git;
  - `chart-not-followed` when both are in Git and the HelmRelease does not
    take its chart from an OCIRepository;
  - `operator-not-in-git`, `instance-not-in-git` or `neither-in-git` when
    one or both were set up by hand, with `suggest`: the manifests that
    would bring into Git what is missing (an OCIRepository pinned at the
    operator's running version and a HelmRelease for it; the FluxInstance
    as asked for, without what the cluster added) and `path`, the directory
    of the Kustomization that applies the FluxInstance. flux-retro shows
    them and adds no file to a repository;
  - `operator-not-found` when no operator Deployment is found.
- **WEB-19** A pod workload that a HelmRelease renders names that release's
  chart in `chart`, where the chart is an OCIRepository (DSC-10): its
  namespace and name, whether it is `automated`, and the range it
  `follows`, if any. Each of its containers says how the HelmRelease's
  values, as the cluster holds them, decide its tag: `pin` is `"tag"` when
  they hold it in a `tag` of its own beside the `repository`, and `"image"`
  when it is part of one `image: name:tag` string (LOC-13). With neither,
  `chartDefault` is set: the values set no tag for the image, so the tag
  is the chart's own and moves with the chart.
- **WEB-27** *Values in a shape that is not read.* `chartDefault` says
  that the values say nothing about the image. It is not set where they
  name the image in a shape flux-retro does not read. That is the case when
  no site is found for the image (LOC-13) and yet the values hold a string
  that is the image's name, with or without a tag, or a `tag` that is the
  running tag in a mapping with no `repository`. A name of one word with
  no tag or digest, such as `nginx`, is not evidence: it is also the class
  of an ingress. The container then
  carries `valuesHint`: where in the values that is, that flux-retro does
  not read it and so cannot change the tag there, and the way out, which
  is to write `repository` and `tag` for the image into the inline values.
  A change that needs the site is refused as before with
  `ValuesImageNotFound`, in the same words and not with the chart's
  defaults as the cause. The running tag under any other key, the tag of
  another image and a longer string that contains the reference are not
  evidence: `chartDefault` stays.
- **WEB-20** A HelmRelease is upgraded one way: through its chart, or
  through an image tag in its values, not both from here. Turning
  automation on for a pod workload a HelmRelease renders is refused with
  `409` and `ChartAutomated` when the release's chart is automated or
  follows a range. Stopping automation, tracking, locking and setting a
  tag are not refused: what is already there can be changed and taken
  away. Annotations written in Git by hand are still carried out as they
  stand (ANN-18, ANN-19).
- **WEB-21** Automating a chart ends the image tag automation of the
  HelmReleases that install it, in the same commit: for each such release
  whose image tags are automated, the commit turns its automation
  annotation to `"false"` and removes its markers, and the subject says
  so. Whichever pod workload of the release the user may see and change
  carries that edit, whatever its kind or its place by name. A release
  declared in another repository or branch, or one the user may not
  change, is left as it is, and the plan's `notes` say that its image tag
  is still automated and where to stop it.
- **WEB-22** `PUT …/automation?kind=OCIRepository` with
  `{"automated": true, "unpin": true}` also hands the images of the
  HelmReleases that install the chart over to it: for every container of a
  pod workload such a release renders whose `pin` is `"tag"` (WEB-19), the
  same commit removes that tag from the values (GIT-18), and the subject
  says that the chart now decides the image. It does so whether or not the
  chart was automated before, so a pin left behind can be removed later.
  Where that leaves the values of a release setting no tag at all, the
  commit also removes flux-retro's annotations from that HelmRelease, as
  untracking does: its policy had those tags to follow and nothing else,
  so the scanning for it ends too.
  `unpin` with anything but automating a chart is `400`. A release that is
  locked, declared in another repository or branch, or not the user's to
  change, and an image whose `pin` is `"image"`, keep their tag, and the
  plan's `notes` say which and why. In the plan's `rollout` (WEB-16) each
  container handed over is an entry with `by: "chart"`, the tag running
  now as `from`, and no `to`: the chart decides it, and flux-retro does
  not read charts.

  Automating a FluxInstance also automates the operator's chart, as a
  second workload of the same commit, when that chart can be changed by the
  user, is not automated already and is declared in the same repository and
  branch. Otherwise the FluxInstance is automated alone and the plan's
  `notes` say what was left out and why. Setting a FluxInstance's version
  beyond the cap of FLX-19 is refused with `409` and `OperatorTooOld`.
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
  whether the controller is running. When the user sees workloads but none
  whose manifest can be written back, the push step does not wait in silence:
  it says how many there are and why they cannot be changed (rendered by a
  HelmRelease, not applied by a Flux Kustomization, Flux's own controllers
  that `flux bootstrap` upgrades (DSC-21), or from a source that cannot be
  pushed to) and what kind of workload can be. A blocked step says
  what it is for; it never reports progress, since the step before it is not
  done.
- **WEB-23** The push step judges credentials, not branches, and says
  whose. Each entry of `sources` names the GitRepository workloads are
  applied from (`gitRepository`), the GitRepository that is pushed with when
  that is another one (`pushWith`, DSC-15), and the secret holding the
  credentials (`secret`, as `<namespace>/<name>`, absent when there are
  none). Its `state` is `ok`; `no-credentials` when the push was denied and
  there is no secret, with two ways out: a GitRepository beside it to push
  with, given as a manifest for the same repository and branch, or a secret
  for the GitRepository itself; `denied` when a secret's credentials may
  not push; `no-access` when the secret could not be read, in which case
  the Git host is not asked, and where the cause is that flux-retro may not
  read that secret (DEP-3) there are two ways out, the narrower first: the
  secret's entry for `gitSecrets`, or its namespace for
  `gitSecretNamespaces`, each with what it lets flux-retro read; `error`
  when the
  repository could not be reached. A workload's
  `source` carries `pushWith` too. A commit refused by a branch rule
  (GIT-19) is answered `409 PushRefused` with that message, and remembered
  for its repository and branch until a commit to it goes through (GIT-21),
  as is a commit of the controller that was refused (CTL-19): its
  entry is then `refused`, says when and in the host's words why, and
  offers one way out, removing the rule, with where to find it on GitHub
  and GitLab. A `refused` entry does not keep the step from being `done`,
  since only another commit can tell whether the rule is still there.
- **WEB-24** *How a change went.* A workload carries the `trail` of its
  last change: the `action`, the `commit`, when it began (`start`), and its
  `steps` in order, each with an `id`, `start`, `end` once it is done, the
  object it is about (`of`, as "Kind namespace/name") and the commit it is
  about. The last step is the one under way. The steps are: `commit`
  (flux-retro pushed; its parts are `clone`, `edit` and `push`, GIT-20);
  `fetch` (the GitRepository the workload is applied from holds the
  commit, or a later one of the branch); `apply` (its Kustomization
  applied it; where that Kustomization depends on others of the same
  GitRepository, each is a part, and a part begins where the last of what
  it waits for ended); then, for a change that puts a marker in Git,
  `scan`, `select` and `write` (Flux's automation pushed a commit, which
  the step names), followed by `fetch` and `apply` of that commit and
  `rollout`; for a change that sets or removes a tag itself, `rollout`
  alone; for tracking, `scan` and `select`. The parts of `rollout` are the
  objects that take the version up: a chart's OCIRepository and each
  HelmRelease that installs it, or a pod workload and the HelmRelease that
  renders it. A HelmRelease's part ends when the release turns Ready
  after the upgrade, not when Helm began it, and a pod workload's part is
  not looked at before the object holds what was asked for and the release
  that renders it has upgraded: a workload that was rolled out before the
  change still says so. What ends a pod workload's part is WEB-28. A
  step's end is the time the object itself reports where
  that lies within the step, and the time flux-retro saw it otherwise. A
  step that was done before the change was made has the note `before`,
  and a `write` with nothing to write, because Git already has the version
  the policy selects, has the note `nothing`; both take no time. A part of
  `rollout` may have the note `next-run` or `manual` (WEB-28). The trail
  ends with `outcome` `live`, or `unseen` when it has not finished ten
  minutes after it began, and is then kept for an hour. For a workload that
  a Flagger Canary targets, readiness is not proof of promotion: Flagger
  can keep an idle target at zero replicas and Helm can be Ready before
  analysis. The rollout waits for the target's requested images on a
  rolled-out, serving primary. It reports Flagger's phase while waiting,
  stays open for active analysis or a suspended Canary, and ends
  `failed` for an observed new failure or `superseded` when another
  revision displaced it before promotion. It is followed
  whether or not anyone has the page open, is visible to everyone who may
  view the workload, and is held in memory only. It follows one commit of
  Flux's automation: a later one that the first makes possible is in the
  history (WEB-14).
- **WEB-25** *Track many.* `POST /api/v1/tracks` with
  `{"workloads": [{"kind", "namespace", "name"}]}` starts tracking every
  workload it names, as `{"automated": false}` does for one (WEB-4): one
  commit per repository and branch, authored by the user, whose body names
  each workload. `kind` is as in WEB-17. Tracking only starts the scanning:
  the commit sets no marker and no tag, so nothing is automated and nothing
  is released, and the plan's `rollout` (WEB-16) is empty. No request
  automates many. Between 1 and 200 workloads are taken. Each is validated
  as in WEB-7 first, and the whole request is refused, with nothing
  committed, if one of them is refused there, is listed twice, is tracked
  already (`409` and `AlreadyTracked`: writing `"false"` over its
  annotation would end an automation), is locked (`409` and `Locked`) or
  has invalid annotations (`409` and `InvalidAnnotations`). A lock and a
  mistake made by hand are for a person to look at, one workload at a time.
  A workload whose manifest the Git layers cannot edit (GIT-12) does not
  stop the others: it is left out of the commit, and the plan's `notes`
  name it with the reason. A dry run (WEB-12) and the request itself leave
  out the same. Only when no workload is left is the request refused, with
  `422` and every reason. It answers `202` with the commits, and every
  workload tracked has its pending change (WEB-9) and its trail (WEB-24).
- **WEB-26** *Whether a workload's repository can be pushed to.* A
  workload's `source` carries `push`: the verdict of WEB-23 on the
  credentials its commits are pushed with (DSC-15), as `state` (`ok`,
  `no-credentials`, `no-access`, `denied` or `error`), the `message` of a
  verdict that is not `ok`, and `checkedAt`, the time of the check. A
  verdict is about a repository, a branch and the secret that is pushed
  with, so two GitRepositories of one repository with different keys have
  a verdict each, and each is an entry of Setup's push step. Listing
  workloads asks the Git host nothing and reads no secret: it carries the
  verdict of the last check. The checks are Setup's (WEB-15) and those of
  writes. They ask the Git host at most once in five minutes while the
  answer is `ok`, and once in twenty seconds while it is not, so that a
  fix shows soon. The page asks for Setup with every refresh, so the
  verdict a row shows is at most that old, and one refresh more. Only
  credentials that were never checked are checked by the list itself,
  once. A write to a workload whose
  verdict is `no-credentials`, `no-access` or `denied` is refused before
  any Git work, a dry run included, with `409` and `CannotPush`. The
  message names the GitRepository that is pushed with, says which of the
  three it is, and points to Setup. A write is judged by a check made as
  Setup makes it, not by what a list carried. `error`, a repository that
  could not be reached, refuses nothing: the write is tried. `refused`
  (GIT-19) is no verdict on credentials and is not carried.

- **WEB-28** *Rolled out, by kind.* A Deployment's part of `rollout`
  (WEB-24) ends when its status is of the current generation and every
  replica asked for is updated and available. A StatefulSet's ends when
  its status is of the current generation, as many replicas are ready as
  are asked for, and `updateRevision` equals `currentRevision`. A
  DaemonSet's ends when its status is of the current generation and as
  many pods are updated and available as are scheduled; a DaemonSet that
  no node runs is rolled out. A CronJob's ends once the object holds the
  version, with the note `next-run`: its next run uses it, and no run is
  waited for, whether or not the CronJob is suspended. A StatefulSet or
  DaemonSet that replaces pods only when they are deleted (`OnDelete`, or
  for a StatefulSet a partition above 0) ends likewise, with the note
  `manual`. Only a Deployment reports when it was rolled out; the other
  ends are the time flux-retro saw them. A `rollout` entry of the plan
  (WEB-16) for a CronJob says `nextRun: true`.

- **WEB-29** *Read-only.* A read-only server (CTL-23) says
  `readOnly: true` in `GET /api/v1/me`; any other says `false`. It refuses
  every request that would change something (WEB-4, WEB-5, WEB-6, WEB-11,
  WEB-13, WEB-25), a dry run included, with `403` and the code `ReadOnly`,
  before the CSRF token is compared and before the body is read. No request
  makes it read a Secret or contact a Git host. So: every workload it lists
  has `canWrite: false`, whatever Kubernetes would answer, while what a
  user may see is decided as ever (AUTHZ-1); no workload carries a `push`
  verdict (WEB-26); the `git-write` step of `GET /api/v1/setup` is `done`
  with the title `Git credentials are not checked here`, no `sources`, and
  a `detail` that says the instance is read-only; and `GET /api/v1/history`
  answers `200` with no entries and, in `unavailable`, that the history is
  not available on a read-only instance. A workload's `reasons` and
  `lastCommit` are what the store of findings holds (CTL-10), which in a
  read-only instance is nothing (CTL-23). The refusal does not rest on one check: a
  server that was given no reader of Secrets loads no credentials, whether
  or not it is read-only.

## UI

A single embedded page with no build step and no third-party requests. It has
three views: Deploy, History and Setup.

- **UI-29** Every view says what flux-retro is. With its name in the top
  bar stands the label `vibe coded`, beside the name or, where the bar is
  short of room, under it. The label carries what it means: flux-retro is a
  theatrical prop, training wheels for the image automation that ships
  inside Flux; it is not offered as a product to depend on; help with it is
  best effort; nobody should plan around it being maintained. The label is a
  link to the guide *Doing it without flux-retro*
  (`docs/without-flux-retro.md`), where the same automation is written by
  hand and flux-retro is removed with the automation kept. It is shown in
  every sign-in mode, needs nothing from the API, and takes no room from the
  views. The objects and the marker lines in that guide are the ones
  flux-retro generates for the guide's own example.
- **UI-1** Deploy lists workloads in one table, one row per container,
  identified as `namespace:<kind>/name` (`deployment`, and the kinds of
  UI-31 and UI-18), with image, current tag, latest
  tag, policy, a lock indicator, an Automate control (UI-14) and an update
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
  by hand, or when it can be tracked (UI-27); no other row has a checkbox,
  and when no row can be selected the selection column is absent. "Update
  all" offers every container with an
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
- **UI-14** "Automate" is on the workload's row, a button like "Update", for
  every workload with a writable source that is not automated. It is
  confirmed (UI-2), calls WEB-4 and is disabled with the reason where the
  user may not use it (UI-4). Once a workload is automated the same place
  shows the automation mark; stopping is in the detail (UI-7). A workload
  that can never be changed from here has neither.
- **UI-15** Where a later version exists than the policy selects (WEB-3
  `newest`), the row says so beside the latest tag and names the policy that
  holds the workload back.
- **UI-16** An image Flux may not list the tags of is shown as "Needs
  credentials", not as a failed scan. The workload's notices say that
  flux-retro sets up scanning for public images only and what to do instead,
  with a link to Flux's image update guide; "Automate" is disabled for it,
  with that reason.
- **UI-17** With the plan (UI-9) the dialog says, before the lines of the
  commit, what will roll out (WEB-16): for each container the version running
  now and the version that will run, and whether the commit brings it or
  Flux's automation does right after, under which policy. It says so when
  nothing will roll out because the policy already selects what runs, when
  the version is not known yet and Flux will choose it without asking again,
  and when the version that will run is older than the one running. A plan
  that sets nothing running says that too.
- **UI-18** A chart that no HelmRelease on view installs (UI-21) and a
  FluxInstance are rows like any other, named
  `<namespace>:chart/<name>` and `<namespace>:flux/<name>`, each with its
  own place in the address, its own detail and its own history. They are
  tracked, automated, locked and updated with the same controls, in words
  that fit them: the confirmation names the chart version
  (`spec.ref.tag`) or the Flux version (`spec.distribution.version`). A
  chart's detail names the HelmReleases that install it.
- **UI-19** A row that follows a range (WEB-17) shows "Flux follows
  <range>" where "Automate" would be, counts as automated in the summary
  and never as untracked or as an update to release, and offers nothing to
  change. The range is shown whole, whatever its length. Its note says that this is automation already, in its simplest
  form, and that pinning a version and automating it here is the way to a
  Git history of what ran when. No row suggests turning a pin into a range.
- **UI-20** The Flux row's detail says how Flux is upgraded here (WEB-18):
  that automating it automates its operator's chart too, which the
  confirmation repeats; a warning when Flux is automated and its operator
  is not; for each `install` in which something is not in Git, what is
  missing, the manifests to add and where, as text to copy, with a link to
  the Flux Operator's own install guide; and the components the one version
  installs. When a newer Flux exists than the cap allows, the row and its
  detail say that the operator must be upgraded first. Notes of a plan
  (WEB-18) are shown with it.
- **UI-21** A HelmRelease is one row, `<namespace>:helmrelease/<name>`. Its
  chart, where that is a workload (WEB-17), and the pod workloads it
  renders (WEB-19), of any kind, are lines of that row and not rows of their own: the chart
  first, then each image. The row has one place in the address, which the
  address of any of its lines leads to, one detail and one history, made
  of its lines'. A chart that several releases install is a line of each.
  The summary and the filter count a release once: as automated when its
  chart or an image tag is, or its chart follows a range; as not tracked
  only when nothing of it is tracked; with an update only where one is
  offered (UI-23).
- **UI-22** A HelmRelease's row has one "Automate", and it leads to one
  choice with two ways, in this order: the chart version, marked as
  recommended, and the image tag. Each says in a sentence what it does,
  and when it cannot be chosen, why: the release has no chart that
  flux-retro follows, the chart cannot be changed, or the values do not
  name the image (WEB-19), which then comes with the chart. The chart is
  chosen to begin with whenever it can be. Where the values set an image's
  tag, the chart's way says that those values keep deciding that tag for
  as long as the line is in them (UI-24). Choosing leads to the review of
  that one change (UI-9). The row is automated when either way is, and
  says which.
- **UI-23** Once a release's chart is automated or follows a range, its
  image tags are not offered: no "Automate", "Update", "Set tag…" or
  selection for them, in the row or the detail, and the line says that
  the image comes with the chart. An image tag automation that is already
  on stays visible and can be stopped. Where an image tag is automated
  and the chart is not, the detail offers the move to the chart and says
  that the commit ends the image tag automation (WEB-21).
- **UI-24** Where the values of a HelmRelease set an image's tag in a line
  of its own (WEB-19), choosing the chart's way offers to take that line
  out of the values in the same commit (WEB-22), and the offer is taken to
  begin with: left in, the line outranks the chart's own image, and the
  chart's version would move without it. It names the image and the tag,
  and says what leaving the line in means. The same is asked wherever the
  chart's way is chosen: in the row's choice and in the detail. A chart
  that is automated already, with such a line still in the values, offers
  in the detail to remove it. The review says for each image handed over
  that it will come from the chart, and that the version is the chart's to
  decide and is not known here. A tag written as part of one `image:`
  string is not offered: the way says it has to be taken out by hand.
- **UI-30** An image that the values of its HelmRelease name in a shape
  flux-retro does not read (WEB-27) is not said to come with the chart.
  Its row says "Values not read" where it would say "With the chart", with
  `valuesHint` as the reason. The same sentence is the reason that
  "Automate" by image tag and "Update" are not offered, in the row's
  choice and in the detail, and such an image is not counted as an update.
  Where the release's chart is automated or follows a range, that is said
  instead, as for any other image of the release (UI-23).
- **UI-32** A change the API refuses for its CSRF token (`403`, `CSRF`) is
  sent once more, with the token `GET /api/v1/me` gives now. In LAN mode
  the token lives in the process, so a restart of flux-retro (an upgrade, a
  rollback, a pod moved) left every open page refusing each change until it
  was loaded again. A second refusal is shown as the first was.
- **UI-33** Under sign-in, when a user may see no workload at all, the
  page says whom Kubernetes was asked about: the user name and the groups
  as they came from the identity provider, or that there were none. The
  Deploy view's empty list says it in a sentence; Setup's push step adds it
  as a fix, with the `kubectl auth can-i` command that asks Kubernetes the
  same question, each word quoted where a shell would split it. A binding
  that names a group otherwise than the provider writes it (with hyphens
  where the provider sends underscores, say) leaves the page empty with no
  other sign. In LAN mode and with login off there is one user, and nothing
  is said.
- **UI-25** Setup shows each entry of the push step (WEB-23) with its
  state in words ("can push", "no credentials", "secret not readable",
  "read-only key", "last commit refused", "check failed") and one sentence saying whose
  credentials were checked: the GitRepository Flux deploys from, the one
  commits are pushed with when that is another, and the secret or that
  there is none. The detail of a workload names the GitRepository it is
  pushed with where that is not the one it is applied from.
- **UI-26** A change on its way is said on its row in one line: what was
  asked, the short commit, the step that is waited for and for how long.
  That line stays after the change stops being pending (UI-5), for as long
  as its trail (WEB-24) is under way, and the list keeps refreshing. The
  detail of a workload shows its last change: every step in words with how
  long it took, the parts of a step under it, the commit Flux's automation
  wrote, the total, and for a step that took no time, why. A change that
  was not seen to finish says so, and which step it was waiting for.
  Where the step under way is `rollout` and the workload's release, chart
  or FluxInstance has failed (DSC-16, DSC-22), that step and the line on
  the row say that it failed, with the message, and not how long it has
  been waited for: the wait would not end by itself. A
  length of time is written to the tenth of a second below ten seconds
  and in whole seconds above, and is measured against the server's clock.
- **UI-27** "Track all…" stands beside "Update all…", and reads "Track
  selected…" while rows are selected. A row that can be tracked can be
  selected, like a row with an update (UI-10). It offers every row nobody
  tracks that the user may change, among the rows the search and filter
  show, or only the selected ones, and tracks them together with WEB-25. A
  HelmRelease is one row and is tracked one way, the way its "Automate"
  recommends (UI-22): by its chart where it takes one from an
  OCIRepository, otherwise by the image tag in its values. A row that
  follows a range (UI-19), and a HelmRelease whose chart follows a range
  or of which a line is tracked already, are not offered: something
  follows them. The dialog names every workload, says that tracking only
  starts the scanning and that nothing is automated or released, and shows
  the plan (UI-9), one commit for each repository and branch, before
  anything is committed. Rows nobody tracks that cannot be tracked from
  here are left out: no writable source, read-only for the user, a
  repository that cannot be pushed to (UI-28), a change on its way,
  invalid annotations, a lock, and a HelmRelease with neither a chart nor
  a tag in Git to follow. The dialog says how many are left out, counted
  by reason, and names each with its reason. What the Git layers
  leave out is in the plan's notes (WEB-25). One request takes 200
  workloads; where more can be tracked the dialog says how many are left
  for the next. There is no "Automate all": automating is decided one
  workload at a time.
- **UI-28** A row whose repository cannot be pushed to (WEB-26: no
  credentials, a secret that cannot be read, a read-only key) offers
  nothing that would fail at the commit. "Automate", "Update", "Set tag…"
  and every control of its detail are disabled, and the reason is the
  verdict: which GitRepository is pushed with, what is wrong with its
  credentials, and that Setup says how to put it right. The row says so
  once under its name, with a link to Setup, and so does its detail. It
  has no checkbox. "Update all" and "Track all" leave such rows out, and
  their dialogs count them among what is left out (UI-27); "Update all"
  says the same of an update it leaves out for any other reason. A
  verdict of `error`, and a row without a verdict, disable nothing.
- **UI-31** A StatefulSet, DaemonSet or CronJob is identified as
  `namespace:statefulset/name`, `:daemonset/` or `:cronjob/`, has an
  address of its own beside a Deployment of the same name, and reads as a
  Deployment does: containers, tags, the same controls, "Track all"
  (UI-27) and "Update all" (UI-10) included. Every request it makes names
  the kind (WEB-17). Where a HelmRelease renders two workloads of one
  name, their lines say the kind. The `rollout` step of its last change
  (UI-26) says for `next-run` that the CronJob's next run uses the
  version, and for `manual` that pods take it when they are replaced;
  neither says the version is running. The review of a change (UI-17)
  says of a CronJob that the version runs from its next run.
- **UI-13** When there is no sign-in the page says so next to the user's name
  on every view, `LAN mode` (AUTH-10) or `auth disabled` (AUTH-9), with what
  that means, and offers no sign-out.
- **UI-34** On a read-only instance (WEB-29) the page says so on every
  view for as long as it is open: `read-only` next to the user's name, and
  under the header that nothing can be changed here and that the
  controller's reasons, the last commit, the push checks and the History
  are shown only by the instance that makes the changes. Every control of
  every row is disabled with the reason that the instance is read-only,
  whatever the row says of itself, and "Update all" (UI-10) and "Track all"
  (UI-27) find nothing to offer. An empty History says what the server
  gives as the reason, in the view and in a workload's detail.
