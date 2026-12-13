# Roadmap

What is planned, in the order it is planned. Nothing here is a promise of a
date. A release happens when its list is done **and** checked on a real
cluster; each section says what that check is.

| Release | Theme | State |
| --- | --- | --- |
| [0.0.1](#001) | First release: Deployments from plain manifests | Released |
| [0.0.2](#002) | Reachable on a home network: Gateway API, LAN mode | In progress |
| [0.1.0](#010) | Automate HelmReleases | Planned, design below |
| [0.2.0](#020) | Sign-in with Pocket ID | Planned |

The cluster these are checked on is a single-node k3s with Flux, Traefik as the
Gateway API implementation, and a cluster repository whose `main` branch takes
changes only by pull request. Several items below exist because of that last
fact.

## 0.0.1

Released. Annotation-driven image automation for `apps/v1` Deployments that a
Flux Kustomization applies from plain manifests, a dashboard, OIDC sign-in, a
Helm chart. See the [README](README.md).

## 0.0.2

The first release was installed and could only be reached through a
port-forward, with sign-in switched off. 0.0.2 makes it usable on a private
network, and fixes what the first real install showed.

### In this release

- **Gateway API route** (done). The chart can attach an `HTTPRoute` to a
  Gateway you already run: `httpRoute.enabled`, `parentRefs`, `hostnames`.
  Spec: DEP-12.
- **LAN mode** (done). No sign-in and one shared user with full access, for a
  network you trust and a route that is plain HTTP. It must be asked for
  (`lanMode.enabled`), answers only for its own host names, refuses requests
  that arrived over HTTPS, and cannot be combined with OIDC or
  `insecureNoAuth`. The UI shows a "LAN mode" badge. Spec: AUTH-10, DEP-13,
  UI-13. [Guide](docs/install.md#lan-mode).
- **The setup guide no longer dead-ends** (done). On a cluster where every
  workload comes from a HelmRelease, step 3 waited forever and step 4 said
  "Everything is in place". It now says how many Deployments it sees, why it
  can change none of them, and what to add. Spec: WEB-15.
- **Releasing guide** (done) covers every release, not only the first.
- **Flux's own commits are fetched at once** (done, found by the test below).
  flux-retro asked Flux to fetch after its own commits, but not after the
  commit Flux's automation pushes, so a tag bump waited out the source's
  interval: 59 of the 73 seconds of the first automated update on the
  cluster. It now asks then too. Spec: CTL-15.

### Before it is released

Checked on the cluster, with a Podinfo Deployment applied by its own Flux
Kustomization from plain manifests. This is the first time the existing
features run against real Flux outside a throwaway kind cluster.

1. The route serves the UI at its host name through the Gateway, and LAN mode
   lets that name in and nothing else.
2. The setup guide reaches four of four steps.
3. Automate Podinfo: the `ImageRepository`, `ImagePolicy` and
   `ImageUpdateAutomation` appear, the marker and annotations are committed,
   and Flux bumps the tag when a new one is published.
4. Lock, unlock, and release a chosen tag by hand, an older one included;
   History shows each of them.

Not covered by this test: who may do what. LAN mode has one user with full
access, so per-user access is only exercised by the unit tests until 0.2.0.

Whatever these turn up is fixed in 0.0.2. The checks run against release
candidates (`0.0.2-rc.N`), which the cluster pins by exact version.

### Known before the test starts

- flux-retro and the `ImageUpdateAutomation` it generates both push **straight
  to the branch Flux deploys from**, with the `GitRepository`'s own
  credentials. The cluster's `main` accepts only pull requests, and its
  `GitRepository` is read-only (HTTPS, no secret). So Podinfo cannot live on
  that branch through that source. The test needs a source flux-retro can
  write to: a second `GitRepository` with a deploy key, tracking a branch the
  rule does not cover (or a small repository of its own), and a Kustomization
  that applies Podinfo from it.
- The setup guide checks that credentials may push. Whether it notices a
  branch rule that refuses the push anyway is not known; the test will show.
- Unreleased code reaches the cluster as a canary image, which is built when
  the pull request merges to `main`. The chart is then installed from a
  checkout with `image.tag` set to that canary.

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
  `spec.values` that decides the running container's image: a mapping whose
  `repository` (with `registry`, where a chart splits it) is the container's
  image name and whose `tag` is the running tag, or a single `image:
  name:tag` string. Exactly one place must match. None, or more than one, is a
  refusal with a reason, as for manifests today.
- **Annotations** go on the HelmRelease. It is the object in Git; the
  Deployment is rendered and anything written on it is lost at the next
  upgrade. The dashboard keeps showing the Deployment and reads the
  annotations of the HelmRelease that owns it.
- **Generated objects** live in the HelmRelease's namespace and are owned by
  the HelmRelease.
- **In sync** means the Kustomization has applied the commit *and* the
  HelmRelease has finished the upgrade it caused.
- **Refused in the first cut:** a tag that comes from `valuesFrom` (it is in
  a ConfigMap or Secret, not in this document), a tag that is not in the
  values at all (the chart's default), and a release with `postRenderers`
  that set images.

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
  changes, and one may feed several HelmReleases. The dashboard shows the
  chart as a row of each release that uses it.
- **In the dashboard** a release then has up to two kinds of thing to follow:
  its chart version and its images. Each has its own policy, lock and history.

### Needed by both

- **Push to a branch other than the one Flux deploys.** With a protected
  `main`, neither A nor B can write. flux-retro's own commits and the
  generated `ImageUpdateAutomation` push to a named branch (for instance
  `flux-retro/updates`) and a person merges the pull request. A change that is
  pushed and not yet merged gets its own state, in place of today's
  `WaitingForSync`. Opening the pull request itself is not in this release.
- **Permissions.** Read `HelmRelease` and `OCIRepository` cluster-wide. No new
  write access to the cluster.
- **Spec first.** New requirements in `docs/spec` for discovery, location and
  refusals, each cited by a test, before the code; the kind end-to-end run
  gains a HelmRelease and an OCIRepository.

### Open questions

1. A chart whose values name the image in a shape not listed above. Offer a
   per-release annotation naming the values path, or refuse?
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

1. Both rows appear, each with the versions available.
2. Automating the image puts a marker on the `tag` line of the values, and
   Flux raises it; the HelmRelease upgrades.
3. Automating the chart puts a marker on `ref.tag`, and Flux raises it; the
   HelmRelease upgrades.
4. With a protected branch, both arrive on the update branch and nothing is
   pushed to `main`.
5. One of the cluster's own HelmReleases is shown correctly and, where
   something else already follows it, left alone.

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

## Not scheduled

From the [limitations](README.md#limitations), in no order: StatefulSets,
DaemonSets and CronJobs; opening the pull request, not only pushing its
branch; commit signing and GitHub App authentication; listing a registry to
say how far behind a workload is; more than one cluster; more than one
replica.
