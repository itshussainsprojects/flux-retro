# Roadmap

What is planned, in the order it is planned. Nothing here is a promise of a
date. A release happens when its list is done **and** checked on a real
cluster; each section says what that check is.

| Release | Theme | State |
| --- | --- | --- |
| [0.0.1](#001) | First release: Deployments from plain manifests | Released |
| [0.0.2](#002) | Reachable on a home network: Gateway API, LAN mode | Released |
| [0.1.0](#010) | Automate HelmReleases | Released; [how it was checked](#before-it-is-released) |
| [0.1.1](#011) | Track all, and the rough edges 0.1.0 leaves | Released |
| [0.2.0](#020) | Sign-in with Pocket ID, over TLS; what this project is | Released; [notes](https://github.com/kingdonb/flux-retro/releases/tag/v0.2.0) |
| [0.3.0](#030) | StatefulSets, DaemonSets and CronJobs | Released; [notes](https://github.com/kingdonb/flux-retro/releases/tag/v0.3.0) |
| [0.3.1](#031) | Three bugs: a bootstrapped Flux, APIs installed later, failed charts | Released; [notes](https://github.com/kingdonb/flux-retro/releases/tag/v0.3.1) |
| [0.3.2](#032) | Operator-made workloads; a read-only instance | Released; [notes](https://github.com/kingdonb/flux-retro/releases/tag/v0.3.2) |
| [0.4.0](#040) | From `flux bootstrap` to the Flux Operator; push to a review branch | Planned |

The cluster these are checked on is a single-node k3s with Flux, Traefik as the
Gateway API implementation, and a cluster repository whose `main` branch took
changes only by pull request until the candidate `0.1.0-rc.7`. Several
items below exist because of that; the rule has since been taken off, so that
image automation can commit there.

## How a release is made

From 0.1.0 on, and since 0.3.1 as follows. [docs/releasing.md](docs/releasing.md)
has the steps.

- **`main` can always be released as a patch.** A bug fix merges when it is
  ready and goes out as the next patch of its series; it does not wait for a
  minor release. A feature or a breaking change is a pull request of its own
  and merges when its minor release is due.
- **A tag goes on a commit of `main` that `main` has already passed.** Not
  on a branch, and not in the seconds after a merge. CI refuses any other.
- **The end-to-end run is part of the release.** It runs on the tag, before
  anything is published, and costs a release about ten minutes. Pull
  requests do not pay it; their checks should be enough that nobody worries
  a release is at risk.
- **Every merge runs on the test cluster minutes later**, from `main`'s
  canary image, so a change is seen working before it is released.
- **A minor release is a candidate that passed.** Candidates are
  `X.Y.Z-rc.N`, tagged on `main` the way a release is, and installed on the
  cluster. The release is the candidate that passed with its version line
  changed, and nothing else. A patch may skip the candidate when its fixes
  have already run on the cluster from `main`.
- **What a candidate has to show is written down first**, under "Before it
  is released" in the release's section. It is of two kinds: seen on the
  cluster, where the Git host, the registry and the other tenants are real;
  and passed by the end-to-end run (`make e2e`), which installs from nothing
  into a cluster nobody has prepared.
- **A bug found in a candidate** is fixed on `main` and makes the next
  candidate.
- **A feature asked for while a release is being checked** goes into a later
  release, and gets its place in this file the same day. A release is done
  when its own list is.
- **A limit that is known and stays** is said in the
  [README](README.md#limitations) before the release, in words a person
  would search for.
- **A release has notes**, written by hand, as a GitHub Release on its
  tag. From 0.2.0 on; a candidate has none.

## 0.0.1

Released. Annotation-driven image automation for `apps/v1` Deployments that a
Flux Kustomization applies from plain manifests, a dashboard, OIDC sign-in, a
Helm chart. See the [README](README.md).

## 0.0.2

Released. The first release was installed and could only be reached through a
port-forward, with sign-in switched off. 0.0.2 makes it usable on a private
network, and fixes what the first real install and the first real use showed.

- **Gateway API route.** The chart can attach an `HTTPRoute` to a Gateway you
  already run: `httpRoute.enabled`, `parentRefs`, `hostnames`. Spec: DEP-12.
- **LAN mode.** No sign-in and one shared user with full access, for a
  network you trust and a route that is plain HTTP. It must be asked for
  (`lanMode.enabled`), answers only for its own host names, refuses requests
  that arrived over HTTPS, and cannot be combined with OIDC or
  `insecureNoAuth`. The UI shows a "LAN mode" badge. Spec: AUTH-10, DEP-13,
  UI-13. [Guide](docs/install.md#lan-mode).
- **The setup guide no longer dead-ends.** On a cluster where every workload
  comes from a HelmRelease, step 3 waited forever and step 4 said "Everything
  is in place". It now says how many Deployments it sees, why it can change
  none of them, and what to add. Spec: WEB-15.
- **Flux's own commits are fetched at once.** flux-retro asked Flux to fetch
  after its own commits, but not after the commit Flux's automation pushes,
  so a tag bump waited out the source's interval. It now asks then too. On
  the cluster an automated update went from 73 seconds to 12. Spec: CTL-15.
- **No dead controls in the workload table.** A row gets a checkbox only when
  it has an update to select, and the column goes when no row has one. A
  workload that can never be changed offers no update control; it says why
  under its name. "Set tag…" is a button. Spec: UI-4, UI-10.
- **Releasing guide** covers every release, and release candidates.

### How it was checked

On the cluster, with release candidates `0.0.2-rc.1` and `rc.2` pinned by
exact version, and a Podinfo Deployment applied by its own Flux Kustomization
from plain manifests:

- The route serves the UI at its host name through the Gateway. The bare
  address and other names are refused, by the Gateway and by LAN mode itself.
- Automating Podinfo from the dashboard: the `ImageRepository`, `ImagePolicy`
  and `ImageUpdateAutomation` appear, the marker and annotations are
  committed, and Flux raises the tag. Changing the policy, stopping
  automation and untracking work, and History shows each of them applied.

Not checked on the cluster before the release: locking and unlocking, and
releasing a chosen tag by hand. The changes to the workload table were looked
at in a browser against the demo server only. Who may do what is not
exercised at all in LAN mode, which has one user.

### What the test needed

flux-retro and the `ImageUpdateAutomation` it generates both push **straight
to the branch Flux deploys from**, with the `GitRepository`'s own credentials.
The cluster's `main` accepts only pull requests and its `GitRepository` is
read-only. So Podinfo got its own source: a second `GitRepository` with a
deploy key, tracking a branch the rule does not cover, and a Kustomization
that applies Podinfo from it and may act only in Podinfo's namespace. flux-retro
picks a repository by following a workload's Kustomization to its `sourceRef`,
so that Kustomization is what decides. Writing to a protected branch was
going to be part of 0.1.0. It is not: image automation commits to the
deployed branch, so the branch was opened instead, and pushing to a review
branch moved to [0.4.0](#040).

## 0.1.0

**Automate HelmReleases.** Today a Deployment that carries
`helm.toolkit.fluxcd.io/name` is shown and never changed (reason
`HelmManaged`, DSC-2), because its tag is decided in chart values, not in a
manifest. On a cluster built from HelmReleases that is every workload.

Two things in a HelmRelease move, and both are a tag on one line of YAML in
Git. The same pattern flux-retro uses for a Deployment applies to each: scan
with an `ImageRepository`, choose with an `ImagePolicy`, put a setter marker
on the line, and let image-automation-controller push.

### A. Image tags in HelmRelease values

```yaml
kind: HelmRelease
spec:
  values:
    image:
      repository: ghcr.io/stefanprodan/podinfo
      tag: 6.5.0 # {"$imagepolicy": "apps:podinfo:tag"}
```

- **Discovery.** Deployment → `helm.toolkit.fluxcd.io/name` and `/namespace`
  → the HelmRelease → its `kustomize.toolkit.fluxcd.io` labels → Kustomization
  → GitRepository. From the HelmRelease onward this is the chain that exists
  today (DSC-1, DSC-3 to DSC-7).
- **Which line.** In the HelmRelease's document in Git, find the place in
  `spec.values` that names the image the container is running: a mapping
  with `repository` (and `registry`, where a chart splits it) and `tag`, or a
  single `image: name:tag` string. The container's name plays no part.
  Exactly one place must match. None, or more than one, is a refusal with a
  reason, as for manifests today.
- **Annotations** go on the HelmRelease. It is the object in Git; the
  Deployment is rendered and anything written on it is lost at the next
  upgrade. The dashboard keeps showing the Deployment and reads the
  annotations of the HelmRelease that renders it.
- **Generated objects** stay the Deployment's: in its namespace, named after
  it, owned by it, with its pull credentials. (An earlier draft put them
  with the HelmRelease. A HelmRelease often lives in another namespace than
  what it renders, and the pull secret is only where the pods are.) The
  marker in the values names that policy.
- **In sync** means the Kustomization has applied the commit *and* the
  HelmRelease has finished the upgrade it caused.
- **Who may change it:** someone allowed to patch the Deployment *and* the
  HelmRelease, since the HelmRelease is what changes.
- **Refused in the first cut:** an image the values do not name. That covers
  a tag from `valuesFrom` (it is in a ConfigMap or Secret, not in this
  document), a chart's default, and values that hold only `tag:` with no
  `repository`: a tag alone does not say which image it is for. The refusal
  says how to hand the image over (write `repository` and the running `tag`
  into the values; inline values win over the rest). Also refused: a
  `postRenderers` entry that sets the image, a digest pin, and an overlay
  patch that sets anything under `spec.values`.

**Where A stands.** Written and tested on the branch `helm-releases`:
discovery through the HelmRelease, the values search, the marker and tag
edits, the controller, the API and its permission check, the ClusterRole.
Published as the candidate `0.1.0-rc.1` and run on the cluster against
Podinfo installed from its chart: the row is traced through the HelmRelease,
"Automate" wrote the annotations onto the HelmRelease and the marker onto the
`tag` line of its values, Flux raised the tag from 6.14.0 to the newest 6.x,
the release upgraded, and the row reports 7.0.0 as outside the policy. From
the click to the new pod took about a quarter of a minute.
Not done: the demo and the kind end-to-end run have no HelmRelease yet; the
README and the install guide still describe 0.0.2, where such workloads are
read-only; and three known rough edges:

1. Two Deployments of one release that run the same image share one values
   line. The first by name gets the marker and both are updated by it, but
   the second is reported as `ForeignMarker`, which reads as someone else's
   automation. It needs its own wording.
2. Overlay patches of values are refused outright. A repository that keeps
   a base HelmRelease and patches the tag per cluster cannot be automated
   yet; the site should move to the patch file, as it does for a Deployment.
3. A release whose upgrade failed and rolled back never reads as in sync, so
   flux-retro waits and will not write the tag that would fix it.

Since then the demo has HelmReleases, the README and the install guide
describe 0.1.0, and the end-to-end run has a HelmRelease (after rc.9). The
three rough edges are as they were, and are in [0.1.1](#011).

**Also in 0.1.0, in the dashboard.**

- *Automate on the row.* Every workload that can be automated has an
  "Automate" button in the table, like "Update". It used to be in the detail
  panel only.
- *A version the policy does not select.* With `semver:^6.0.0` and 7.0.0
  published, the row now says so. flux-retro asks no registry: it keeps a
  second `ImagePolicy` on the same `ImageRepository` with the range `*`, and
  Flux reports the newest version with the credentials it already has.
- *What will roll out.* The review of a change showed the lines of the
  commit and stopped there. For "Automate" those lines are an annotation and
  a marker; the version Flux then writes was not on the page. The review now
  says it first: the version running, the version that will run, and whether
  the commit brings it or Flux's automation does, without asking again. It
  comes from a policy the workload already has (its own, or the second one
  above), never from a registry; where no policy has an answer yet, it says
  Flux will choose and that the version is not known. A step back to an
  older version is marked. (After rc.1.)
- *Images that need credentials.* flux-retro sets up scanning for public
  images. It passes on the Deployment's first `imagePullSecret`, as it
  always has, and goes no further: no workload identity, no secret named by
  annotation. Where Flux is refused, the row says "Needs credentials", the
  notice says to write the `ImageRepository`, `ImagePolicy` and marker with
  Flux itself and links to Flux's guide, and "Automate" is disabled.

### B. Chart versions, where the chart comes from an OCIRepository

```yaml
kind: OCIRepository
spec:
  url: oci://ghcr.io/stefanprodan/charts/podinfo
  ref:
    tag: 6.5.0 # {"$imagepolicy": "flux-system:podinfo-chart:tag"}
```

- **Discovery.** HelmRelease `spec.chartRef` of kind `OCIRepository` → that
  OCIRepository (often in another namespace) → its own Kustomization and
  GitRepository.
- **Which line.** `spec.ref.tag`, an exact tag. An OCIRepository with
  `ref.semver` already follows a range by itself: shown as such, nothing to
  automate. `ref.digest` is a pin and is left alone.
- **Scanning.** A chart in a registry is an OCI artifact with tags like any
  image, so an `ImageRepository` on `spec.url` without the `oci://` lists its
  versions, using the OCIRepository's `secretRef`. Default policy `semver:*`.
- **Annotations** go on the OCIRepository: it is the object whose line
  changes, and one may feed several HelmReleases.
- **In the dashboard** the HelmRelease is the row,
  `namespace:helmrelease/name`, holding its chart and the images it renders.
  It is upgraded one way: by the chart's version, which is the recommended
  one, or by an image tag in its values. A chart that no HelmRelease on view
  installs is a row of its own, `namespace:chart/name`.

### C. Flux itself: the Flux Operator's release and the FluxInstance

Wanted before 0.2.0, and made in 0.1.0, except writing the suggested
manifests to Git. What was found,
on the test cluster and with the operator's own tools:

- **The Flux Operator's release is part B, exactly.** It is a HelmRelease
  whose chart is an `OCIRepository` pinned with `ref.tag`. The chart's
  versions are plain tags (`0.65.0`) of
  `ghcr.io/controlplaneio-fluxcd/charts/flux-operator`, and an
  `ImageRepository` with an `ImagePolicy` on that name resolved the newest
  one on the cluster. Nothing special is needed beyond B.
- **The FluxInstance has one line too**: `spec.distribution.version`. Flux's
  releases are tags (`v2.10.2`) of `ghcr.io/fluxcd/flux-manifests`, which
  the same pair of objects resolved. The line takes the tag as it is: the
  operator accepts `v2.10.2` as well as `2.10.2`, so a `:tag` marker fits.
- **The catch is the order.** An operator release installs only the Flux
  versions it ships. Asked for 2.10.2, operator 0.64.1 answers "no match
  found" and the FluxInstance stops reconciling; 0.65.0 installs it. A
  marker on the Flux version can therefore run ahead of the operator, so
  flux-retro must hold the Flux version back until the operator that
  carries it is running.
- **The simpler automation is a range, and Flux has it built in.**
  `version: "2.x"` on the FluxInstance and `ref.semver: "0.x"` on the chart's
  OCIRepository follow new releases with no `ImageRepository`, `ImagePolicy`
  or `ImageUpdateAutomation`, no commit and no deploy key, and in the right
  order by construction: the operator upgrades, then brings Flux to the
  newest version it ships. The price is that Git no longer says which
  version runs and nobody reviews a bump.
- **What flux-retro does with that: it recognises a range, and does not
  write one.** `ImageUpdateAutomation` stays the way flux-retro offers, for
  everything: it is the one that leaves Git saying what ran when. A range is
  another mode of automation, not a lesser one, so a line that already
  follows a range (`ref.semver` on an OCIRepository, a range in the
  FluxInstance's version, anywhere Flux takes one) is shown as automated by
  Flux itself, with the version running now (from the OCIRepository's
  artifact, or the FluxInstance's `lastAppliedRevision`), and flux-retro does
  not press "Automate" on it. The guide names the range as easy mode. It is
  a one-line change and needs no training wheels, so there is no button
  that makes it.
- **Flux is one thing to automate, not two.** Nobody should have to know
  that the operator's release and the FluxInstance must both move, and in
  which order. The dashboard shows a row, Flux, and automating it sets up
  both lines in one commit: the chart version of the operator's release and
  the Flux version, with the Flux version held until the operator that ships
  it runs. The operator's chart keeps its own row as well, as any chart has.
- **It depends on how Flux got there**, which flux-retro can tell:
  - *No Flux Operator* (no FluxInstance; `flux bootstrap` or plain
    manifests). Nothing of this part applies; the row says how Flux is
    installed and that flux-retro does not upgrade it.
  - *The operator's release and the FluxInstance are both applied from Git*
    (each carries the labels of a Flux Kustomization). Their lines are where
    Git has them. Automate in place; never suggest putting them elsewhere.
  - *The FluxInstance is in Git, the operator was installed by hand* (a Helm
    release with no HelmRelease, or bare manifests). Suggest a HelmRelease
    and its OCIRepository for the operator, in the path the FluxInstance is
    applied from, adopting the release that is there, and show the files.
  - *Neither is in Git.* Offer to track both: the same two objects and the
    FluxInstance as it is on the cluster, written to a path a Flux
    Kustomization applies.

  "In Git" means the object carries `kustomize.toolkit.fluxcd.io/name` and
  `/namespace`, the same test as for every other workload (DSC-1).
- **Discovery.** The controllers' Deployments carry
  `fluxcd.controlplane.io/name` and `/namespace`; the FluxInstance carries
  the Kustomization labels like anything else Flux applies. Today they are
  seven rows that say "not applied by a Flux Kustomization"; they become one
  row, Flux, with one version.
- **Trying it on the test cluster.** Both lines are on `main`, which took
  pull requests only when this was written and takes commits now, and
  Renovate already proposes the two together there, with a check in CI that
  the operator ships the Flux version asked for. So this is also the first
  real case of question 2 under "Decided, and not in 0.1.0".

**Where B and C stand.** Written and tested on the branch `helm-releases`,
and run in the demo (`make demo`), which now has two charts, a Flux Operator
release and a FluxInstance. Published as the candidate `0.1.0-rc.3` and run
on the cluster:

- The chart of the Podinfo fixture, all from the dashboard's API. "Track
  only" committed the annotation to the OCIRepository, and two minutes later
  Flux had scanned the chart's 79 versions and the row read 7.0.0, up to
  date. Setting it back to 6.17.0 was one commit, marked as a step back in
  the review, and the release was on the older chart ten seconds later.
  "Automate" put the marker on `ref.tag`; Flux's automation raised it to
  7.0.0 and the release upgraded, a little over two minutes after the
  click. The image of the same release stayed at 6.17.0 under its own
  policy, `semver:^6.0.0`: two things to follow, each with its own policy.
- The cluster's own Flux is one row, read as the paired case, with its
  seven controllers inside it and the operator's version beside it. It and
  the cluster's ten other charts are shown and cannot be changed. (The
  reason given here at the time, a branch that takes pull requests only,
  was not what stopped it: see "Found on the cluster with rc.5".) One of
  those charts already follows a range, and reads so.

What follows is what the candidate does.

- *Charts.* An OCIRepository that a HelmRelease installs from, or that is
  marked as a Helm chart, is a row. Track, automate, lock, set a version and
  the history work as for an image; the marker goes on `spec.ref.tag`.
- *Ranges.* A row whose line already follows a range reads "Flux follows
  2.x", counts as automated, and has no "Automate". flux-retro never writes
  a range and never writes over one.
- *Flux.* A FluxInstance is one row, with the controllers it installs listed
  inside it instead of being rows that nothing applies. Its version is held
  to what the running operator installs: the range of the policy is narrowed
  to that version, and widens when the operator is upgraded. The limit is
  read from what the operator has installed and from the event it writes
  when a newer Flux is out, never from a registry. A newer Flux is shown as
  out of reach, with the reason, and is not offered.
- *The pair.* Automating the Flux row automates the operator's chart in the
  same commit when both are in the same repository and branch, and the
  review says so. Where they are not, or one already follows a range, the
  row says what is missing.
- *How Flux got there.* Where there is a FluxInstance, the cases above are
  told apart, and the two that lack something in Git show the manifests to
  add. They are shown, not written: flux-retro does not create files in Git
  yet. A cluster with no FluxInstance has no Flux row: its controllers stay
  ordinary rows (see 0.4.0).

Not done:

1. Automating Flux itself on the cluster. Nothing stands in its way since
   the candidate `0.1.0-rc.7` pushes to that branch, and it has not been
   tried. The limit a running operator sets has been seen in the demo
   only.
2. Writing the suggested manifests to Git.
3. A Flux version written in Git without the `v` (`2.10.1`) gains one at the
   first automated commit, because the tags have it. The operator accepts
   both.
4. The limit is found only for the Flux distribution from `ghcr.io/fluxcd`.
   Another registry in the FluxInstance is shown and not automated.
5. flux-retro looks for the OCIRepository and FluxInstance APIs when it
   starts. An operator installed afterwards is seen at the next restart.

Found on the cluster with rc.3 and fixed after it:

- A chart's registry holds tags that are not versions (`sha256-…`, which
  name signatures and attestations), and they filled the list of versions
  to choose from. The policy ignored them, so automation was not affected.
  The scan now leaves them out, and so does the list.
- "Flux follows 69.x" did not fit its column and lost its last letter. The
  range is now on a line of its own and wraps, whatever its length.

Asked for after rc.4 and first in the candidate `0.1.0-rc.5`, written and
tested on the branch and walked through in the demo:

- *The HelmRelease is the row.* On the cluster, the Podinfo fixture showed
  as two rows, its chart and the Deployment the chart renders, each with its
  own "Automate", and nothing said they were one release. They are now one
  row, `podinfo:helmrelease/podinfo-chart`, with the chart on its first line
  and the image under it. The operator's Deployment is folded into its
  release the same way, and its line reads "With the chart".
- *One way to upgrade it.* The row has one "Automate", which asks which way:
  the chart version, marked as recommended and chosen already, or the image
  tag. Each says what it does and when it fits. Where the values of the
  release pin an image, the chart's way says that the pin outranks the chart
  until it is removed.
- *Not both.* Once the chart is automated or follows a range, the image tag
  is not offered and the server refuses it. Automating a chart ends the
  image tag automation of the releases installing it in the same commit,
  and the review says so. The controller still carries out whatever
  annotations Git holds: the fixture has both ways on, written before this,
  and will show as led by its chart with the image tag's automation there to
  stop.

Found on the cluster with rc.5 and fixed in the candidate `0.1.0-rc.6`:

- *Choosing the chart left the image where it was.* The fixture's values
  pin the image's tag, and a tag in the values outranks the chart's own, so
  the recommended way moved the chart and not the image, and said only that
  the line had to be taken out by hand. Choosing the chart now offers,
  ticked, to take the tag out in the same commit. The review lists the
  image as coming from the chart, with no version: flux-retro does not read
  charts. A chart that is automated already, with a tag still in the
  values, offers "Let the chart decide the image" in the detail.
- *The image kept a policy with nothing to follow.* Once every tag of a
  release is handed to its chart, the same commit removes flux-retro's
  annotations from the HelmRelease, so the image's policy and its scanning
  end too.
- *A branch written as a reference name was not read as a branch.* The
  cluster's own GitRepository has `ref.name: refs/heads/main`, which is
  what the Flux Operator's sync writes, and flux-retro accepted only
  `ref.branch`. Every row applied from it said "does not track a plain
  branch", and that, not branch protection, is why the cluster's own
  charts and its Flux could not be changed. The reference is now read the
  way Flux resolves it. Tags, ranges, commits and names outside
  `refs/heads/` are still refused, and the message says what is tracked.
  Seen on the cluster with rc.6: those rows offer their controls, and
  Setup says of that GitRepository that the Git host allows no anonymous
  write. It fetches over HTTPS with no credentials. What follows is about
  that.

Found on the cluster with rc.6 and fixed in the candidate `0.1.0-rc.7`:

- *Setup compared two GitRepositories and read as if it compared two
  branches.* It listed the cluster's repository twice, "read-only" on
  `main` and "can push" on the fixture's branch. A deploy key is good for
  a whole repository, so that looked wrong, and the wording was: the two
  entries are two GitRepository objects, one with no credentials at all
  and one with a deploy key. Each entry now says which GitRepository Flux
  deploys from, which one commits are pushed with, and the secret, and
  "no credentials" is its own verdict, apart from "read-only key".
- *The write access the cluster already had was not used.* A third
  GitRepository follows the same repository and branch with a key that may
  write; a hand-written ImageUpdateAutomation pushes with it. flux-retro
  only ever used the GitRepository a workload is applied from. When that
  one has no credentials it now pushes with one beside it, in the same
  namespace, for the same repository and branch, and builds its
  ImageUpdateAutomation on it. Nothing is borrowed across namespaces,
  branches or repositories.
- *A branch rule was invisible until a commit failed, and then it was a
  Git error like any other.* `main` required pull requests. The push check
  tests credentials and pushes nothing, so it cannot see such a rule. A
  commit the host refuses for the branch is now told apart: it is not
  retried, the answer carries the host's words and says that image
  automation commits to the deployed branch, so the rule has to go for that
  branch, and Setup remembers it until a commit gets through. Tested
  against a repository whose hook declines the branch; not seen against
  GitHub, where the rule was removed before this was built.

None of the three had run on the cluster when the candidate was made.

Found on the cluster with rc.7 and fixed in the candidate `0.1.0-rc.8`:

- *The GitRepository to push with was chosen, and its secret could not be
  read.* Everything applied from the deployed branch is now pushed with
  the GitRepository beside it that holds the key. That key is in
  `flux-system`, and the cluster's install lets flux-retro read Secrets in
  the fixture's namespace only, on purpose: `flux-system` holds other
  Secrets. Setup called it a repository that "could not be reached", and
  said it was not about permissions. A secret that cannot be read is now
  its own verdict, "secret not readable", the Git host is not asked, and
  the entry shows the value that lets flux-retro read it.
- *Read access to Secrets was all of a namespace or none of it.* The
  chart's new value `gitSecrets` names single Secrets as
  `<namespace>/<name>`; the Role in that namespace then carries their names
  and nothing else there can be read. `gitSecretNamespaces` is unchanged
  and still defaults to `flux-system`.

Checked on the cluster with rc.8, and what it led to:

- *Writing to the deployed branch works.* Three charts were automated or
  tracked from the dashboard, then Flux itself with its operator. One
  click on the Flux row upgraded the Flux Operator's chart and, once the
  new operator could install it, the Flux version, in 50 seconds and two
  commits of Flux's automation. Nothing was merged by hand.
- *How long each step takes was not shown anywhere.* A change said
  "waiting for Flux" until it was live. Read back from the cluster's events
  and the Git log, automating a chart took 41 seconds from the click to the
  upgraded release, and 31 of them were two passes through a chain of four
  Kustomizations that depend on one another, 5 seconds for each layer
  after the first. A workload now keeps the trail of its last change:
  every step with when it began and ended, and its parts, which are the
  commit's own three, each Kustomization on the way, and the objects that
  take the version up. The row says which step is waited for. The guide
  says what decides each step's length. In the candidate `0.1.0-rc.9`,
  and seen in the demo only when that was made.

Found by the end-to-end run after rc.9 and fixed in the candidate
`0.1.0-rc.10`:

- *A release's rollout was timed to its beginning.* The run got its
  HelmRelease, and the first trail it printed said three seconds in all for
  two commits, a Helm upgrade and a new pod. Two things were wrong. The
  HelmRelease's part ended at the time Helm records for a release, which is
  when the upgrade began; it now ends when the release turns Ready. And the
  Deployment's part could end on the rollout from before the change,
  because a Deployment nobody has touched yet still says it is rolled out;
  it is now looked at once it runs what was asked for and its release has
  upgraded. The same run then said 7.7 seconds for the image and 21.7 for
  the chart, most of it Helm waiting for the pod.

Asked for at this point and kept out of 0.1.0: [Track all](#011).

### Needed by both

- **Write access to the branch Flux deploys.** flux-retro's own commits and
  the generated `ImageUpdateAutomation` push to that branch: an update that
  waits for someone to merge it is not automated. So the branch has to take
  commits from the key that pushes, and where Flux reads without one, a
  GitRepository beside it supplies it (DSC-15). Pushing to a named branch
  for review was planned here and is now in [0.4.0](#040).
- **Permissions.** Read `HelmRelease`, `OCIRepository` and `FluxInstance`
  cluster-wide, and list Events (the operator's word on which Flux it
  installs). No new write access to the cluster.
- **Spec first.** New requirements in `docs/spec` for discovery, location and
  refusals, each cited by a test, before the code; the kind end-to-end run
  gains a HelmRelease and an OCIRepository.

### Decided, and not in 0.1.0

Four questions were open while this was designed. Each is answered by what
0.1.0 does, and none of them holds the release.

1. **Values that name the image in another shape, or by a tag alone.** Shown
   with the version that runs, and not changed. The API and the controller
   refuse with the way out: write `repository` and `tag` into the release's
   inline values. The dashboard's row does not say that yet. It reads "With
   the chart", as for values that set no tag at all, which is wrong for a
   tag written in a shape flux-retro does not read; telling the two apart
   on the row is in [0.1.1](#011). No annotation that names a path in the
   values: it is a second thing to keep right, and writing two lines of
   values is the smaller ask.
2. **A line something else already follows.** A marker that names someone
   else's policy is left alone (YML-3), and so is an image object of the
   same name that flux-retro did not make (FLX-8). The refusal of the
   change names the policy. A chart with `ref.semver` follows its range by itself and is
   shown as doing so. A Renovate rule cannot be seen from the cluster, so
   flux-retro says nothing about it: where both follow one line, Flux's
   automation commits first and Renovate's pull request goes stale. Choose
   one for each line. The README says so.
3. **Flagger.** The row is the release, and its version is that of the
   Deployment the release renders. The `-primary` Deployment Flagger makes is a row of its
   own that nothing in Git declares, and says so. A change reads as live
   when the release has upgraded, which is before Flagger has promoted it:
   flux-retro does not read `Canary` objects. Seen on the cluster, where one
   release is a canary target. A known limit.
4. **Charts from a `HelmRepository` or a `HelmChart`.** Not followed. An
   `ImageRepository` cannot scan an HTTP Helm repository, so there is
   nothing in Flux to choose the version with. Moved to "Not scheduled".

Three rough edges were written down under "Where A stands" after the first
candidate, and are still there: two Deployments of one release that share a
values line, values set by an overlay patch, and a release whose upgrade
failed and rolled back. The third is narrower than it was written: only
the controller waits for such a release, so its marker is neither added
nor taken away and "Automate" is refused, while a tag set by hand is
committed. They are limits of 0.1.0 and the work of [0.1.1](#011).

### Before it is released

The cluster has Podinfo installed a second time for this, as a HelmRelease
whose chart is an OCIRepository pinned to an old version and whose values
pin an old image tag, applied from a branch of its own. Everything else
there is the cluster's own and is applied from `main`.

**Shown by the candidates so far**, up to `0.1.0-rc.10`:

- The release is one row, with its chart and its image and the versions
  available for each.
- Automating the image puts a marker on the `tag` line of the values; Flux
  raises it and the HelmRelease upgrades.
- A workload applied from the cluster's own branch is changed with the write
  key the cluster already has, and Setup says which GitRepository and which
  Secret that is. The Secret is granted by name.
- Charts of the cluster's own were automated from the dashboard, then Flux
  with its operator, from the Flux row. Nothing was merged by hand.
- A chart of the cluster's own that follows a range is shown as following
  it, and left alone.
- A change shows its steps and how long each took: tracking and untracking
  on the fixture's branch, where the steps agree with the cluster's events
  to within about a second.

**Shown by `0.1.0-rc.10`, which became 0.1.0:**

1. *The move to the chart, in one commit.* On the fixture: the marker goes
   on `ref.tag`, the image tag's automation ends and the pinned tag leaves
   the values, together. Flux raises the chart, the release upgrades, and
   the image is the chart's. Seen: the fixture was put back to chart 6.5.0
   with the tag 6.5.1 pinned, its image was automated to 6.17.0 in 32
   seconds, and one commit then moved it to the chart, which Flux raised
   to 7.0.0 with the image following, in 49 seconds.
2. *A whole trail on the deployed branch.* A chart of the cluster's own is
   automated from `main`. The trail goes through the chain of
   Kustomizations, Flux's own commit and the release's upgrade, ends as
   live, and adds up to what the cluster's events say, to within a few
   seconds. Seen, with the owner's leave: a chart of the cluster's own went
   from 0.1.0 to 0.1.1 in 250 seconds, and the trail's end is within a
   second of the Kustomization's own event. 200 of them were the wait for
   Flux's automation to run: the chart was tracked before, so its policy
   did not change and nothing woke the automation before its interval of
   five minutes. The two passes through the four Kustomizations took 15
   and 31 seconds, the second with the upgrade inside it.
3. *A commit the Git host refuses for the branch.* A rule on the fixture's
   branch for a minute. For a change made from the dashboard, flux-retro
   says the commit was refused, in the host's words, does not retry, and
   Setup remembers it until a commit gets through. Seen against GitHub:
   "GH013: Repository rule violations found … Changes must be made through
   a pull request" came back as a refused commit, Setup said so for that
   GitRepository, and cleared when the rule was gone and a commit got
   through. GitHub's words arrive with a stray control character in front,
   which is passed on as it is.
4. *From nothing.* `make e2e` passes on the candidate's commit, and covers
   a HelmRelease whose chart comes from an OCIRepository in another
   namespace: the Deployment's row names its release and chart and the
   chart's row names the release, automating the image, the move to the
   chart in one commit, and for each a trail that ends as live with every
   part ended. That the two are drawn as one row is a test of the
   dashboard's own (UI-21). Until rc.9 the run covered a Deployment from a
   plain manifest only. Seen: it passed on the commit the candidate was
   made from.

**Then, with nothing changed but the version:** the pull request is
described as what it became, and merged; the chart is `0.1.0`; the tag is
made on `main`; the cluster's pin moves to it and Setup is ready there.

**Known when it is released**, and in the README: the answers above; the
three rough edges; a row whose key cannot push offers its buttons and fails
at the commit, or as soon as the review opens where the secret cannot be
read; a marker commit the controller makes, for an annotation pushed by
hand, is tried again every half minute where the branch refuses it; a
trail follows one commit of Flux's automation, so an update
of another workload that lands in the same minute can be counted to the
wrong row.

## 0.1.1

**Track all.** A cluster seen for the first time is a page of workloads
nobody tracks, and tracking is one row, one dialog, one commit at a time.
On the cluster 0.1.0 was checked on that was 22 rows. It was asked for while
0.1.0 was being checked and kept out of it on purpose: 0.1.0 is done when
its own list is.

- A row that can be tracked gets a checkbox, as a row with an update has
  today. The button in the toolbar follows what is selected: "Track
  all…", "Track selected…", beside "Update all…".
- A HelmRelease row is tracked by its chart, the way its Automate button
  recommends, where the chart comes from an OCIRepository.
- One commit for each repository and branch, shown in full before it is
  made, as "Update all" does.
- Tracking only scans: nothing is released by it. That is why it comes
  before any "Automate all", which would let Flux change every workload on
  the page with one click, and is not planned.

**What 0.1.0 leaves.** Small, and each one met on the cluster or written
down while 0.1.0 was checked.

- *Buttons that know the key cannot push.* Setup already knows which
  GitRepository has a read-only key, no key, or a secret that cannot be
  read. A row applied from it still offers "Automate" and "Update" and
  fails at the commit, or for a secret that cannot be read as soon as the
  review is opened. The row is disabled with Setup's verdict as the
  reason, and "Track all" leaves such rows out and says how many.
- *A release whose upgrade failed.* It never reads as in sync, so the
  controller waits: it neither adds nor removes the marker, and "Automate"
  is refused because the pods that were rolled back to and the values
  disagree. A failed release is told apart from one still upgrading, a
  change is allowed, and the row and the review say that it failed.
- *Values in a shape flux-retro does not read.* The row says "With the
  chart", which is wrong. It says that the values name the image in a way
  it cannot edit, with the way out.
- *A refused commit that the controller makes.* An annotation pushed to
  Git by hand makes the controller commit the marker. Where the branch
  refuses that, it is tried again every half minute as if the host were
  down. It is treated as the refusal it is, and Setup is told.
- *The automation is not woken.* Automating something that was tracked
  before waits for the ImageUpdateAutomation's next run, up to its whole
  interval, because the policy did not change. flux-retro asks for a run
  when the marker has been applied, as it asks the GitRepository for a
  fetch after its own commit.
- *A control character in the Git host's words.* A refusal from GitHub is
  shown with a NUL in front of "error:". It is taken out.
- *Events with the same reason.* An event whose message changed and whose
  reason did not is folded into the first one, so the newest message is
  not in `kubectl get events`. Each message is recorded.
- *Two Deployments of one release on one values line.* The second reads as
  someone else's automation. It gets its own wording: updated with the
  first.
- *Values set by an overlay patch.* Refused today. The marker goes into the
  patch file, as it does for a Deployment.
- *The end-to-end run on every release tag.* It is run by hand for 0.1.0.
  The release workflow runs it before it publishes, so that a candidate
  cannot be made from a commit that does not install.

**Where it stands.** All of it is written, each piece built by itself and
read again by someone who did not write it, then merged and read once more
where the pieces meet. That last reading found two places where one piece
undid another: "Track all" offered a release whose values name the image
in a shape that is not read, and the refusal for such values looked at the
HelmRelease's own document and not at what its patches make of it. Both
are fixed. The end-to-end run passes on the merged branch.

**Before it is released:** the end-to-end run passes in the workflow that
publishes the candidate. On the cluster: "Track all" plans one commit for
each repository for everything untracked there, and makes that commit for
the fixture's rows; automating something tracked before no longer waits
for the automation's interval. The cluster has no GitRepository with a key
that cannot push, so a row disabled for its key stands on the tests and
the demo, and the release says so. Tracking the cluster's own workloads
for good is its owner's to do.

**What 0.1.1-rc.1 showed.** The end-to-end job ran in the release workflow
for the first time and passed before the image and the chart were
published. On the cluster, the dashboard's "Track all" offered six rows
and left one out, a Deployment that Flagger makes and no Kustomization
applies, saying so. Its dry run planned two commits: five charts on `main`
and Podinfo on the fixture's branch, each with an empty rollout. Run for
the fixture's row alone, the commit went in and the row was tracked, its
scan and select done, 5.7 s after the request. Automating that row then
took 23.2 s in all: the automation wrote 2 s after the marker was applied,
ten seconds into its five-minute interval. At 0.1.0 the same wait was 200
s. Not seen on the cluster, and resting on the tests: a row disabled for
a key that cannot push (the cluster has none) and the refusal text with
its control character taken out (that needs a branch rule, which was put
up once for 0.1.0 and taken down). 0.1.1 is that candidate with only its
version changed.

## 0.2.0

**Sign-in with Pocket ID.** LAN mode is a stopgap: everyone who can reach the
host name is the same user. 0.2.0 replaces it, on the test cluster, with the
OIDC sign-in flux-retro already has, against a Pocket ID issuer.

- **TLS comes with it.** Sign-in over plain HTTP is not offered: the session
  cookie and the callback need HTTPS. So this release is also an HTTPS
  listener on the Gateway and a certificate for the host name. LAN mode
  refuses HTTPS, so the two cannot overlap: the route moves to HTTPS and the
  install moves from `lanMode` to `oidc` in one step.
- **Pocket ID differences** to check against a real issuer and fix where they
  bite. Until 0.2.0 flux-retro had been run only against a pretend issuer in tests. Known
  so far: the claims that carry the user name and groups are not the ones the
  defaults assume, and Pocket ID refuses a plain-HTTP callback unless it is
  told to allow one. The install guide gains a Pocket ID section with the
  values that work.
- **Who may do what** stays as it is: Kubernetes decides, by impersonated
  SubjectAccessReview. The guide shows the RoleBindings for a Pocket ID group.
- **Before it is released**, two checks, as for 0.1.0.
  *From nothing:* a second end-to-end run (`make e2e-oidc`) installs a real
  Pocket ID and a Gateway with a certificate into its own cluster. Two
  users in different groups sign in through the authorization-code flow
  and see different namespaces; a write without permission is refused; the
  cookie is for HTTPS only; signing out ends the session; plain HTTP does
  not serve the app. Pocket ID signs people in with passkeys, which a
  script has none of, so the run uses the one-time sign-in codes Pocket ID
  issues through its API.
  *On the cluster:* the cluster has no certificate and no HTTPS listener
  when this is written, and its Pocket ID is its owner's. The owner
  creates the application there and signs in with a passkey; the route
  moves to an HTTPS listener and the install from `lanMode` to `oidc` in
  one pull request. A second person in another group is the owner's to
  arrange; where there is none, the two-group check stands on the
  end-to-end run and the release says so.

**Say what this project is, and show the way out of it.** With sign-in and TLS
flux-retro becomes something a person could put in front of a team, so 0.2.0,
and not a release before it, is where the project states its purpose plainly.

- **A prominent label**, at the top of the README and in the dashboard:
  flux-retro is vibe coded, a theatrical prop, training wheels. It is not
  offered as a product to depend on. People may use it and will get
  best-effort help; nobody should plan around it being maintained.
- **The point it makes.** Image update automation already ships inside Flux.
  It is three objects (`ImageRepository`, `ImagePolicy`,
  `ImageUpdateAutomation`), a marker on one line of YAML, and a deploy key
  that may write. That is like riding a bike. The dashboard lets someone see
  that it is useful before they know how it works; no dashboard at all is
  better, and the project exists to get people to open the box they already
  have and read Flux's documentation, where there is a good deal more than
  image automation.
- **A thin guide: doing it without flux-retro.** For readers who will not
  install this on their cluster. For each thing the dashboard does (track,
  automate, lock, release a tag) it shows the objects and the line flux-retro
  would have written, short enough to copy, and links to the Flux image
  update guide for everything else. It does not restate those docs.
- **Leaving.** The guide ends with how to remove flux-retro and keep the
  automation: the objects and markers it made are plain Flux and go on
  working without it.

**Where it stands.** Written, each part by itself, and merged onto 0.1.1.
Reading it where the parts meet found two old faults that sign-in makes
matter: a return address with a tab in it led a browser to another host
after sign-in, and a name or an address a person typed at the issuer went
into commits as it came, line breaks and all. Both are mended (AUTH-6,
AUTH-15); an address the issuer has not verified no longer signs commits.
The chart can also give the pod host aliases (DEP-16), for an issuer whose
name resolves inside a cluster to an address it cannot reach. `make
e2e-oidc` passes against Pocket ID 3.0.0, and so does `make e2e`.

**The check on the cluster.** The test cluster now serves flux-retro over
HTTPS only, on a Gateway listener its router does not forward, with a
Let's Encrypt certificate; plain HTTP has no route to it. The owner made
the Pocket ID application and signed in with a passkey, from the address
browsers use, the pod reaching Pocket ID under the same name through the
chart's host aliases. The first sign-in showed nothing, and nothing said
why: Pocket ID sent the group as `flux_retro_admins`, the Name it had
filled in from the friendly name, and the binding named
`flux-retro-admins`. With the binding mended the owner saw every row. So
0.2.0 also says whom Kubernetes was asked about where a person may see
nothing (UI-33), logs each sign-in with the user name and groups (AUTH-16),
and the guide gives Pocket ID's rule for the Name.

There is one person on that cluster. That two people in different groups
see different namespaces, that a write without permission is refused, and
that signing out ends both sessions rest on `make e2e-oidc`, which signs
two people in through Pocket ID 3.0.0; signing out was not tried on the
cluster.

**What the candidates showed.** On the cluster, in LAN mode, an open page
refused every change once flux-retro's own chart was automated and the
release moved under it: the CSRF token lives in the process. In
`0.2.0-rc.2` a change refused for its token takes the current one and is
sent once more (UI-32). The check on the cluster above was made before
`0.2.0-rc.3`, and what it found is in that candidate; `make e2e-oidc` also
checks the sign-in log line through a real Pocket ID. 0.2.0 is that
candidate with only its version changed, and one sentence of this file.

## 0.3.0

**StatefulSets, DaemonSets and CronJobs.** Up to 0.2.0 flux-retro handled
`apps/v1` Deployments only, from a plain manifest or rendered by a
HelmRelease. A cluster's databases, its node agents and its scheduled jobs
are the other three kinds, and they were shown nowhere. The image is on the
same kind of line in each, and Flux's automation does not care which kind
the line belongs to, so 0.3.0 makes them rows like a Deployment.

- **The same row, the same four things.** Track, automate, lock, release a
  tag. The annotations go on the object, as for a Deployment. A CronJob's
  containers are one level further in (`spec.jobTemplate`).
- **From a plain manifest and from HelmRelease values.** A HelmRelease is
  still one row, whatever kinds it renders.
- **Rolled out** means what each kind means by it: a StatefulSet's
  replicas updated and ready, a DaemonSet's pods updated on every node it
  is scheduled to, and for a CronJob that the object has the new template;
  the next run uses it, and the trail says so and does not wait for it.
- **Who may change it** is asked for the kind: someone allowed to patch
  that StatefulSet, DaemonSet or CronJob.
- **Permissions.** Read the three kinds cluster-wide. No new write access.
- **Not in it:** Jobs, bare Pods, and kinds from other API groups (Argo
  Rollouts, Knative). A kind an operator renders from its own resource is
  shown as not declared in Git, as today.

**Where it stands.** Written, each part by itself, and merged onto the
first candidate of 0.2.0. Reading it where the parts meet found that
automating a chart still put the change of its HelmRelease's annotations
on the first workload the release renders. With every kind in that list,
sorted by name, the first could be a StatefulSet the user may not see:
the change was dropped, the chart automated while the release's image tag
stayed automated, and the plan's note named the hidden StatefulSet. Any
workload of the release the user may see and change now carries it, and
the notes name no workload of a kind the user may not see (WEB-21,
AUTHZ-7). The end-to-end run passes after that mend: the StatefulSet's
change was live in 6.3 s, the DaemonSet's in 5.9 s and the CronJob's in
1.5 s, its part ending on its next run without waiting for one.

**The check on the cluster**, with the second candidate, which the cluster
installed by itself from its own automation of the chart. The test
cluster's fixture gained a StatefulSet, a DaemonSet and a CronJob kept as
manifests. Track all tracked the three in one commit, and automating each
was live in 17.6 s (the CronJob) to 22.3 s (the DaemonSet), the CronJob's
part ending without a run. The StatefulSets an operator makes there, the
monitoring stack's among them, were rows that say what made them and are
not declared in Git. Track all left them out with a reason that said they
were not applied by a Flux Kustomization, which is true and not the
reason; it now says they are made by an operator, once for all of them.
Locking had been tested for Deployments only, and now is for each kind:
the lock is asked for on the kind's own resource and written into the
object's own document, beside a Deployment of the same name. `make check`
cites all 233 requirements, with 0.2.0's last candidate merged in.

**Before it is released:** the end-to-end run tracks and automates one of
each kind and sees each updated; on the cluster, the kinds that are there
are listed, each traced to where it is declared or said not to be.

**What 0.3.0-rc.3 showed.** It holds the reason mended and the locks tested
above, and 0.2.0's last candidate. The test cluster installed it from its
own automation of the chart, and then 0.3.0 the same way, with no restarts
and no errors. 0.3.0 is that candidate with only its version changed, and
0.2.0 merged in.

Next, in this order, each a release of its own: images and charts
that need credentials, with one kind of workload identity and not all of
them; and writing new files to Git, which [0.4.0](#040) needs first.

## 0.3.1

The first patch release made the way 0.4.0 asks for: each fix in its own
pull request, merged to `main`, and the candidate and the release tagged on
`main` once its CI had finished. What is left is in the
[issues](https://github.com/kingdonb/flux-retro/issues).

- [#9](https://github.com/kingdonb/flux-retro/issues/9): a Flux installed
  with `flux bootstrap` had each controller as a row that could be tracked
  and automated. They are read-only now (DSC-21). What 0.3.0 may have
  written on one can still be taken out. One Flux row for such a cluster is
  part of [#13](https://github.com/kingdonb/flux-retro/issues/13).
- [#22](https://github.com/kingdonb/flux-retro/issues/22): an API installed
  after flux-retro started was not seen until a restart. It restarts by
  itself now (CTL-22).
- [#23](https://github.com/kingdonb/flux-retro/issues/23): a chart or
  FluxInstance that had failed read as still on its way. It says that it
  failed, and why (DSC-22).

**How it was checked.** `make check`, then the end-to-end run on the tag
`v0.3.1-rc.1`. The test cluster installed that candidate from its own
automation of the chart, about 90 seconds after it was published, and ran
it without a restart. The test cluster has no bootstrapped Flux and no
failed chart, so #9 and #23 rest on the tests; neither has been seen on a
real cluster.

## 0.3.2

A patch: one fix, and one feature that merged ahead of 0.4.0 so the test
cluster could run it from `main`. What is left is in the
[issues](https://github.com/kingdonb/flux-retro/issues).

- [#50](https://github.com/kingdonb/flux-retro/issues/50): a workload an
  operator made from a chart's objects, such as the Prometheus Operator's
  Alertmanager StatefulSet or Flagger's primary Deployment, copies the
  chart's Helm labels and could be taken for part of the release. It could
  take the release's image policy and its place in the values, and be shown
  as automated. Such a workload now takes none of its release's intent,
  values or chart commit, and is never shown as automated (DSC-20).
- [#44](https://github.com/kingdonb/flux-retro/pull/44): a read-only
  instance (`readOnly: true`), a second dashboard that can change nothing
  and holds no credentials. Off by default.

**How it was checked.** `make check`, then the end-to-end run on the tag.
The read-only instance has run on the test cluster from `main`'s canary.
The test cluster tracks no chart whose operator makes workloads, so #50
rests on the tests.

## 0.4.0

**From `flux bootstrap` to the Flux Operator.** Part C of 0.1.0 starts from a
FluxInstance. A cluster that was bootstrapped has none, so it has no Flux row
and nothing to automate Flux with. The Flux Operator can take such a cluster
over without downtime, and its
[migration guide](https://fluxoperator.dev/docs/guides/migration/) says how in
a page. flux-retro would walk through that page with the cluster's own
values filled in. The number may change; it comes after writing new files to
Git, which the suggestions of part C need first.

- **Which Flux is running**, read from the labels and annotations of the
  controllers' Deployments, so there is a Flux row with a version before
  there is a FluxInstance to ask.
- **The FluxInstance that matches what runs**: the same version and
  components, the sync source, branch and path of the bootstrap, and the
  patches from `flux-system/kustomization.yaml`, as the guide asks. With the
  operator's release beside it, the way part C suggests one.
- **The clean-up, last and as its own commit**: deleting the bootstrap's
  `flux-system` directory from the repository, the long
  `gotk-components.yaml` with Flux's CRDs in it. Only after the guide's
  check holds: the FluxInstance is ready and the operator, not the
  bootstrap's Kustomization, owns Flux. flux-retro does not offer the commit
  before that.
- **After it**, the cluster is in the paired case of part C and Flux is
  automated like anything else.

**Push to a review branch.** Through 0.3 flux-retro commits to the branch
Flux deploys from, which is what Flux's image automation does and what gets
an update out with nobody merging it. A repository whose deployed branch
takes pull requests only cannot be used that way, and the answer until now is
to take that rule off. This adds the other way, as a choice per repository.

- **Where to push.** A named branch (for instance `flux-retro/updates`) for
  flux-retro's own commits and for `push.branch` of the
  `ImageUpdateAutomation` it generates, which Flux supports as it is. How
  the choice is declared is open: flux-retro has no settings page, and the
  GitRepository the Flux Operator writes is not a place to annotate.
- **A state for "pushed, not merged".** Today a change is pending until
  Flux applies it. A change waiting in a review branch is neither applied
  nor failed, and the row has to say where it is and that someone has to
  merge it, in place of today's `WaitingForSync`.
- **What the next change builds on.** A second change before the first is
  merged, and a review branch left behind after a squash merge, both need a
  rule: start again from the deployed branch, or add to what is waiting.
- **Automation that is not automatic.** With a review branch a tag bump
  waits for a person. The dashboard has to say so wherever it says
  "automated", so that nobody expects an update to go out by itself.
- **Not the pull request.** Opening it stays with the Git host or a
  workflow there; see "Not scheduled".

## Not scheduled

From the [limitations](README.md#limitations), in no order: chart versions from a `HelmRepository` or a
`HelmChart`; reading Flagger's `Canary` objects, so that a change is live
when it is promoted; opening the pull request, not only pushing its
branch; commit signing and GitHub App authentication; listing a registry to
say how far behind a workload is; more than one cluster; more than one
replica.
