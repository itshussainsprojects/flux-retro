# Installing flux-retro

> You do not have to install it. flux-retro writes three objects and one
> comment that Flux acts on, and
> [Doing it without flux-retro](without-flux-retro.md) shows them, short
> enough to copy. The same page says how to remove flux-retro later and keep
> the automation.

This guide takes a cluster that runs Flux v2 to the point where a person signs
in, ticks a checkbox, and Flux starts updating an image. It has two halves:

- [A first look](#a-first-look), in five minutes, with no login and nothing to
  prepare. Do this first; flux-retro then tells you what your cluster is
  missing.
- [A real installation](#a-real-installation), with single sign-on, for a
  cluster other people use. [Sign-in with Pocket ID](#sign-in-with-pocket-id)
  is the same with one provider's values filled in.

There is a third way to run it, for a home lab or another network where
everyone is trusted: [LAN mode](#lan-mode), which has no sign-in at all.

## What is installed

One Deployment with one pod, a Service, a ServiceAccount and its RBAC, a
Secret, and an Ingress if you ask for one. There are no custom resource
definitions. Everything comes from a Helm chart:

| | |
| --- | --- |
| Chart | `oci://ghcr.io/kingdonb/flux-retro/chart` |
| Image | `ghcr.io/kingdonb/flux-retro`, for `linux/amd64` and `linux/arm64` |
| Versions | The chart and the image share a version. Chart `X.Y.Z` installs image `X.Y.Z`. |

Both are public: no registry login or pull secret is needed.

## What you need

| | Needed for | Notes |
| --- | --- | --- |
| Kubernetes 1.28 or newer | everything | |
| Helm 3.8 or newer, or Flux's helm-controller | installing | |
| Flux v2 | everything but the Setup page | However it was installed: `flux bootstrap`, `flux install` or the Flux Operator. |
| Flux's image-reflector-controller and image-automation-controller | tracking images | Optional parts of Flux, and often absent. [Adding them](#add-fluxs-image-controllers) is one command. |
| Deployments, StatefulSets, DaemonSets or CronJobs that Flux applies from Git | something to manage | A Flux `Kustomization` whose source is a `GitRepository` that tracks a branch. See [what it can manage](#what-flux-retro-can-manage). |
| Git credentials that may push | automating and releasing | Flux's own credentials are used, and they are usually read-only. See [Git write access](#give-fluxs-git-credentials-write-access). |
| An OpenID Connect provider | signing in | Pocket ID, Dex, Keycloak, Okta, Entra ID, GitLab and so on. Not needed for a first look. |
| A hostname with a TLS certificate | signing in | Sign-in is offered over HTTPS only: the session cookie is not sent otherwise. Served by an Ingress or by a Gateway. |

The pod must be able to reach your Git server and your OIDC provider. It does
not talk to container registries; Flux does that.

You do not have to get all of this right before installing. flux-retro starts
on whatever is there, and its **Setup** page checks each point and shows the
fix for your kind of Flux installation.

## A first look

This installs flux-retro with login switched off. Nobody but you can reach it:
with login off, the web listener is bound to loopback inside the pod, so a
Service or an Ingress cannot serve it and `kubectl port-forward` is the only
way in.

```bash
helm install flux-retro oci://ghcr.io/kingdonb/flux-retro/chart \
  --namespace flux-retro --create-namespace \
  --set insecureNoAuth=true
```

```bash
kubectl -n flux-retro rollout status deploy/flux-retro
```

```bash
kubectl -n flux-retro port-forward deploy/flux-retro 9080:9080
```

Open <http://localhost:9080>.

- **Setup** shows four checks: Flux is installed, the image controllers are
  installed, the Git credentials can push, and a workload is tracked. It stops
  at the first one that is not true and shows the command or the key to fix
  it. The page refreshes by itself.
- **Deploy** lists every Deployment, StatefulSet, DaemonSet and CronJob, with a reason on each one that cannot be
  changed.

Anyone who can port-forward to the pod acts with flux-retro's full access in
this mode, and commits are authored as one made-up user. Use it to look, then
move on to the real installation; `helm upgrade` with the values below
switches it over in place.

## Prepare Flux

The Setup page tailors these steps to your cluster. They are here for people
who want to prepare first, or who keep everything in Git.

### Add Flux's image controllers

Check whether they are there:

```bash
kubectl -n flux-system get deploy image-reflector-controller image-automation-controller
```

If they are not, add them the way Flux was installed.

**Flux Operator.** Add both to `spec.components` of your `FluxInstance`, in
Git if that is where it is kept:

```yaml
spec:
  components:
    - source-controller
    - kustomize-controller
    - helm-controller
    - notification-controller
    - image-reflector-controller
    - image-automation-controller
```

**`flux bootstrap`.** Run your bootstrap command again with two more flags.
Bootstrap is idempotent: it upgrades Flux in place. `--read-write-key` also
takes care of the next section.

```bash
flux bootstrap github --owner=<owner> --repository=<repository> --branch=main --path=<path> \
  --components-extra=image-reflector-controller,image-automation-controller \
  --read-write-key
```

**`flux install`.**

```bash
flux install --components-extra=image-reflector-controller,image-automation-controller
```

Until the image controllers exist flux-retro runs in setup mode: the pages
work, nothing is managed, and it restarts by itself once they appear.
It restarts by itself, too, when helm-controller or the Flux Operator is
installed after it started, so that it watches their kinds.

### Give Flux's Git credentials write access

flux-retro has no Git credentials of its own. To commit, it uses the Secret
that a `GitRepository` already names in `spec.secretRef`. Flux only reads,
so the `GitRepository` it deploys from usually has a read-only key or token,
or none at all, and something has to be allowed to push.

- **A deploy key (SSH).** Give the existing key write access in your Git
  host's deploy key settings. On GitHub a key's access cannot be changed:
  delete it and add the same public key again with **Allow write access**
  ticked. The Setup page shows the public key to paste. For the repository
  Flux was bootstrapped from, `flux bootstrap … --read-write-key` does all of
  this.
- **A token (HTTPS).** Replace it with one that may write to the repository.
- **No `secretRef` at all** (a repository read anonymously, which is what
  the Flux Operator's sync does for a public one). Either reference a Secret
  with a key or token that may write from that `GitRepository`, or keep a
  second `GitRepository` beside it for pushing, as below.

#### A second GitRepository to push with

A cluster often keeps the key that may write apart from the one Flux reads
with: one `GitRepository` for the Kustomizations, without credentials, and
another for image automation, with a deploy key. flux-retro follows that.
When the `GitRepository` a workload is applied from has no `secretRef`, it
looks in the same namespace for one that has, for the same repository and
the same branch, and pushes with that one: its own commits, and the
`ImageUpdateAutomation` it creates. The first by name is taken if there are
several. Flux goes on reading as before, and nothing has to be annotated.

```yaml
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata:
  name: fleet-push
  namespace: flux-system        # where the one Flux deploys from is
spec:
  interval: 1h
  url: ssh://git@github.com/acme/fleet   # the same repository; the transport may differ
  ref:
    branch: main                # the same branch
  secretRef:
    name: fleet-push-auth       # a deploy key with write access
```

Setup names both: the `GitRepository` Flux deploys from, the one commits
are pushed with, and its Secret. Nothing else is borrowed: not a
`GitRepository` in another namespace, on another branch or for another
repository, and none at all once the one Flux deploys from has a Secret of
its own. A deploy key is good for the whole repository, so a key that
pushes one branch could push another, but flux-retro only uses a key where
a `GitRepository` says it is for that branch.

#### A branch that refuses commits

Write access is not the whole of it. A rule on the branch, such as a GitHub
ruleset or branch protection that requires pull requests, turns a commit
down after the key was accepted. The check on the Setup page cannot see
such a rule, because it pushes nothing; the first commit finds it. That
commit is refused with the Git host's own words, and Setup marks the entry
"last commit refused" until one goes through.

Image automation commits straight to the branch Flux deploys from: that is
how an update goes out without anyone merging it. To automate workloads on
a branch, remove the rule for that branch, or exempt the key that pushes
from it (a GitHub ruleset can let deploy keys bypass it). Rules against
deleting the branch and against force pushes can stay: flux-retro does
neither. Pushing to a review branch in place of the deployed one is on the
[roadmap](../Roadmap.md) and not in this release.

The Secret is read in Flux's own format:

| Git URL | Keys in the Secret |
| --- | --- |
| `ssh://…` | `identity` (the private key) and `known_hosts`. Both are required: flux-retro refuses to push to a host it cannot verify. |
| `https://…` | `username` and `password`, or `bearerToken`. Optionally `ca.crt` for a private certificate authority. |

By default flux-retro may read Secrets only in `flux-system`. If a
`GitRepository` and its Secret live in another namespace, list every such
namespace in `gitSecretNamespaces`.

Listing a namespace lets flux-retro read any Secret in it whose name it
knows. Where other Secrets are kept beside the Git credentials, name the
Secrets in `gitSecrets` and leave the namespace out of
`gitSecretNamespaces`:

```yaml
gitSecretNamespaces: []
gitSecrets:
  - flux-system/fleet-push-auth
```

flux-retro can then read that Secret and nothing else in `flux-system`. The
Secret to name is the one in `spec.secretRef` of the `GitRepository` that is
pushed with; Setup shows it on each entry of its push step.

The Setup page asks the Git server whether the credentials may push, without
pushing anything. Its verdict is about a `GitRepository`'s credentials, not
about a branch: two entries for one repository are two `GitRepository`
objects with different Secrets.

### What write access to that branch means

A key that may push to a branch Flux deploys can do whatever Flux does with
that branch. flux-retro writes annotations, markers and tags, but the key
does not know that: whoever holds it, and anyone who may push to the branch,
can commit any manifest there, and Flux applies it.

A pull request would stand in between, and a branch that image automation
commits to cannot require one. On such a branch the usual fence
is `spec.serviceAccountName` on the Flux `Kustomization`: an account that may
edit one namespace and nothing else. Know where that fence stops. Flux adds
its own kinds to the `edit` role, so such an account may also create a
`HelmRelease`, a Flux `Kustomization` or a Flux Operator `ResourceSet`, and
one of those that names no service account is carried out by its controller
with the controller's own account, which is normally cluster-admin. The fence
holds plain manifests. It does not hold Flux objects.

Flux's [multi-tenancy lockdown](https://fluxcd.io/flux/installation/configuration/multitenancy/)
closes this: the controllers get a default service account
(`cluster.multitenant` in a `FluxInstance`) and no longer act as themselves
for an object that names none. It changes how every release on the cluster is
applied, so it is a decision about the cluster, not about flux-retro. Without
it, treat write access to such a branch as access to the cluster, and give it
only to people who have that anyway. Setting `serviceAccountName` on each
`HelmRelease` in the branch is worth doing, but nothing keeps a later commit
from taking it out.

## A real installation

### 1. Register flux-retro with your OIDC provider

Create a confidential client (one with a client secret) with:

| Setting | Value |
| --- | --- |
| Redirect URL | `https://<your host>/auth/callback` |
| Post-logout redirect URL | `https://<your host>/`, with the slash at the end, where the provider supports signing out from the application. |
| Flow | Authorization code. PKCE is used and may be required. |
| Scopes | `openid`, `profile`, `email`, `groups` |

Note the issuer URL, the client ID and the client secret.

Some providers reject a scope they do not know, and some put groups in a
claim with another name. Adjust `oidc.scopes` and `oidc.groupsClaim` to match
yours.

### 2. Create the Secret

Keeping the client secret out of Helm values means it is in neither your shell
history nor Git. The session key encrypts login cookies; with a fixed key,
people stay signed in when the pod restarts.

```bash
kubectl create namespace flux-retro
```

```bash
kubectl -n flux-retro create secret generic flux-retro-oidc \
  --from-literal=oidc-client-secret='<the client secret>' \
  --from-literal=session-key="$(openssl rand -base64 32)"
```

If you manage Secrets in Git (SOPS, External Secrets, Sealed Secrets), create
the same two keys that way instead.

### 3. Write the values

```yaml
# values.yaml
oidc:
  issuerURL: https://dex.example.com
  clientID: flux-retro
  redirectURL: https://flux-retro.example.com/auth/callback
  existingSecret: flux-retro-oidc

ingress:
  enabled: true
  className: nginx
  hosts:
    - host: flux-retro.example.com
      paths:
        - path: /
          pathType: Prefix
  tls:
    - secretName: flux-retro-tls
      hosts:
        - flux-retro.example.com
```

The host in `redirectURL` must be the host people open. The Ingress is an
ordinary one, so certificates work as they do for your other applications
(cert-manager annotations go in `ingress.annotations`). If you expose the
Service another way, leave `ingress.enabled` off and point it at Service
`flux-retro`, port 80.

#### With the Gateway API

If your cluster has a Gateway instead of an Ingress controller, replace the
`ingress` block with an `httpRoute`. The chart creates one `HTTPRoute` that
attaches flux-retro to a Gateway you already have; it does not create a
Gateway.

```yaml
httpRoute:
  enabled: true
  parentRefs:
    - name: shared-gateway        # your Gateway
      namespace: gateway-system   # the namespace it is in
      sectionName: https          # the HTTPS listener on it
  hostnames:
    - flux-retro.example.com
```

- **The Gateway must admit the route.** A listener says which namespaces may
  attach routes (`allowedRoutes`). If yours admits a fixed list, add the
  namespace flux-retro is in. To check, after installing:

  ```bash
  kubectl -n flux-retro get httproute flux-retro -o jsonpath='{.status.parents[*].conditions[?(@.type=="Accepted")]}'
  ```

- **`hostnames` is required.** Without one a route answers for every name the
  Gateway serves, and for its bare address. Create a DNS record for the name
  that points at the Gateway's address.
- **TLS belongs to the listener**, not to the route. Attach to an HTTPS
  listener and nothing else is needed: TLS ends at the Gateway, and
  flux-retro is reached over plain HTTP inside the cluster.
- **Name the listener.** Without `sectionName` a route attaches to every
  listener that admits it, the plain-HTTP ones included, and the page would
  be served there without being able to sign anyone in.
- **Not behind a plain-HTTP listener.** Sign-in over plain HTTP is not
  offered, and the chart refuses a redirect URL that is not `https://`. The
  session cookie is only sent over HTTPS.
- **Not with `insecureNoAuth`.** Without login the listener is bound to
  loopback inside the pod, where no Gateway can reach it; the chart refuses
  the combination. [LAN mode](#lan-mode) is the way to serve flux-retro
  through a Gateway without sign-in.

[Settings](#settings) lists everything else.

### 4. Install

With Helm:

```bash
helm upgrade --install flux-retro oci://ghcr.io/kingdonb/flux-retro/chart \
  --namespace flux-retro --create-namespace \
  --values values.yaml
```

That installs the newest release. Add `--version X.Y.Z` to pin one.

Or with Flux, in the repository Flux applies:

```yaml
apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: flux-retro
  namespace: flux-retro
spec:
  interval: 10m
  url: oci://ghcr.io/kingdonb/flux-retro/chart
  layerSelector:
    mediaType: application/vnd.cncf.helm.chart.content.v1.tar+gzip
    operation: copy
  ref:
    semver: "0.x"
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: flux-retro
  namespace: flux-retro
spec:
  interval: 30m
  releaseName: flux-retro
  chartRef:
    kind: OCIRepository
    name: flux-retro
  values:
    oidc:
      issuerURL: https://dex.example.com
      clientID: flux-retro
      redirectURL: https://flux-retro.example.com/auth/callback
      existingSecret: flux-retro-oidc
    ingress:
      enabled: true
      # … as in values.yaml above
```

`ref.semver` decides which releases Flux moves to by itself: `"0.x"` follows
every `0` release, `"0.x-0"` takes the candidates (`-rc.N`) as well, and
`"0.3.0"` stays on one. Neither range moves to 1.0.0. Keep a `Namespace` named
`flux-retro` in Git next to these, and create the Secret from step 2 in it.

### 5. Check it

```bash
kubectl -n flux-retro rollout status deploy/flux-retro
```

```bash
kubectl -n flux-retro logs deploy/flux-retro
```

Open `https://<your host>`. You are sent to your provider and back. If the
page then lists no workloads, that is the next section.

## Sign-in with Pocket ID

[Pocket ID](https://pocket-id.org) is an OIDC provider that signs people in
with passkeys. This is [a real installation](#a-real-installation) with the
values that work for it, behind a Gateway. It was checked against Pocket ID
3.0.0 by `make e2e-oidc`, which builds all of it in a throwaway cluster,
moves an installation from LAN mode to sign-in and signs two people in;
[`hack/e2e/oidc.sh`](../hack/e2e/oidc.sh) is a worked example of every step
here, done through Pocket ID's API. On a real cluster, a person signed in
with a passkey and saw every row once their binding named the group's
Name ([step 1](#1-in-pocket-id-groups-and-the-client)).

What Pocket ID does that matters:

| | |
| --- | --- |
| Issuer URL | Pocket ID's own address, its `APP_URL`: `https://id.example.com`. |
| User name | `preferred_username` is the Pocket ID user name. `email` is the address, and `email_verified` is `false` until the address is verified in Pocket ID. |
| Groups | `groups` holds the **Name** of each group, not its friendly name. It is sent when the `groups` scope is asked for, which flux-retro does by default. |
| Callback URLs | Must be `https://`, or on the machine itself, unless Pocket ID runs with `ALLOW_INSECURE_CALLBACK_URLS`. flux-retro signs in over HTTPS only, so leave that off. |
| PKCE | Supported. flux-retro always uses it, so the client can require it. |
| Sign-out | Pocket ID has an `end_session_endpoint`. Signing out of flux-retro signs out of Pocket ID as well. |

### 1. In Pocket ID: groups and the client

Create a group for each set of people who get the same access, and put the
people in. The group's **Name** is what Kubernetes will be asked about.
Pocket ID fills the Name in from the friendly name as you type: in lower
case, with each character other than a letter, a digit or `_` made `_`. A
friendly name `flux-retro-admins` gives the Name `flux_retro_admins`,
unless you edit the Name yourself, which may hold hyphens. Bind roles to
the Name as it stands there.

Then add a client, under **Clients**:

| Setting | Value |
| --- | --- |
| Type | Confidential. flux-retro has a client secret. |
| Callback URLs | `https://flux-retro.example.com/auth/callback` |
| Logout callback URLs | `https://flux-retro.example.com/` with the slash at the end. It is under **Advanced**. |
| PKCE | On. |
| Who can sign in | The groups that may use flux-retro. A client made in the UI starts with none, and nobody can sign in until one is allowed. |

Note the client ID and the client secret. The secret is shown once.

Without the logout callback URL, signing out still ends both sessions, and
leaves the person on a Pocket ID page. With a wrong one Pocket ID asks the
person to confirm the sign-out by hand.

### 2. The Secret

As in [step 2 above](#2-create-the-secret):

```bash
kubectl create namespace flux-retro
```

```bash
kubectl -n flux-retro create secret generic flux-retro-oidc \
  --from-literal=oidc-client-secret='<the client secret>' \
  --from-literal=session-key="$(openssl rand -base64 32)"
```

### 3. An HTTPS listener on the Gateway

The route needs a listener with `protocol: HTTPS` and a certificate for the
host name, on the Gateway you already run. The certificate is a Secret of
type `kubernetes.io/tls` in the Gateway's namespace, from cert-manager or made
by hand.

```yaml
# In the spec of your Gateway
listeners:
  - name: websecure
    protocol: HTTPS
    port: 8443                  # with Traefik: the port of its websecure entry point
    tls:
      certificateRefs:
        - name: flux-retro-tls
    allowedRoutes:
      namespaces:
        from: All               # or a selector that includes flux-retro's namespace
```

### 4. The values

```yaml
# values.yaml
oidc:
  issuerURL: https://id.example.com
  clientID: <the client ID>
  redirectURL: https://flux-retro.example.com/auth/callback
  existingSecret: flux-retro-oidc
  usernameClaim: preferred_username

httpRoute:
  enabled: true
  parentRefs:
    - name: shared-gateway
      namespace: gateway-system
      sectionName: websecure    # the HTTPS listener
  hostnames:
    - flux-retro.example.com
```

- **`usernameClaim`.** With `preferred_username` a person is their Pocket ID
  user name, `jane`. The default, `email`, also works, but only for
  addresses Pocket ID has verified: flux-retro refuses an unverified address
  as a user name, as the Kubernetes API server does. Addresses count as
  verified when a person confirms theirs, when an administrator marks it, or
  for new addresses when Pocket ID runs with `EMAILS_VERIFIED=true`. With
  either claim, an address that is not verified is not used as the author
  of commits: the user name stands in for it.
- **`scopes` and `groupsClaim`.** The defaults are right: `openid`,
  `profile`, `email`, `groups`, and the `groups` claim.
- **`redirectURL`** must be `https://` and must be the callback URL of the
  client, character for character.
- **`issuerURL`** is the address people's browsers use, and the pod must
  reach Pocket ID under that same address. On a home network, check that the
  name resolves inside the cluster to something that serves it. Where it
  resolves to a public address the cluster cannot reach, give the pod the
  address it can, for flux-retro alone:

  ```yaml
  hostAliases:
    - ip: 192.0.2.10            # Pocket ID's address on the inside
      hostnames: [id.example.com]
  ```

Then [install](#4-install), or upgrade.

### 5. Coming from LAN mode

LAN mode refuses requests that arrived over HTTPS, and the chart refuses
`lanMode` together with `oidc`, so the two cannot overlap. Make the move in
one change: take `lanMode` out, put `oidc` in, and point the route's
`sectionName` at the HTTPS listener in place of the plain-HTTP one.

```yaml
# before                          # after
lanMode:                          oidc:
  enabled: true                     issuerURL: https://id.example.com
httpRoute:                          # … as in step 4
  parentRefs:                     httpRoute:
    - name: shared-gateway          parentRefs:
      sectionName: web                - name: shared-gateway
                                        sectionName: websecure
```

One `helm upgrade`, or one commit for Flux to apply, does it. From then on
commits made in the UI are authored by the person who made them, and what a
person sees is what Kubernetes lets them see: until there is a RoleBinding,
that is nothing.

### 6. RoleBindings for a group

flux-retro asks Kubernetes about the user name and the groups from Pocket
ID; see [Give people access](#give-people-access). For a Pocket ID group
named `developers` that may change what is in the namespace `apps`, and a
group `everyone` that may look:

```bash
kubectl create rolebinding flux-retro-edit -n apps --clusterrole=edit --group=developers
```

```bash
kubectl create rolebinding flux-retro-view -n apps --clusterrole=view --group=everyone
```

Or, kept in Git:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: flux-retro-edit
  namespace: apps
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: edit
subjects:
  - apiGroup: rbac.authorization.k8s.io
    kind: Group
    name: developers            # the Name of the group in Pocket ID
```

To check, with a person's Pocket ID user name and groups:

```bash
kubectl auth can-i patch deployment/<name> -n apps --as jane --as-group developers
```

What arrived is shown where it matters: a person who may see nothing is
told, on the Deploy page and in Setup, the user name and groups Kubernetes
was asked about, and flux-retro logs a line `signed in` with both for each
sign-in. A binding has to name a group exactly as it is written there.

Pocket ID's names are used as they are. To keep them apart from other names
in your RBAC, set `oidc.usernamePrefix` and `oidc.groupsPrefix`, for example
to `pocketid:`, and bind roles to `pocketid:developers`.

Bind roles to groups, not to user names. Only an administrator puts people
in a Pocket ID group, but a person may change their own user name and
address in Pocket ID, to any that is free, unless its administrator has
turned off the editing of one's own account (the application setting
`allowOwnAccountEdit`). A RoleBinding for `--user jane` then belongs to
whoever is named `jane` today. The name and address on the commits a person
makes come from Pocket ID too. Turn that setting off if either matters.

### 7. A private certificate authority

On a home network the certificate of `id.example.com` often comes from a CA
of your own. flux-retro's pod has to trust that CA to talk to Pocket ID, or it
stops at start with `certificate signed by unknown authority`. Give it the
CA's certificate, in PEM:

```bash
kubectl -n flux-retro create configmap home-ca --from-file=ca.crt=/path/to/ca.crt
```

```yaml
oidc:
  caBundle:
    configMap: home-ca          # or `secret:`; `key:` if it is not ca.crt
```

The certificates in it are trusted for requests to the issuer only, and the
public CAs stay trusted. The file is read when the pod starts. Browsers have
to trust the CA too, for both host names; that is set up on each device, not
here.

### 8. Signing out

**Sign out** ends the session in flux-retro and sends the browser to Pocket
ID, which ends its own and sends it back. The page then asks for sign-in
again.

- A session that was signed out stays refused, also for a copy of its cookie,
  until it would have expired. flux-retro remembers that in memory: after a
  restart of the pod such a copy works again for what is left of
  `session.ttl`.
- Signing out of Pocket ID itself, or being removed there, does not end a
  flux-retro session. It lasts until it expires, `session.ttl`, 8 hours
  unless set. Shorten it if that matters.

## LAN mode

LAN mode has no sign-in. Everyone who can reach the address is one shared
user with full access to everything flux-retro can do, which includes
committing to your Git repositories. It is for a network where that is
acceptable, such as a home lab behind a firewall, and for nothing else.

```yaml
# values.yaml
lanMode:
  enabled: true

httpRoute:
  enabled: true
  parentRefs:
    - name: shared-gateway
      namespace: gateway-system
      sectionName: web          # a plain-HTTP listener
  hostnames:
    - flux-retro.lan
```

An `ingress` without `tls` works the same way. Then create a DNS record, in
your internal DNS only, that points the name at the Gateway's address.

What it does to keep the damage of a mistake small:

- **It is never the default.** The chart refuses to install without sign-in
  unless you set `lanMode.enabled` or `insecureNoAuth` yourself, and refuses
  both together, or either together with OIDC.
- **It answers only for its own names**: the host names of the route and the
  ingress, plus `lanMode.hosts`. A request for any other name, or for the
  bare address, is refused. That is what stops a web page elsewhere from
  reaching flux-retro through your browser by pointing a name of its own at
  the address.
- **It refuses HTTPS.** A request that reached it over HTTPS is turned away,
  and the chart refuses `lanMode` with `ingress.tls`. An HTTPS address is one
  people reach from farther away, and that calls for sign-in. When you put
  TLS in front of flux-retro, configure OIDC at the same time:
  [Coming from LAN mode](#5-coming-from-lan-mode) shows the change.
- **A change still needs a token the page holds**, so another site cannot
  make your browser submit one.
- **The page says so**: `LAN MODE` is shown next to the user name on every
  view.

What it does not do: tell people apart. Every commit made through the UI is
authored by the one identity in `lanMode.user` (`lan@localhost` unless you
set it), and Kubernetes RBAC is not consulted. Do not forward the address
from your router or route it from a gateway that faces outside.

`kubectl port-forward` keeps working in LAN mode.

## A read-only instance

A second flux-retro beside the first, on the same cluster, that shows the
dashboard and cannot change anything. It is for looking: a view to leave
open, or to give to people and tools that have no business committing. It
also limits the blast radius should that instance be broken into: there is
nothing in it to commit with, and nothing in its permissions to change the
cluster with.

```bash
helm install flux-retro-view oci://ghcr.io/kingdonb/flux-retro/chart \
  --namespace flux-retro-view --create-namespace \
  --set readOnly=true \
  --set insecureNoAuth=true

kubectl -n flux-retro-view port-forward deploy/flux-retro-view 9080:9080
```

Then open <http://localhost:9080>. Give it a release name of its own, as
here: two releases of the same name would share one ClusterRole. It works
with sign-in too: set the `oidc` values as in
[A real installation](#a-real-installation), with a redirect URL of its own,
and each person sees the namespaces Kubernetes lets them see. Make it a
Secret of its own, with a session key of its own, and never copy the first
instance's: a session is whatever that key seals, so whoever takes the key
from this instance could sign in to the other one as anyone, and change
things there. A separate client at your identity provider is better too.

What it cannot do:

- **Reconcile.** It runs no controller: it creates, changes and deletes no
  Flux object, records no Event and patches no annotation.
- **Change anything through the page or the API.** Every such request is
  refused with `403`, a dry run included, before anything is read or cloned.
  Every row says it cannot be changed, whoever is looking.
- **Read a Secret.** The chart gives it no Role for Secrets, whatever
  `gitSecretNamespaces` says, and refuses to install with `gitSecrets` set.
  It never holds your Git credentials.
- **Reach your Git host.** It clones nothing and checks no push.
- **Write to the cluster at all.** Its ClusterRole is `get`, `list` and
  `watch` on the workloads and the Flux objects the dashboard reads, and
  with sign-in the SubjectAccessReviews that ask Kubernetes about the
  person. Nothing else.

What it does not show, and why:

- **The controller's reasons** for a row (why something was refused or is
  waiting) and **the last commit**. The controller finds those while it
  reconciles and keeps them in its own memory, and this instance runs no
  controller. The instance that makes the changes shows them.
- **Whether a repository can be pushed to.** Finding out takes the
  credentials. Setup says on its Git step that it was not checked.
- **History.** It is read from the Git log, with the same credentials. The
  History view is empty and says so.

Everything else is there: what runs, what is tracked and automated, the
latest tags Flux has found, locks, and whether what runs is what Git says.
The page says `read-only` next to the user name, and under the header what
is missing.

It is no stricter about who gets in than any other instance. With
`insecureNoAuth` the listener is bound to loopback in the pod, and with
sign-in or `lanMode` the rules are the ones above. What it shows is the
names, images and versions of what your cluster runs: decide who may see
that as you would for the first instance.

## Give people access

flux-retro has no users, roles or permissions of its own. It asks Kubernetes
what the signed-in person may do:

| To | The person needs, in that namespace |
| --- | --- |
| see a Deployment | `list` on `deployments.apps` |
| change one (automate, lock, release, set a policy) | `patch` on that `deployments.apps` object |
| see or change a StatefulSet, DaemonSet or CronJob | the same on `statefulsets.apps`, `daemonsets.apps` or `cronjobs.batch` |
| change anything a `HelmRelease` renders | also `patch` on that `helmreleases.helm.toolkit.fluxcd.io` object |
| change a chart | `patch` on its `ocirepositories.source.toolkit.fluxcd.io` object |
| change Flux itself | `patch` on its `fluxinstances.fluxcd.controlplane.io` object |

Each kind is asked about by itself. Someone who may list Deployments and
not StatefulSets sees no StatefulSet, and a chart and Flux itself are seen
by whoever may list Deployments in their namespace.

So the built-in `view` and `edit` roles are enough:

```bash
kubectl create rolebinding flux-retro-view -n apps --clusterrole=view --group=developers
```

```bash
kubectl create rolebinding flux-retro-edit -n apps --clusterrole=edit --user=jane@example.com
```

The names Kubernetes is asked about come from the login:

| | Comes from | Default |
| --- | --- | --- |
| User name | the claim named by `oidc.usernameClaim`, after `oidc.usernamePrefix` | the `email` claim, no prefix |
| Groups | the claim named by `oidc.groupsClaim`, each after `oidc.groupsPrefix` | the `groups` claim, no prefix |

These settings mirror the kube-apiserver flags of the same names. If your API
server already uses OIDC, set them to the same values and the RBAC you have
applies unchanged. If it does not, nothing needs to change on the API server:
flux-retro only asks it whether a user of that name would be allowed, so role
bindings for those names are all it takes.

To check what a person will be able to do:

```bash
kubectl auth can-i patch deployment/<name> -n apps --as jane@example.com --as-group developers
```

Nobody is given access to the cluster by this. flux-retro never patches a
workload; `patch` is only the question it asks. What a person can do through
it is commit to Git, as themselves: their name and email are the commit's
author.

## Automate the first workload

Either tick **Automate** on a workload in the dashboard, or add the
annotations to its Deployment in Git yourself:

```yaml
metadata:
  annotations:
    image-automation.fluxcd.io/automated: "true"
    image-automation.fluxcd.io/policy: semver:^1.2.0
```

Both end in the same Git commit. Within a few minutes:

1. Flux applies the annotation.
2. flux-retro creates an `ImageRepository` and an `ImagePolicy` for each
   container, commits a setter marker onto the line in Git that decides the
   image tag, and creates an `ImageUpdateAutomation`.
3. Flux scans the registry and, when the policy selects a newer tag, commits
   it and applies it.

`automated: "false"` tracks without changing anything: the dashboard shows
what is available and you release by hand. The
[annotation contract](../README.md#the-annotation-contract) has every
annotation and policy expression, and
[the dashboard](../README.md#the-dashboard) describes the rest of the UI.

Private registries need nothing from flux-retro: Flux does the scanning, and
the generated `ImageRepository` uses the workload's own image pull secret
(the first one it lists).

### How long a change takes

"A few minutes" is the worst case. The detail of a workload shows how its
last change went, under **Last change**: each step, how long it took, and
the parts of a step where it has any. The row says which step is waited for
while the change is on its way. These are the steps, and what decides how
long each one is:

| Step | Who does it | What it waits for |
| --- | --- | --- |
| Committed and pushed | flux-retro | The Git host, twice: once to bring its clone to the head of the branch, once to push. |
| Flux fetched the commit | source-controller | flux-retro asks for the fetch as soon as it has pushed, so this does not wait for the `GitRepository`'s `interval`. A commit made any other way does, unless a webhook tells Flux. |
| Flux applied it | kustomize-controller | The Kustomizations that apply from that `GitRepository` react to its new revision. One that has `dependsOn` is not started until what it depends on is Ready at that revision, and it tries again only after a pause (kustomize-controller's `--requeue-dependency`; 5 s on the cluster measured below), so a chain of layers costs a pause for each layer. The parts of the step are those Kustomizations. |
| Flux scanned for versions | image-reflector-controller | A new `ImageRepository` is scanned at once. One that was there already was scanned before, and the step says so. |
| The policy selected a version | image-reflector-controller | Nothing: it follows the scan. |
| Flux's automation committed the version | image-automation-controller | A new `ImageUpdateAutomation` runs at once, and one that was there already ran within seconds of its policy selecting a new version when this was measured. If Git already has the version the policy selects, there is nothing to commit and the change ends here. |
| Flux fetched that commit, and applied it | as above | flux-retro asks for this fetch too. The apply waits for the same chain. |
| The version is running | helm-controller, Kubernetes | Pulling the chart, upgrading each release that installs it, pulling images and starting pods. |

Measured on a single-node cluster whose workloads sit behind a chain of
four Kustomizations, for a chart that was automated with one click:

| Step | Took |
| --- | --- |
| Committed and pushed | 2 s |
| Flux fetched the commit | 1 s |
| Flux applied it | 15 s, 5 s for each layer after the first |
| Flux scanned, and the policy selected | 2 s |
| Flux's automation committed the version | 3 s |
| Flux fetched that commit | 1 s |
| Flux applied it | 16 s, the same chain |
| The chart was pulled and the release upgraded | 2 s |
| **In all** | **41 s** |

Three quarters of that is the chain, twice. On the same cluster a change
applied by a Kustomization that depends on nothing took 25 seconds from the
click to an upgraded release, 15 of them the new pod pulling its image and
taking over.

A trail follows one commit of Flux's automation. When that commit makes
another possible, as a new Flux Operator does for the Flux version it can
install, the second is in History. flux-retro keeps a trail for an hour
and in memory only, and stops watching a change that has not finished after
ten minutes; the trail then says which step it was waiting for.

The last step ends by the workload's kind. A Deployment, StatefulSet or
DaemonSet is waited for as `kubectl rollout status` waits. A CronJob is
done once it holds the version: its next run uses it, and no run is waited
for. A StatefulSet or DaemonSet that replaces pods only when they are
deleted (`OnDelete`, or a partition above 0) is done likewise, and the
trail says that its pods take the version when they are replaced.

### What flux-retro can manage

A row can be changed when all of this is true:

- it is an `apps/v1` Deployment, StatefulSet or DaemonSet, a `batch/v1`
  CronJob, an `OCIRepository` that holds a Helm chart, or a Flux Operator
  `FluxInstance`;
- no operator made it: an object with a controller owner reference is not
  declared in Git, whatever labels it carries;
- a Flux `Kustomization` applies it, or the `HelmRelease` that renders it
  (Flux labels what it applies with `kustomize.toolkit.fluxcd.io/name` and
  `/namespace`);
- that Kustomization's source is a `GitRepository` tracking a branch,
  written as `ref.branch: main` or as `ref.name: refs/heads/main` (the form
  the Flux Operator's sync writes);
- its version is one line in Git: an image tag in a manifest, a kustomize
  overlay, a strategic-merge patch file, an `images:` entry or the inline
  values of a `HelmRelease`, in the HelmRelease itself or in a
  strategic-merge patch file of an overlay; `spec.ref.tag` of the
  `OCIRepository`; or `spec.distribution.version` of the `FluxInstance`.

A row of one of these kinds that fails another of these conditions is still
listed, read-only, with the reason. Jobs, bare Pods and kinds of other API
groups (Argo Rollouts, Knative) are not rows at all.

A `HelmRelease` is one row, holding its chart and the images it renders, and
it is upgraded one way. **Automate** on the row asks which:

- **The chart version**, recommended. Flux follows new versions of the chart
  and upgrades the release to each. A chart version brings the image it was
  released with. If the values of the HelmRelease set an image's tag, that
  tag outranks the chart's own for as long as it is there. Choosing the
  chart therefore offers, ticked, to take it out in the same commit; the
  image's own policy and scanning end with it. The review cannot say which
  image version the chart brings, because flux-retro does not read charts.
  A tag written as part of one `image: name:tag` string, or set by a digest
  or a variable, has to be taken out by hand, and the choice says so.
- **The image tag.** Flux follows new tags of the image and writes each into
  the values of the HelmRelease, and the chart stays where Git pins it. This
  fits a chart that cannot be followed (a `HelmRepository`, say), or an
  image released more often than its chart.

Once the chart is automated, or follows a range, the image tags of its
releases come with the chart: flux-retro does not offer to automate them and
refuses the request. Automating a chart ends the image tag automation of the
releases that install it, in the same commit. Annotations you write in Git
yourself are still carried out as they stand, so both ways can be on if you
put them there; the row then shows both and offers to stop the image tag.
A chart that is automated with a tag still in the values offers **Let the
chart decide the image** in the detail, which removes it.

A line that follows a range (`ref.semver`, or `version: "2.x"` in a
`FluxInstance`) is listed as following it. Flux upgrades it without a commit,
and flux-retro does not change it. Flux's
[OCIRepository reference](https://fluxcd.io/flux/components/source/ocirepositories/)
and the Flux Operator's
[FluxInstance reference](https://fluxoperator.dev/docs/crd/fluxinstance/)
describe the ranges.

The Flux row never offers a Flux version that the running Flux Operator does
not install. Upgrade the operator first, or automate the row, which sets up
both. The operator's own
[installation guide](https://fluxoperator.dev/docs/guides/install/) covers
keeping the operator in Git.
The README lists [when it will not write](../README.md#when-it-will-not-write)
and the [limitations](../README.md#limitations).

## Settings

Set these with `--set`, in a values file, or under `values:` in a HelmRelease.

| Value | Default | What it does |
| --- | --- | --- |
| `oidc.issuerURL`, `oidc.clientID`, `oidc.redirectURL` | none | Sign-in. All three are required unless `lanMode.enabled` or `insecureNoAuth` is set. The redirect URL must be `https://`. |
| `oidc.clientSecret` | none | The client secret, stored in the chart's own Secret. Prefer `oidc.existingSecret`. |
| `oidc.existingSecret` | none | A Secret you made, with the key `oidc-client-secret` and optionally `session-key`. |
| `oidc.scopes` | `openid`, `profile`, `email`, `groups` | Scopes asked for at login. |
| `oidc.usernameClaim`, `oidc.usernamePrefix` | `email`, none | The Kubernetes user name. |
| `oidc.groupsClaim`, `oidc.groupsPrefix` | `groups`, none | The Kubernetes groups. |
| `oidc.caBundle.configMap`, `oidc.caBundle.secret`, `oidc.caBundle.key` | none, none, `ca.crt` | A ConfigMap or a Secret with the certificates of a private CA, trusted for requests to the issuer. See [A private certificate authority](#7-a-private-certificate-authority). |
| `session.ttl` | `8h` | How long a login lasts. |
| `session.key` | generated | Cookie encryption key, `openssl rand -base64 32`. Generated on install and kept across upgrades when empty. Ignored with `oidc.existingSecret`. |
| `ingress.*` | off | An ordinary Ingress: `enabled`, `className`, `annotations`, `hosts`, `tls`. |
| `httpRoute.*` | off | A Gateway API `HTTPRoute` instead: `enabled`, `parentRefs`, `hostnames`, `annotations`, `labels`. See [With the Gateway API](#with-the-gateway-api). |
| `service.type`, `service.port` | `ClusterIP`, `80` | The Service in front of the web listener. |
| `watchNamespaces` | all | Manage only these namespaces. |
| `excludeNamespaces` | `kube-system`, `kube-public`, `kube-node-lease` | Never manage these. |
| `gitSecretNamespaces` | `flux-system` | Namespaces where flux-retro may read Git credentials: any Secret in them. |
| `gitSecrets` | none | Single Secrets flux-retro may read, as `<namespace>/<name>`, in place of their whole namespace. |
| `scanMode` | `annotated` | `all` also scans workloads nobody annotated, so the dashboard shows updates for everything. Mind registry rate limits. |
| `scanInterval`, `automationInterval` | `5m`, `5m` | How often Flux scans registries and looks for tags to commit. |
| `annotationPrefix` | `image-automation.fluxcd.io` | The prefix of the annotations. Use a domain you own if you prefer. |
| `legacyAnnotations` | `false` | Also read Flux v1's `fluxcd.io/automated` and `fluxcd.io/tag.<container>`. |
| `git.authorName`, `git.authorEmail` | `flux-retro`, a no-reply address | The committer of every commit, and the author of the ones no person asked for. |
| `image.repository`, `image.tag`, `image.pullPolicy`, `imagePullSecrets` | the published image, at the chart's version | For a mirror or a private copy of the image. |
| `resources`, `nodeSelector`, `tolerations`, `affinity`, `podAnnotations`, `podLabels` | modest requests | The usual pod settings. |
| `hostAliases` | none | Fixed addresses for names, in the pod alone: for an issuer whose name resolves, inside the cluster, to an address the pod cannot reach. See [The values](#4-the-values). |
| `lanMode.enabled`, `lanMode.user`, `lanMode.hosts` | off | No sign-in, served through the route or ingress, on a network you trust. See [LAN mode](#lan-mode). |
| `insecureNoAuth`, `devUser` | `false` | No login; reachable by port-forward only. For a first look. |
| `readOnly` | `false` | The dashboard and nothing else: no controller, no change, no Secret read, no Git host contacted. For a second release beside the first. See [A read-only instance](#a-read-only-instance). |
| `extraArgs` | none | Extra command-line flags. |

flux-retro runs one replica, on purpose. Do not scale it.

Prometheus metrics are on port 8080 at `/metrics`.

## Upgrading

```bash
helm upgrade flux-retro oci://ghcr.io/kingdonb/flux-retro/chart \
  --namespace flux-retro --values values.yaml --version X.Y.Z
```

Leave `--version` out for the newest release.

With Flux, a new release that matches `ref.semver` is installed by itself.

What flux-retro knows is in Git and in the cluster, so an upgrade or a
restart only costs the few seconds it takes to read them again. The one thing
the pod keeps is the list of sessions that signed out, which a restart
forgets ([Signing out](#8-signing-out)).

From 0.1 to 0.2: `insecureCookies` is no longer a setting, and the chart
fails while it is set. Everyone is signed out once: sessions from before
carry no ID, and a session without one is no session.

From 0.2 to 0.3: the chart's ClusterRole may now read StatefulSets,
DaemonSets and CronJobs. Upgrade the chart and the image together, and do
not set `image.tag` alone.

Each release from 0.2.0 on has notes, with how to upgrade, under
[Releases](https://github.com/kingdonb/flux-retro/releases).

Published tags are never moved, and there is no `latest`. Besides releases,
every commit on `main` is published as an image tagged
`main-<sha8>-<unix time>`. To try one, set `image.tag` to it; to follow them,
see [Install](../README.md#install) in the README. The chart itself is only
published for releases.

## Uninstalling

What flux-retro set up keeps working without it: the image objects and the
markers in Git are plain Flux, and Flux goes on updating images. Decide which
you want.

**To remove the automation as well**, do that first, while flux-retro is still
running: choose **Untrack** on each workload, or delete the annotations in
Git. flux-retro then removes the markers from Git and deletes the image
objects it made. Wait for the dashboard to show the workloads as untracked.

**Then, or to keep the automation:**

```bash
helm uninstall flux-retro --namespace flux-retro
```

```bash
kubectl delete namespace flux-retro
```

A Secret you created yourself is not removed by `helm uninstall`; deleting the
namespace removes it.

**If you kept the automation**, read
[Leaving](without-flux-retro.md#leaving) next. The image objects are in the
cluster and nowhere else, and each `ImagePolicy` is deleted with its
workload, with nothing left to make it again. That page says how to put them
in Git.

## When something is wrong

Start with the **Setup** page, then the pod's log:

```bash
kubectl -n flux-retro logs deploy/flux-retro
```

A workload's own problems are shown on its row, and as Events on the
Deployment (`kubectl describe deploy <name>`).

| What you see | Why, and what to do |
| --- | --- |
| `helm install` fails with "oidc.issuerURL is required" | An installation without login must be asked for. Configure `oidc.*`, or set `insecureNoAuth=true` for a first look. |
| The pod is in `ImagePullBackOff` | The cluster cannot pull `ghcr.io/kingdonb/flux-retro:<version>`. Check that the node can reach `ghcr.io`, and that `image.tag`, if you set it, is a tag that exists. |
| With `insecureNoAuth`, the Service or Ingress gives a connection error | Intended. In that mode only `kubectl port-forward` reaches the UI. [LAN mode](#lan-mode) is the one served through the Service. |
| In LAN mode: "does not answer for the host name" | You opened it by a name, or an address, that is not one of the route's or ingress's host names or `lanMode.hosts`. Use the name, or add it. |
| In LAN mode: "served over plain HTTP only" | The request reached flux-retro over HTTPS. LAN mode refuses that on purpose; configure OIDC to serve it over HTTPS. |
| The provider reports a redirect URL mismatch | `oidc.redirectURL` must be exactly a redirect URL registered for the client, and must be the address people open, ending in `/auth/callback`. |
| The provider reports an invalid scope | It does not know one of `oidc.scopes`. Remove that one. |
| `helm install` fails with "oidc.redirectURL must start with https://" | Sign-in over plain HTTP is not offered. Serve flux-retro through an HTTPS listener or an ingress with TLS, or use [LAN mode](#lan-mode) on a network you trust. `insecureCookies` is no longer a setting. |
| The pod restarts, and its log says "certificate signed by unknown authority" | The issuer's certificate comes from a CA the pod does not know. See [A private certificate authority](#7-a-private-certificate-authority). |
| The pod restarts, and its log says "OIDC discovery failed" for another reason | The pod cannot reach the issuer under `oidc.issuerURL`. It must be the address browsers use, and it must resolve and answer inside the cluster too. |
| "Login failed: the email address is not verified at the issuer" | The user name is the `email` claim and the provider does not vouch for the address. Verify it there, or set `oidc.usernameClaim`, for Pocket ID to `preferred_username`. |
| After **Sign out**, Pocket ID asks to confirm, or shows its own page | The client has no logout callback URL, or not exactly `https://<your host>/`. See [In Pocket ID](#1-in-pocket-id-groups-and-the-client). |
| Pocket ID says "The redirect_uri … is not registered for this client" | The callback URL of the client is not exactly `oidc.redirectURL`. |
| Pocket ID says "You're not allowed to access this service" | The person is in none of the groups the client allows. Allow one of their groups under **Who can sign in** on the client. |
| After an upgrade to 0.3.0 the UI does not answer, and the log says it may not list `statefulsets`, `daemonsets` or `cronjobs` | The image is newer than the chart's ClusterRole. Upgrade with the chart of the same version, and do not set `image.tag` alone. |
| Signed in, but no workloads | Your user may not `list` Deployments anywhere (or StatefulSets, DaemonSets, CronJobs: each kind is asked about by itself). Ask Kubernetes the same question flux-retro asks, with the user name and groups from your login, including any prefix: `kubectl auth can-i list deployments -n <namespace> --as <user> --as-group <group>`. See [Give people access](#give-people-access). |
| Signed in, but with no groups | The token has no `groups` claim. Ask for the scope your provider needs for it, set `oidc.groupsClaim`, or bind roles to users instead. |
| Everyone is signed out when the pod restarts | There is no fixed session key. Set `session.key`, or add `session-key` to your Secret. |
| The `HTTPRoute` exists but the name does not answer | The Gateway did not accept it. `kubectl describe httproute flux-retro` says why; most often the listener's `allowedRoutes` does not include flux-retro's namespace, or `sectionName` names a listener that does not exist. |
| Setup stays on the Git step and says no workload can be changed | Nothing it sees is applied by Flux from a Git branch, directly or through a HelmRelease. See [what it can manage](#what-flux-retro-can-manage). |
| Deploy only shows a banner about setup | The image controllers are missing, so nothing is managed yet. See [Add Flux's image controllers](#add-fluxs-image-controllers). |
| A workload says it is not applied by a Flux Kustomization | It was created by hand or by another tool, so there is no Git file to edit. |
| A workload shows `ValuesImageNotFound` | The tag comes from the chart's default or from `valuesFrom`. Write the image's `repository` and the running `tag` into `spec.values` of the HelmRelease. |
| A workload says its GitRepository tracks something that is not a branch | Its `spec.ref` resolves to a tag, a semver range, a commit, or a name outside `refs/heads/`. There is no branch to commit to. |
| Automating an image tag is refused with `ChartAutomated` | The HelmRelease's chart is automated or follows a range, and a release is upgraded one way. Stop automating the chart first if the image tag is the one you want. |
| A workload says it is rendered by a Helm release that is not a HelmRelease | It was installed with `helm install`. There is no object in Git whose line could change. |
| A Flux version is shown as needing a newer operator | The Flux Operator that runs does not install that version. Upgrade the operator's chart first. |
| Setup says the repository cannot be pushed to | "Read-only key": the key or token may not write. "No credentials": the `GitRepository` Flux deploys from has no Secret, and none beside it has one for that repository and branch. See [Git write access](#give-fluxs-git-credentials-write-access). |
| A change is refused with `PushRefused`, or Setup says "last commit refused" | The credentials are fine and a rule on the branch turned the commit down, usually one that requires pull requests. See [A branch that refuses commits](#a-branch-that-refuses-commits). |
| Setup shows one repository twice, with different verdicts | Two `GitRepository` objects follow it with different Secrets. Each entry says which one, and which Secret. |
| An SSH repository fails with a message about `known_hosts` | The Secret needs a `known_hosts` entry for the Git host. `flux create secret git` writes one. |
| Git fails for a `GitRepository` outside `flux-system`, or Setup says "secret not readable" | Its Secret is not in `gitSecrets`, and its namespace is not in `gitSecretNamespaces`, so flux-retro may not read it. Setup shows the value to add for either. Naming the Secret lets flux-retro read that one; listing the namespace lets it read any Secret there whose name it knows. |
| A workload shows `UnsupportedPatch` | A kustomize overlay changes the workload, or the values of its HelmRelease, in a way flux-retro does not follow: a JSON patch, a patch addressed by a label selector, a tag set by an inline patch, or an image inside a list that a patch also sets. The message says which. Set the tag in the HelmRelease itself or in a strategic-merge patch file. |
| A HelmRelease's row says the release failed | helm-controller could not install or upgrade it; the message is its own. What runs may be what ran before. flux-retro does not wait for a failed release: a tag can still be set and the row automated, and helm-controller tries again when the values change. |
| A chart's or FluxInstance's row says it failed | source-controller could not fetch the chart, or the Flux Operator does not install that version; the message is its own. flux-retro does not wait for it: a tag can still be set and the row automated, and a new version in Git repairs it. |
| A second workload of a HelmRelease is "updated with" another one (`SharedLine`) | Both run the same image, and the values hold one line for it. One policy and one marker serve both, and one commit upgrades both. Nothing is wrong. |
| A workload shows `ImageMismatch` | The image in the cluster is not the image in Git, so someone changed it by hand or Flux has not caught up. flux-retro waits rather than guess. |
| An `ImageUpdateAutomation` is not ready, with a message about cross-namespace references | Flux runs with `--no-cross-namespace-refs`. flux-retro's automation refers to the `GitRepository` from the workload's namespace, which that setting forbids. |
| A change stays pending | Flux has not applied the commit yet. A Kustomization applies a commit as soon as its `GitRepository` has fetched it, and flux-retro asks for that fetch after each commit, so this is normally seconds. If it lasts, the source cannot fetch or the Kustomization cannot apply: `flux get sources git` and `flux get kustomizations` say which. |
