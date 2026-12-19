# flux-retro

> **Vibe coded. A theatrical prop. Training wheels.** flux-retro is not
> offered as a product to depend on. You may use it, and you will get
> best-effort help. Do not plan around it being maintained.

Image update automation already ships inside Flux. It is three objects
(`ImageRepository`, `ImagePolicy`, `ImageUpdateAutomation`), a marker on one
line of YAML, and a deploy key that may write. That is like riding a bike,
and flux-retro is the training wheels: its dashboard lets you see that the
automation is useful before you know how it works. No dashboard at all is
better. This project exists to get you to open the box you already have and
read [Flux's documentation](https://fluxcd.io/flux/), where there is a good
deal more than image automation.
**[Doing it without flux-retro](docs/without-flux-retro.md)** shows the
objects and the line, and how to remove flux-retro and keep the automation.

**Flux v1-style image automation for Flux v2.** Annotate a Deployment,
StatefulSet, DaemonSet or CronJob, or tick a checkbox in a web UI, and the
things Flux v2 makes you write by hand are
produced for you: the `ImageRepository`, the `ImagePolicy`, the
`ImageUpdateAutomation`, and the `# {"$imagepolicy": ...}` setter marker in
Git.

In Flux v1 this was one annotation:

```yaml
metadata:
  annotations:
    fluxcd.io/automated: "true"
    fluxcd.io/tag.app: semver:~1.2
```

and in Weave Cloud it was one checkbox. flux-retro brings both back:

```yaml
metadata:
  annotations:
    image-automation.fluxcd.io/automated: "true"
    image-automation.fluxcd.io/policy: semver:~1.2
```

![The flux-retro dashboard](docs/images/dashboard.jpg)

## How it works

flux-retro is one Go binary: a controller plus an embedded web UI. It does not
scan registries and it does not bump tags. It configures Flux's own image
controllers to do that, and it writes to Git so that Flux and it never fight
over the cluster.

```
 you ── annotate in Git ──┐                    ┌─▶ ImageRepository ─┐
                          ▼                    │   ImagePolicy      │ image-reflector
 you ── tick a checkbox ─▶ flux-retro ─────────┤   ImageUpdate-     │ scans the registry
        (UI, OIDC login)    │                  │   Automation       ┘
                            │ commit + push    └─────────────────────┐
                            ▼                                        ▼
                        Git repository  ◀── tag bump at the marker ── image-automation
                            │
                            └──▶ Flux applies it to the cluster
```

1. It watches `apps/v1` Deployments, StatefulSets and DaemonSets and
   `batch/v1` CronJobs for the annotations below.
2. It follows the `kustomize.toolkit.fluxcd.io/name` and `/namespace` labels
   from the workload to its Flux `Kustomization`, and from there to the
   `GitRepository`: URL, branch, path and credentials.
3. For a tracked workload it creates an `ImageRepository` and an `ImagePolicy`
   per container, in the workload's namespace.
4. For an automated workload it also commits the setter marker onto the exact
   line that decides the image tag, then creates an `ImageUpdateAutomation`.
5. Removing the annotation removes all of it again, including the marker.

The same steps work wherever one line in Git decides a version:

| What | The line | Annotations go on |
| --- | --- | --- |
| A Deployment, StatefulSet, DaemonSet or CronJob kept as a manifest | `image:` | the object itself |
| One of those that a `HelmRelease` renders | the image's `tag:` in `spec.values` | the HelmRelease |
| A Helm chart from an `OCIRepository` | `spec.ref.tag` | the OCIRepository |
| Flux itself, under the [Flux Operator](https://fluxoperator.dev) | `spec.distribution.version` of the `FluxInstance` | the FluxInstance |

A line that already follows a range (`ref.semver: "2.x"` on an
`OCIRepository`, `version: "2.x"` in a `FluxInstance`) is automated too, by
Flux alone, with no commit and none of the objects above. It is one line to
write and the easy way in. flux-retro shows such a line as following its
range and leaves it be. The commits are for when Git should say what ran
when.

Flux is upgraded in two places: the Flux Operator's chart, and the Flux
version in the `FluxInstance`, which can go no further than the operator
that runs installs. Automating the Flux row sets up both in one commit and
holds the Flux version to what the operator has. Where one of the two is
not in Git, the row says so and shows what to add.

A `HelmRelease` has two of these lines, its chart's version and an image tag
in its values, and is upgraded by one of them. The chart is the one to
choose: a chart version brings the image it was released with, so one line
moves the whole release. The image tag is for a chart that cannot be
followed, or an image released more often than its chart. Once the chart is
automated or follows a range, flux-retro does not turn image tag automation
on for that release, and automating the chart ends it in the same commit.

A tag in the release's values outranks the chart's own image, so choosing
the chart also offers, ticked, to take that tag out of the values in the
same commit. The image then comes with the chart, and its own policy and
scanning end with the tag. flux-retro does not read charts, so the review
says the image will come from the chart and cannot say which version.

Every change a person asks for in the UI is a Git commit, authored by that
person, never a patch to the cluster. That is the difference between this and a
dashboard that edits live objects, which Flux would revert on its next sync.

## Try it without a cluster

```bash
make demo
```

Then open <http://127.0.0.1:9080>. The demo runs the real web server, the real
controller and the real Git writer against an in-memory API server and a Git
repository in a temporary directory, with small stand-ins for the Flux
controllers. Click around; `git log` in the repository path it prints shows what
each click committed.

To walk through the setup guide instead, start it on a cluster that has no
Flux yet and let it move on every 30 seconds, as if someone were following
along:

```bash
go run ./hack/demo --setup no-flux --setup-advance 30s
```

## Install

flux-retro needs Flux v2 with the image controllers and a `GitRepository`
whose credentials can push. You do not have to get that right first: install
flux-retro on whatever Flux you have, open it, and the **Setup** page says what
is missing and how to fix it for your kind of installation (see
[Setup guide](#the-setup-guide)).

**[The installation guide](docs/install.md)** covers everything: a first look
without login, preparing Flux, single sign-on, who gets access, every setting,
upgrading, uninstalling and what to do when something is wrong. In short:

```bash
helm install flux-retro oci://ghcr.io/kingdonb/flux-retro/chart \
  --namespace flux-retro --create-namespace \
  --set oidc.issuerURL=https://dex.example.com \
  --set oidc.clientID=flux-retro \
  --set oidc.clientSecret="$CLIENT_SECRET" \
  --set oidc.redirectURL=https://flux-retro.example.com/auth/callback \
  --set ingress.enabled=true \
  --set 'ingress.hosts[0].host=flux-retro.example.com' \
  --set 'ingress.tls[0].secretName=flux-retro-tls' \
  --set 'ingress.tls[0].hosts[0]=flux-retro.example.com'
```

Sign-in is offered over HTTPS only, so the Ingress needs a certificate: here
the Secret `flux-retro-tls`, from cert-manager or made by hand.

With the Gateway API, set `httpRoute` instead of `ingress`: the chart attaches
an `HTTPRoute` to a Gateway you already have.

The chart is published to `oci://ghcr.io/kingdonb/flux-retro/chart`, and the
image to `ghcr.io/kingdonb/flux-retro` for `linux/amd64` and `linux/arm64`:

| Built from | Image tag | Chart version | Example |
| --- | --- | --- | --- |
| a Git tag `vX.Y.Z` | `X.Y.Z` | `X.Y.Z` | `0.3.0` |
| every commit on `main` (the canary) | `main-<sha8>-<unix time>` | none | `main-1a2b3c4d-1797132276` |

A chart installs the image of the same version. To run a canary,
set `image.tag` to one of the `main-…` tags. Tags are never moved; there is no
`latest`. [docs/releasing.md](docs/releasing.md) says how a release is made,
and [Releases](https://github.com/kingdonb/flux-retro/releases) what is in
each one from 0.2.0 on.

The canary tags follow Flux's
[sortable image tags](https://fluxcd.io/flux/guides/sortable-image-tags/)
convention, so Flux can keep flux-retro itself on the newest build
([running `main` on a cluster](docs/releasing.md#running-main-on-a-cluster)
says how to keep the chart, and how long it takes). With flux-retro's own
annotations on the object that names its image (its HelmRelease when it is
installed with the chart), that is:

```yaml
metadata:
  annotations:
    image-automation.fluxcd.io/automated: "true"
    image-automation.fluxcd.io/policy: numerical:asc
    image-automation.fluxcd.io/filter: '^main-[a-f0-9]+-(?P<ts>[0-9]+)'
    image-automation.fluxcd.io/extract: '$ts'
```

For releases, `semver:0.x` follows every release before 1.0.0, and
`semver:0.x-0` takes the candidates (`-rc.N`) as well. `semver:*` would also
follow 1.0.0 when it comes. A caret range is narrower than it looks below
1.0.0: `^0.3.0` stops before 0.4.0, and `^0.0.1` matches 0.0.1 alone.

To look at it without setting up OIDC, `--set insecureNoAuth=true` disables
login. The listener is then bound to loopback inside the pod, so the only way
in is `kubectl port-forward`:

```bash
kubectl -n flux-retro port-forward deploy/flux-retro 9080:9080
```

## The annotation contract

`P` is `image-automation.fluxcd.io` unless you change `annotationPrefix`.

| Annotation | Meaning |
| --- | --- |
| `P/automated: "true"` | Scan the image **and** let Flux push new tags to Git. |
| `P/automated: "false"` | Scan the image and show what is available. Change nothing. |
| `P/policy: <expr>` | Which tag is "latest". Default `semver:*`. |
| `P/policy.<container>` | The same, for one container. |
| `P/containers: a,b` | Only these containers. Default: every regular container. |
| `P/filter`, `P/extract` | A tag filter and extraction pattern, as in `ImagePolicy.spec.filterTags`. |
| `P/locked: "true"` | Hold the workload where it is: automation is suspended and the UI will not change its tags. |
| `P/locked_user`, `P/locked_msg` | Who locked it and why. Written by the UI, shown to everyone. |

Policy expressions: `semver:^1.2.0`, `semver:*`, `glob:main-*`,
`regexp:^v\d+$`, `numerical:asc`, `alphabetical:desc`.

With `legacyAnnotations: true`, the Flux v1 annotations `fluxcd.io/automated`
and `fluxcd.io/tag.<container>` are read as well.

A value flux-retro does not understand is reported as an error on that
workload. It is never treated as "untracked", so a typo cannot tear automation
down.

## The dashboard

Three views: **Deploy**, **History** and **Setup**.

**Deploy** is one table of every Deployment, StatefulSet, DaemonSet and
CronJob you may see, one row per container, with a row for each HelmRelease and one for Flux: image, current
tag, the latest tag its policy selects, the policy, whether it is locked,
whether it is automated, and an **Update** button when there is something
newer. A HelmRelease's row holds its chart and the images it renders. The tiles above it count workloads, automated,
locked, updates available, problems and untracked, and filter the table when
clicked.

- **Update** releases the policy's latest tag for one container. **Update
  all…** releases every available update, or the ones you ticked, in one
  commit per repository.
- **Track all…** starts scanning for every workload nobody tracks, or the
  ones you ticked, in one commit per repository. A HelmRelease is tracked
  by its chart where it has one. Nothing is automated by it.
- A row whose GitRepository cannot be pushed to says so, with the way to
  Setup, and offers nothing that would fail.
- Click a row for the workload's detail: **Automate** / **Stop automating**,
  **Lock** / **Unlock** (with a reason), **Policy…**, **Track only** /
  **Untrack**, the tags Flux knows about with a **Release** button each, a box
  for any other tag, and the workload's own history.
- A HelmRelease has one **Automate**, which asks which way: its chart's
  version, recommended and chosen already, or the image tag in its values.
  The detail shows the way in use and offers the move to the chart. Either
  place offers to take a tag that pins the image out of the values.
- Every change is shown before it is made. The dialog names the repository,
  branch and author, then shows the dry run: the exact lines the commit will
  add and remove. Nothing is pushed until you confirm that.
- A change on its way says which step it is waiting for, and for how long:
  Flux fetching the commit, applying it, scanning, its automation committing
  the version, the version running. The workload's detail keeps the last
  change with the time each step took, down to each Kustomization the
  commit waited for. [How long a change takes](docs/install.md#how-long-a-change-takes)
  says what decides each.
- A control that cannot work is disabled and says why: the workload is not
  applied by a Flux Kustomization, its image is not named in the
  HelmRelease's values, it comes with a chart that is automated, it already
  follows a range, it is locked, or you may not patch it.

**History** is the Git log, read back: who released, automated, locked or
untracked what, which tags changed, and whether Flux has applied the commit
yet. Flux's own automated releases are listed too.

### The setup guide

![The setup guide](docs/images/setup.jpg)

flux-retro starts even when the cluster is not ready for it, and **Setup**
walks through what is missing. It checks four things and waits on the first one
that is not true, refreshing by itself:

1. **Flux is installed.**
2. **Flux's image controllers are installed.** They are optional components
   and often absent. The fix is tailored to how Flux got there: a
   `kubectl patch` of the `FluxInstance` for the Flux Operator, the
   `flux bootstrap` command with `--components-extra` for a bootstrapped
   cluster, or `flux install`.
3. **Flux's Git credentials can push.** Flux only needs to read, so the
   `GitRepository` it deploys from often has a read-only deploy key, or no
   credentials at all. The check asks the Git server without pushing
   anything, and says whose credentials it tried. When the key is
   read-only, the page shows the public key and where to register it with
   write access. When there are no credentials, flux-retro pushes with a
   `GitRepository` beside it that has some for the same repository and
   branch, the way image automation is usually set up, or shows the one to
   add.
4. **A workload is tracked.**

Until step 2 is done flux-retro runs in setup mode: the page and the API work,
its controller does not, and the process restarts by itself once the image
APIs appear. While anything is missing, Deploy carries a banner that names the
next step.

## Who may do what

Login is OpenID Connect (authorization code with PKCE). The session lives in an
encrypted, HTTP-only cookie. The one thing kept server-side is the list of
sessions that signed out, in memory, so a restart forgets it.

flux-retro has no permission model of its own. It asks Kubernetes: you see a
namespace's Deployments if you may `list deployments` there, and a
StatefulSet, DaemonSet or CronJob if you may `list` its own resource. You may
change a workload if you may `patch` the object the change is written to: the
workload itself, the HelmRelease that renders it, the chart's OCIRepository
or the FluxInstance. The OIDC claims become the
Kubernetes username and groups, using the same flag names as kube-apiserver
(`oidc.usernameClaim`, `oidc.groupsClaim`, and the prefixes), so the RBAC you
already have applies.

Commits made through the UI carry your name and email as the Git author; the
committer is always flux-retro's own identity.

On a network where everyone is trusted, such as a home lab, flux-retro can
run in [LAN mode](docs/install.md#lan-mode) instead: no sign-in, one shared
user. It must be asked for, answers only for its own host names, and refuses
HTTPS.

## What flux-retro may do

- Read Deployments, StatefulSets, DaemonSets, CronJobs, Kustomizations, GitRepositories, HelmReleases,
  OCIRepositories and `FluxInstance` objects cluster-wide, and list Events,
  where the Flux Operator says which Flux versions it installs.
- Manage `ImageRepository`, `ImagePolicy` and `ImageUpdateAutomation` objects.
- Read Secrets (`get` only) in the namespaces listed in `gitSecretNamespaces`
  (default `flux-system`), or only the Secrets named in `gitSecrets`: the
  Git credentials the `GitRepository` already uses. It has no cluster-wide Secret access and no Git credentials of its own.
- Create SubjectAccessReviews, to ask Kubernetes about the signed-in user.

It does not write Deployments, HelmReleases or any other workload: it reads them. The pod runs as non-root with a read-only root
filesystem; clones live in an `emptyDir`.

### A read-only instance

Installed with `readOnly: true`, flux-retro is a second view that cannot
change anything: no controller runs, every change is refused, no Secret is
read and no Git host is contacted. Its ClusterRole only reads, and it gets no
Role for Secrets, so there is little for someone who breaks into it to use.

```bash
helm install flux-retro-view oci://ghcr.io/kingdonb/flux-retro/chart \
  --namespace flux-retro-view --create-namespace \
  --set readOnly=true --set insecureNoAuth=true
kubectl -n flux-retro-view port-forward deploy/flux-retro-view 9080:9080
```

It works with OIDC as well. It does not show the controller's reasons, the
last commit, the push checks or the History: those come from the controller's
memory or are read with the Git credentials, and stay with the instance that
makes the changes. [The installation guide](docs/install.md#a-read-only-instance)
has the whole list.

## When it will not write

flux-retro edits one line of someone else's YAML, so it is strict about being
sure which line. It refuses, with a reason shown in the UI and as an Event,
when:

- the manifest cannot be found, or two documents claim the same workload;
- the image is set by something it will not edit: an inline or JSON patch, a
  digest pin, a `${substitution}`, or a `spec.images` override on the Flux
  Kustomization;
- the image in the cluster differs from the image in Git (`ImageMismatch`);
- Flux has not applied the latest commit yet (`WaitingForSync`); it waits.

It does follow kustomize overlays, strategic-merge patch files and
`images:` entries in `kustomization.yaml`, and puts the marker where the tag is
actually decided. Edits are line-level and re-parsed before commit: a change
that would alter anything but the intended scalar is abandoned.

## Limitations

The [roadmap](Roadmap.md) says which of these are planned, and for which
release: from `flux bootstrap` to the Flux Operator, and pushing to a review
branch, in 0.4.0.

- Deployments, StatefulSets, DaemonSets and CronJobs only. Jobs, bare Pods
  and kinds of other API groups (Argo Rollouts, Knative) are not rows.
- A workload that an operator made, one with a controller owner reference,
  is not declared in Git. It is a row that cannot be changed; change the
  operator's own resource.
- A CronJob's change reads as live once the CronJob holds the version. Its
  next run is the first to use it, and no run is waited for.
- For a Flagger-managed Deployment or DaemonSet, the change trail waits
  for the requested images on the serving primary. Helm or Kustomization
  readiness alone can be green while analysis is still running. The
  chart gives flux-retro read-only access to list Canary resources.
- A StatefulSet or DaemonSet that replaces pods only when they are deleted
  (`OnDelete`, or a partition above 0) is not waited for either: the change
  reads as live once the object holds the version.
- For a `HelmRelease`, the image must be named in its inline `spec.values`,
  with a repository and a tag. A tag from `valuesFrom` or from the chart's
  default is shown and not changed.
- Chart versions from an `OCIRepository` only. A `HelmRepository` or
  `HelmChart` version is not followed.
- HelmRelease values set by a kustomize overlay are edited in the patch
  file. A JSON6902 patch addressed by index, a patch from a remote base,
  and values that more than one patch could decide are refused.
- Two workloads of one release that run the same image share one place
  in the values: one policy and one marker update both.
- A release, chart or FluxInstance that has failed can be changed, and
  says that it failed.
- Flagger: a change reads as live when the HelmRelease has upgraded, which
  is before Flagger has promoted it. The `-primary` Deployment is a row of
  its own that cannot be changed: Flagger made it, and Git does not
  declare it.
- Renovate is not seen. Where a Renovate rule and Flux's automation follow
  the same line, Flux commits first and Renovate's pull request goes stale.
  Choose one for each line.
- The steps of a change follow one commit of Flux's automation. An update
  of another workload that lands in the same minute can be counted to the
  wrong row.
- Flux itself only under the Flux Operator, and only the distribution from
  `ghcr.io/fluxcd`. A bootstrapped Flux is not upgraded.
- Public images and charts, or ones the workload's own pull secret opens.
  No workload identity.
- `GitRepository` sources tracking a branch only, written as `ref.branch`
  or as `ref.name: refs/heads/…`. No pull requests: commits
  go straight to the tracked branch, which is how image automation gets an
  update out. A branch whose rules require pull requests refuses them, and
  flux-retro says so with the Git host's words and asks for the rule to be
  removed. Pushing to a review branch is on the [roadmap](Roadmap.md).
- It edits lines that exist. Where the Flux row suggests manifests to add,
  it shows them and does not commit them.
- Git over HTTPS (basic or bearer) and SSH. No commit signing, no GitHub App or
  cloud-provider authentication.
- Generated `ImageUpdateAutomation` objects reference the `GitRepository`
  across namespaces, which does not work if Flux runs with
  `--no-cross-namespace-refs`.
- The tag picker offers what Flux reports (the policy's latest and the ten
  most recent tags of the last scan), plus free text. It does not list a
  registry, so it cannot say how old a tag is or how many versions behind a
  workload is.
- One cluster. There is no promotion between environments.
- One replica. Status and pending changes are in memory; a restart recomputes
  them.
- The default annotation prefix lives under `fluxcd.io`, as the original brief
  asked, but this is not a Flux project. Set `annotationPrefix` to a domain you
  own if that matters to you.

## Development

This repository is spec-driven. [docs/spec](docs/spec/README.md) is the source
of truth: 241 numbered requirements, each cited by at least one test.

```bash
make check        # gofmt, vet, spec traceability, all tests
make demo         # the UI against a pretend cluster
make e2e          # real Flux in a throwaway kind cluster
make e2e-oidc     # sign-in through a real Pocket ID, over HTTPS, in another one
```

CI ([ci.yaml](.github/workflows/ci.yaml)) runs `make check` on every pull
request, then builds the image for both platforms and starts it, and packages
the chart and installs it from a registry, without publishing anything.
Merging to `main` does the same and publishes a canary image; pushing a tag
`vX.Y.Z` publishes a release: the image and the chart. [docs/releasing.md](docs/releasing.md) has
the details, including what is cached.

| Path | What |
| --- | --- |
| `cmd/manager` | The binary: flags, manager, web server |
| `internal/annotations` | The annotation contract |
| `internal/locate` | Finding the line that decides an image, through kustomize |
| `internal/yamledit` | Surgical YAML edits that keep comments and formatting |
| `internal/gitops` | Clones, commits, pushes; the write-back operations |
| `internal/flux` | Source discovery and the generated Flux objects |
| `internal/controller` | The reconciler and its safety guards |
| `internal/auth`, `internal/authz` | OIDC sessions; RBAC via SubjectAccessReview |
| `internal/web`, `web/ui` | HTTP API and the embedded page (no build step) |
| `charts/flux-retro` | Helm chart |
| `hack/demo`, `hack/e2e` | The demo harness and the end-to-end script |
| `hack/ci`, `.github/workflows` | The image tag convention, the chart publisher, and the workflow that uses them |

## Licence and governance

flux-retro is licensed under the [Apache License 2.0](LICENSE), as Flux is.
That is on purpose: the code could move to the `fluxcd` or
`fluxcd-community` organisation one day without being relicensed.

It is not a Flux project today. It has one maintainer, and help is best
effort. It loosely follows the Flux community's
[governance](https://github.com/fluxcd/community/blob/main/GOVERNANCE.md)
and its
[code of conduct](https://github.com/fluxcd/community/blob/main/CODE_OF_CONDUCT.md).

What is planned and what is known to be unfinished is in the
[issues](https://github.com/kingdonb/flux-retro/issues). Not all of them are
the maintainer's to close. The ones labelled
[good first issue](https://github.com/kingdonb/flux-retro/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22)
ask only that someone who runs flux-retro says what they saw.
