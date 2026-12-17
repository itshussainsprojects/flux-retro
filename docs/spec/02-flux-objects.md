# 02 — Source discovery and generated Flux objects

## Workloads

- **DSC-19** A workload is an `apps/v1` Deployment, StatefulSet or DaemonSet,
  or a `batch/v1` CronJob (a *pod workload*), or one of the objects of DSC-10
  and DSC-12. A pod workload's containers are those of its pod template:
  `spec.template.spec`, and for a CronJob
  `spec.jobTemplate.spec.template.spec`. Jobs, Pods and kinds of other API
  groups are not workloads. Pod workloads are listed by namespace and by
  name, and those of one name in the order Deployment, StatefulSet,
  DaemonSet, CronJob.

## Source discovery

How a workload is traced back to the Git repository that declares it.

- **DSC-1** A workload is *Flux-managed* when it carries both
  `kustomize.toolkit.fluxcd.io/name` and `kustomize.toolkit.fluxcd.io/namespace`
  labels and the Kustomization they name exists. Otherwise it has no source:
  it can be tracked (scanned) but never written back, with reason `Unmanaged`.
- **DSC-2** A pod workload carrying `helm.toolkit.fluxcd.io/name` and
  `helm.toolkit.fluxcd.io/namespace` is *rendered by* the HelmRelease they
  name. Its source is that HelmRelease's: the Kustomization named by the
  HelmRelease's own `kustomize.toolkit.fluxcd.io` labels, and from there
  DSC-3 to DSC-7 as for any workload. The resolved source names the
  HelmRelease. Where the labels name no HelmRelease that exists, or the
  cluster does not serve HelmReleases, the reason is `HelmManaged`; where the
  HelmRelease is not applied by a Kustomization that exists, `Unmanaged`.
- **DSC-20** A pod workload with a controller owner reference is made by
  that owner and is not declared in Git, whatever labels it carries: an
  operator may copy the labels of DSC-1 or DSC-2 from its own resource onto
  what it makes. Such a workload has no source, with reason `Unmanaged`, and
  the message names the owner's kind and name. It can be tracked by its own
  annotations, as DSC-1 says, and is never written back. Labels of DSC-2
  copied onto it do not make it part of that release: it takes neither the
  HelmRelease's annotations (ANN-18) nor a place in its values (DSC-17),
  and a commit to the release's chart does not count it among what the
  release renders. A workload that Flagger made from a Canary's target (its
  primary Deployment or DaemonSet) takes no intent at all, since its
  annotations are a copy of the target's. It is never shown as automated. Flux and Helm set no owner
  reference on what they apply.
- **DSC-21** A pod workload labelled `app.kubernetes.io/part-of: flux` that
  carries the labels of DSC-1 is a controller of a Flux that `flux
  bootstrap` installed: the Kustomization applies it from
  `gotk-components.yaml`. Flux is upgraded by running `flux bootstrap`
  again, which writes every controller and the CRDs together. A commit
  that moved one controller's image would set it apart from the rest, and
  the next bootstrap would write over it. Such a workload has no source,
  with reason `FluxBootstrap`, and a message that says so. It can be
  tracked as DSC-1 says and is never written back, with one exception: a
  release before 0.3.1 may have put flux-retro's annotations and markers
  on it. Those can still be taken out, so that Flux's automation stops
  moving its image and its policy can be pruned. The controller removes a
  marker that is no longer wanted, and untracking it (WEB-5) commits as it
  would for any workload whose source can be pushed to. Nothing else is
  written for it: not tracking, not automating, not a marker. A FluxInstance's
  controllers are DSC-12's, and a controller that no Kustomization applies
  is `Unmanaged` as before.
- **DSC-3** The Kustomization's `spec.sourceRef` must be a `GitRepository`
  (namespace defaulting to the Kustomization's). Anything else is reason
  `UnsupportedSource`.
- **DSC-4** The GitRepository must track a branch, read the way Flux
  resolves `spec.ref`: of the fields that are set, the last of `branch`,
  `tag`, `semver`, `name` and `commit` decides. A branch is one however it
  is written: `branch: main`, or `name: refs/heads/main`, which is what the
  Flux Operator's sync writes. No `spec.ref`, or an empty one, is Flux's
  default branch, `master`. A tag, a semver range, a commit, or a name that
  is not under `refs/heads/` is reason `UnsupportedRef`, since there is
  nothing to push to, and the message says what is tracked instead.
- **DSC-5** A GitRepository with `spec.provider` other than empty or `generic`
  is reason `UnsupportedProvider`.
- **DSC-6** Git credentials are read from the `spec.secretRef` of the
  GitRepository that is pushed with (DSC-15), in that GitRepository's
  namespace, at the moment of use and never cached.
  Understood keys: `username` + `password`, `bearerToken`, `ca.crt` (HTTPS);
  `identity`, `known_hosts`, optional `password` as key passphrase (SSH).
  An SSH secret without `known_hosts` is refused.
- **DSC-7** The resolved source carries what the locator needs from the
  Kustomization: `spec.path`, `spec.targetNamespace`, `spec.namePrefix`,
  `spec.nameSuffix`, the image names overridden by `spec.images`, and whether
  `spec.postBuild` substitution is in use.
- **DSC-8** *In sync* means the Kustomization's `status.lastAppliedRevision`
  equals the GitRepository's `status.artifact.revision`. The commit SHA of a
  revision is the part after the last `:` (`main@sha1:<sha>`).
- **DSC-9** For a workload rendered by a HelmRelease, *in sync* also requires
  that helm-controller has finished with what the Kustomization applied: the
  HelmRelease's `status.observedGeneration` equals its `metadata.generation`
  and its `Ready` condition is `True`. Until then the running image may still
  be the one from before the commit.
- **DSC-16** *A release that has failed.* A HelmRelease that is not in sync
  (DSC-9) is either still being upgraded or has *failed*, and helm-controller
  says which, in the conditions it set for the HelmRelease as it now stands:
  those whose `observedGeneration` equals `metadata.generation`. It has
  failed when such a `Ready` condition is `False` for a reason that is
  neither progress (`Progressing`) nor a wait for a dependency or for the
  chart (a reason ending in `NotReady`). An attempt that failed and will be
  repeated and one that was given up (`Stalled`) are both failed, rolled
  back or not. While an attempt runs `Ready` is `Unknown`, and conditions
  of an earlier generation say nothing, since helm-controller has not
  looked yet: both are still upgrading. The failure's message is that of
  the `Released` condition when it is `False`, followed by that of `Ready`
  when it says something else, as it does after a rollback; otherwise that
  of `Ready`. A failed release is not in sync, since what runs may be what
  ran before the commit, and it is not waited for either (CTL-17). The
  resolved source carries the message; a workload's `source` in WEB-2
  reports it as `releaseFailed`; and the plan of a change to such a workload
  (WEB-12) says in its `notes` that the release failed, with the message.
  The row says that the release failed, with the message, ahead of a change
  that is on its way, which may be the one that failed. The workload counts
  among those with problems, and a change that is still pending (WEB-9) does
  not disable its controls.
- **DSC-17** *Lines that share a place in the values.* A HelmRelease's
  values are searched by image (LOC-13), so containers that one HelmRelease
  renders into one namespace and that run the same image at the same tag
  lead to the same place there, whichever pod workloads they are in. One of
  them *holds* the place: the first, taking pod workloads in the order of
  DSC-19 and the containers of one in the order its annotations select
  them. The others *share* it. Only containers that get a policy count
  (ANN-4, ANN-5, FLX-13); a workload the annotations are invalid for
  (ANN-6) holds and shares nothing. A container that runs the same image at another tag does
  not share: something else decides its tag, and CTL-4 says so.
- **DSC-18** *Values that an overlay patches.* A repository may keep a
  HelmRelease in a base and set values for each cluster in a kustomize
  overlay. The values LOC-13 searches are the ones kustomize leaves: the
  document's `spec.values` with the `spec.values` of every strategic-merge
  patch on the way out that is addressed to the HelmRelease laid over them,
  the innermost kustomization first, and within one `patchesStrategicMerge`
  before `patches`. A patch that names a namespace the HelmRelease has not
  had on the way out, in its own `metadata` or in its target, is for
  another HelmRelease of the same name and is left out. A mapping in a
  patch is merged into the mapping under it, key by key; any other value
  replaces what is under it; a `null` takes it away. Each value keeps the
  file, document and line it was written in,
  so the site is the line that decides: where a patch file sets the tag, the
  marker and a tag change go into the patch file, as LOC-7 has it for a
  manifest, and the base is not touched. A `repository` in the base and
  its `tag` in a patch are one place. Refused with `UnsupportedPatch`, each
  with what it is and why:
  - a JSON6902 patch addressed to the HelmRelease with an operation on
    `/spec`, `/spec/values` or anything below: it addresses values by path
    and list index, and what it leaves in force is not worked out here;
  - a patch that sets values and is addressed by a label or annotation
    selector: whether it applies to this HelmRelease is not known, so more
    than one file could decide;
  - a patch whose values use a directive, a key that starts with `$`;
  - a tag set by an inline patch: there is no line of a file to mark. An
    inline patch that sets other values is laid over like a file;
  - an image named inside a list that a patch and what is under it both
    set: kustomize merges some lists element by element and replaces
    others, and which element is left is not worked out here.

  A HelmRelease declared in a remote base is not found (LOC-2, LOC-5): a
  patch for it in the overlay is not its document, and the message names
  the remote entries that were not read. Taking a tag out (GIT-18) is
  refused with `UnsupportedPatch` where the tag's line in a patch stands
  over another one: removing it would leave that one in force, not the
  chart's.

### Charts and FluxInstances

A workload is usually a pod workload (DSC-19). Two other objects are
workloads too: each has one version that Git pins, and that version is what
flux-retro follows.

- **DSC-10** An `OCIRepository` is a *chart* when a HelmRelease names it in
  `spec.chartRef` (from its own namespace or another), or when its
  `spec.layerSelector.mediaType` is a Helm chart's. Its one version line is
  `spec.ref.tag`, and the versions to choose from are those of `spec.url`
  with `oci://` taken off. It is traced to its Kustomization and
  GitRepository by the labels of DSC-1, and from there as DSC-3 to DSC-7. An
  OCIRepository that is not a chart is not a workload. Where the cluster
  does not serve `OCIRepository`, there are no charts.
- **DSC-11** A chart with no pinned tag has nothing for flux-retro to
  change, and nothing is written for it:
  - `spec.ref.semver` set: the chart *follows a range*. Flux upgrades it by
    itself, with no commit. That is automation already in use, in its
    simplest form, and is shown as such; flux-retro never writes a range
    and never offers to replace one. Asking for automation by annotation is
    answered with reason `FollowsRange`.
  - `spec.ref.digest` set: `DigestPinned`.
  - neither a tag, a range nor a digest: `VersionUnset`.

  As source-controller reads them, a digest wins over a range and a range
  over a tag.
- **DSC-12** A `FluxInstance` (`fluxcd.controlplane.io/v1`) is a workload.
  Its one version line is `spec.distribution.version`, and the versions to
  choose from are those of `<spec.distribution.registry>/flux-manifests`. A
  version that is not one exact version (`2.x`, `2.6`) is a range as in
  DSC-11; no version is `VersionUnset`; a registry other than
  `ghcr.io/fluxcd` is `UnsupportedRegistry`, since flux-retro follows Flux's
  public releases only. The pod workloads its operator installed, which
  carry `fluxcd.controlplane.io/name` and `fluxcd.controlplane.io/namespace`
  and are Deployments as Flux stands, are
  not workloads: their version is the FluxInstance's. Where the cluster does
  not serve `FluxInstance`, there are none, and those objects are
  workloads like any other.
- **DSC-13** For a chart, *in sync* (DSC-8) also requires that
  source-controller is done with the OCIRepository as it now stands:
  `status.observedGeneration` equals `metadata.generation` and the `Ready`
  condition is `True`. For a FluxInstance it requires a `Ready` condition
  that is `True` for the current generation.
- **DSC-22** *A chart or FluxInstance that has failed.* A chart or
  FluxInstance that is not in sync (DSC-13) is either still on its way or
  has *failed*, and its controller (source-controller, the Flux Operator)
  says which, the way helm-controller does for a HelmRelease (DSC-16): it
  has failed when its `Ready` condition for the current generation is
  `False` for a reason that is neither progress (`Progressing`) nor a wait
  (a reason ending in `NotReady`). That is the case of an OCIRepository
  that cannot fetch (the registry refuses the credentials, the tag does
  not exist), stalled or to be tried again, and of a FluxInstance asked for
  a version its operator does not ship. A `Ready` condition that is
  `Unknown`, or of an earlier generation, says it is still on its way. The
  failure's message is that of `Ready`, or its reason when it has none.
  The resolved source carries it; a workload's `source` in WEB-2 reports
  it as `failed`. Then, as for a release that has failed: the controller
  does not wait for it (CTL-17); the row says that it failed, with the
  message, ahead of a change that is on its way; the workload counts among
  those with problems; and a change that is still pending does not disable
  its controls.
- **DSC-14** The Flux Operator is found as a Deployment labelled
  `app.kubernetes.io/name: flux-operator`, and its version is its image's
  tag. It was *installed by a HelmRelease* when DSC-2 finds one for it, and
  the operator's chart is then the OCIRepository that HelmRelease names in
  `spec.chartRef`, if it names one. An object is *in Git* when it carries
  the labels of DSC-1: a Flux Kustomization applies it, so it is declared
  somewhere already and is not to be created somewhere else.
- **DSC-15** *The GitRepository that is pushed with.* Flux only needs to
  read, so the GitRepository a Kustomization applies from often has no
  credentials, and a second one for the same repository holds the key that
  image automation pushes with. When the GitRepository of DSC-3 has no
  `spec.secretRef`, a GitRepository in the same namespace that has one,
  tracks the same branch (DSC-4), passes DSC-5 and names the same
  repository is pushed with instead: its URL and its credentials are used
  for every clone and push, and the first by name is taken when there are
  several. Two URLs name the same repository when their host names (without
  case) and their paths (without a trailing `.git`) are equal; the scheme,
  the user and the port are not compared. Nothing else is borrowed: not a
  GitRepository in another namespace, on another branch or of another
  repository, and none at all when the GitRepository of DSC-3 has
  credentials of its own, whatever they may do. Where the workload comes
  from does not change: revisions, sync (DSC-8) and reconcile requests
  (CTL-11, CTL-15) are those of the GitRepository the Kustomization names.

## Generated objects

All generated objects live in the workload's namespace, carry the label
`app.kubernetes.io/managed-by: flux-retro`, and use `image.toolkit.fluxcd.io/v1`.

### ImageRepository

- **FLX-1** One `ImageRepository` exists per distinct image name per namespace,
  shared by every tracked container in that namespace using that image. The
  image name is the reference as written in the pod spec with tag and digest
  removed; it is not normalised (`nginx` stays `nginx`).
- **FLX-2** Its name is a DNS-label-safe slug of the image name followed by a
  short hash of the exact image name, at most 63 characters, stable across
  reconciles.
- **FLX-3** `spec.image` is the image name and `spec.interval` is
  `--scan-interval`.
- **FLX-4** Registry credentials are inherited from the workload: the first
  entry of `imagePullSecrets` in its pod template (DSC-19) becomes
  `spec.secretRef`; otherwise an explicit `serviceAccountName` becomes
  `spec.serviceAccountName`. When several workloads share the repository,
  the one whose name sorts first decides, and among those of one name the
  first in the order of DSC-19.
- **FLX-20** `spec.exclusionList` keeps Flux's default (`^.*\.sig$`) and
  adds the tags a registry uses for what is attached to an image or chart:
  `sha256-` and a full digest, with or without a suffix. They name
  signatures, attestations and SBOMs, not versions, and would otherwise
  fill the short list of recent tags Flux reports. An `ImageRepository`
  flux-retro made earlier gains the list at the next reconcile.

### ImagePolicy

- **FLX-5** One `ImagePolicy` exists per selected container of a tracked
  workload, named `<deployment>-<container>` for a Deployment (other kinds:
  FLX-22, FLX-18), falling back to a truncated name plus hash when that
  exceeds 253 characters.
- **FLX-6** It references the container's `ImageRepository` and carries the
  policy from the annotations: `semver.range`, `numerical.order`,
  `alphabetical.order`, and `filterTags` when a filter applies.
- **FLX-7** It is owned by the workload (controller owner reference) so that
  it is garbage-collected with the workload even if flux-retro is gone.
- **FLX-22** The policy of a StatefulSet's, DaemonSet's or CronJob's
  container is named `<name>-<container>.statefulset`, `.daemonset` or
  `.cronjob`, and its second policy (FLX-17) that name with `.newest`. A
  container's name holds no dot, so no Deployment's policy and no policy of
  FLX-18 has such a name. A name that exceeds 253 characters is truncated
  with a hash as in FLX-5, before the suffix, which is kept. The policy's
  workload annotation is `<Kind>/<name>`, and the policy is owned by the
  object of its kind. In a sentence, such as a commit's subject, the
  workload is `statefulset`, `daemonset` or `cronjob <namespace>/<name>`; a
  Deployment stays `<namespace>/<name>`.
- **FLX-17** A container whose policy is a semver range other than `*` gets
  a second `ImagePolicy`, named `<deployment>-<container>.newest` for a
  Deployment (other kinds: FLX-22, FLX-18): the same
  repository, tag filter and owner, with the range `*`. It never gets a
  marker. It is there so that a version the range does not select can be
  shown (WEB-3): flux-retro asks no registry itself, Flux does, with whatever
  credentials the `ImageRepository` has. A policy with no range to look past
  (`*`, numerical, alphabetical) has no second policy.
- **FLX-8** An existing `ImagePolicy`, `ImageRepository` or
  `ImageUpdateAutomation` of the desired name that lacks the managed-by label
  belongs to someone else. flux-retro does not modify it and reports
  `NameConflict`.

### ImageUpdateAutomation

- **FLX-9** One `ImageUpdateAutomation` exists per namespace per GitRepository
  that has at least one automated workload in that namespace. It is removed
  when the last such workload stops being automated.
- **FLX-10** It checks out and pushes to the GitRepository's branch, references
  the GitRepository that is pushed with (DSC-15) across namespaces via
  `spec.sourceRef.namespace`, and when that is not the GitRepository its
  workloads are applied from, names the latter as `<namespace>/<name>` in
  the annotation `P/applied-from`. It uses the
  `Setters` strategy over the whole repository, the bot identity as commit
  author, and `--automation-interval`.
- **FLX-11** Its `spec.policySelector` matches only flux-retro's managed
  policies, so it never acts on markers that reference hand-written policies.
- **FLX-15** Its commit message has the subject `flux-retro: update images`
  and one body line per change of the form
  `- <namespace>:<policy>: <old> -> <new>`, so a release can be attributed to
  a workload from the Git log alone (WEB-14).

### Markers

- **FLX-12** The setter marker for a container is
  `{"$imagepolicy": "<namespace>:<policy name>"}` on a full image reference and
  `{"$imagepolicy": "<namespace>:<policy name>:tag"}` on a tag-only field.

### Workloads rendered by a HelmRelease

- **FLX-16** What is generated for a pod workload that a HelmRelease renders
  is the workload's, as for any other: it lives in the workload's namespace,
  is named after it, is owned by it (FLX-7) and takes registry credentials
  from its pod spec (FLX-4). The marker is written in the HelmRelease's
  values (LOC-13) and names that policy, in the workload's namespace, in
  the form the site calls for (FLX-12). A marker Flux has already acted on,
  so that Git is ahead of what the chart has rolled out, is left as it is.
- **FLX-21** A container that shares its place in the values (DSC-17) gets
  no `ImagePolicy` of its own, neither that of FLX-5 nor that of FLX-17,
  and no marker. The marker on the line names the holder's policy, and the
  one commit Flux's automation makes there upgrades every pod workload that
  shares the line. Such a container is not reported as `ForeignMarker`: the
  controller reports `SharedLine` for it, which is not a refusal and is
  emitted as a `Normal` Event. The message names the holder, the image, the
  HelmRelease and the holder's policy with its expression. Among the
  workload's reasons in WEB-2 it carries `info`: the UI shows it in the
  detail and does not count it as a problem. In WEB-2 the container carries
  `sharedWith`, the holder as `<deployment>/<container>` (for a holder of
  another kind `statefulset`, `daemonset` or `cronjob <name>/<container>`),
  and its policy,
  latest tag, candidates and status are the holder's; an untracked
  container carries it only where the holder has a policy (FLX-13). The row
  names the holder on the container's line. A change made through a
  workload that shares (WEB-4, WEB-5, WEB-11) sets and removes the
  holder's marker, never one of its own. An `ImagePolicy` made for such a
  container earlier is pruned (FLX-14).

### Charts and FluxInstances

- **FLX-18** What is generated for a chart or a FluxInstance is as for a
  Deployment's container, with these differences. The ImageRepository scans
  the name of DSC-10 or DSC-12; for a chart it takes the OCIRepository's
  `spec.secretRef`, or else its `spec.serviceAccountName`. The policies are
  named `<object name>.chart` and `<object name>.flux` (and `….newest`,
  FLX-17), names no pod workload's policy can have (FLX-5, FLX-22) since a
  container's name holds no dot, and are owned by the OCIRepository or the FluxInstance. The
  policy's workload annotation is `<Kind>/<name>`. The marker is the
  tag-only form of FLX-12. For what follows a range (DSC-11) the scanner
  and policy are still generated when the object is tracked or the scan
  mode is `all`, so that what is available can be shown; no marker is.
- **FLX-19** An operator installs only the Flux versions it was built with,
  and refuses any other, so a FluxInstance's policy is *capped*: its range
  is narrowed, in every alternative, to versions no later than the newest
  Flux the operator is known to install. That is the newest of: the version
  the FluxInstance last applied, an exact version it asks for, the version
  named by an `OutdatedVersion` Event of the operator on the FluxInstance
  ("… the latest stable version is vX.Y.Z"), and the cap found before, which
  is kept in an annotation on the policy so that what was learned outlives
  the Event. The policy that looks past it (FLX-17) is always generated and
  is not capped, so that a newer Flux is seen. A policy for a FluxInstance
  must be a semver one. Nothing else may set a version beyond the cap
  either (WEB-18).

### Scan mode

- **FLX-13** With `--scan-mode=annotated` (default) objects are generated for
  tracked workloads only. With `--scan-mode=all` an `ImageRepository` and a
  default-policy `ImagePolicy` are also generated for untracked workloads so
  the UI can show available updates for everything.

### Pruning

- **FLX-14** Managed objects in a namespace that are no longer desired are
  deleted, with one exception: an `ImagePolicy` recorded as having a marker in
  Git (CTL-6) is kept until that marker has been removed.
