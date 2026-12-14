# Roadmap

What is planned, in the order it is planned. Nothing here is a promise of a
date. A release happens when its list is done **and** checked on a real
cluster; each section says what that check is.

| Release | Theme | State |
| --- | --- | --- |
| [0.0.1](#001) | First release: Deployments from plain manifests | Released |
| [0.0.2](#002) | Reachable on a home network: Gateway API, LAN mode | Released |
| [0.1.0](#010) | Automate HelmReleases | In progress, design below |
| [0.1.1](#011) | Track all: start tracking many workloads in one commit | Planned |
| [0.2.0](#020) | Sign-in with Pocket ID | Planned |
| [0.4.0](#040) | From `flux bootstrap` to the Flux Operator; push to a review branch | Planned |

The cluster these are checked on is a single-node k3s with Flux, Traefik as the
Gateway API implementation, and a cluster repository whose `main` branch took
changes only by pull request until the candidate `0.1.0-rc.7`. Several
items below exist because of that; the rule has since been taken off, so that
image automation can commit there.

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

Wanted before 0.2.0, and tried before 0.1.0 if there is time. What was found,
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
  real case of open question 2.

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

### Open questions

1. A chart whose values name the image in a shape not listed above, or name
   only a tag. Offer a per-release annotation naming the values path, or
   keep refusing and ask for `repository` to be written out?
2. Something else already bumps the line (Renovate proposes chart pins on the
   test cluster; hand-written `ImagePolicy` objects follow some images).
   flux-retro must notice an existing marker or policy and leave it, as FLX-8
   does for objects; what it should say about a Renovate rule it cannot see.
3. Flagger: a HelmRelease whose Deployment is a canary target has two
   Deployments for one release. Which is shown, and what "running tag" means
   mid-rollout.
4. `HelmRepository` and `HelmChart` sources (`spec.chart.spec.version`). The
   line can take a marker; an HTTP Helm repository cannot be scanned by an
   `ImageRepository`. Not in 0.1.0 unless the answer is cheap.

### Before it is released

Checked on the cluster, with Podinfo installed a second time as a HelmRelease
whose chart is an OCIRepository pinned to an old version and whose values pin
an old image tag:

1. The release is one row, with its chart and its image and the versions
   available for each.
2. Automating the image puts a marker on the `tag` line of the values, and
   Flux raises it; the HelmRelease upgrades.
3. Moving it to the chart puts a marker on `ref.tag` and ends the image
   tag's automation in the same commit; Flux raises the chart and the
   HelmRelease upgrades.
4. A workload applied from the cluster's own branch is changed with the
   write key the cluster already has, and Setup says which GitRepository
   that key belongs to.
5. One of the cluster's own HelmReleases is shown correctly and, where
   something else already follows it, left alone.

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

Checked on the cluster by tracking what is left untracked there in one
commit.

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
  bite. flux-retro has only been run against a pretend issuer in tests. Known
  so far: the claims that carry the user name and groups are not the ones the
  defaults assume, and Pocket ID refuses a plain-HTTP callback unless it is
  told to allow one. The install guide gains a Pocket ID section with the
  values that work.
- **Who may do what** stays as it is: Kubernetes decides, by impersonated
  SubjectAccessReview. The guide shows the RoleBindings for a Pocket ID group.
- **Before it is released:** two people in different groups sign in on the
  cluster and see different namespaces, and signing out ends the session.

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

From the [limitations](README.md#limitations), in no order: StatefulSets,
DaemonSets and CronJobs; opening the pull request, not only pushing its
branch; commit signing and GitHub App authentication; listing a registry to
say how far behind a workload is; more than one cluster; more than one
replica.
