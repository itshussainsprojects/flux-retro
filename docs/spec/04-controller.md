# 04 — Controller

The controller reconciles one **namespace** at a time: it computes the full set
of Flux image objects the namespace's workloads call for, applies it, prunes
what is no longer wanted, and converges markers in Git.

## Triggers

- **CTL-1** A namespace is reconciled when a pod workload in it changes
  (its spec, annotations or labels; not its status), when a
  managed image object in it changes, when a managed `ImageUpdateAutomation`
  in it reports a newly pushed commit (CTL-15), when a Kustomization that
  a workload in it traces back to changes status, and when a HelmRelease
  that renders a pod workload in it changes in any way: its annotations are
  the workload's (ANN-18) and its status is part of the sync signal (DSC-9).
  HelmReleases are watched only where the cluster serves them. GitRepository objects are
  not watched: a new artifact matters only once the Kustomization has applied
  it, and that is a Kustomization status change.
- **CTL-2** Namespaces are filtered by `--watch-namespaces` (empty means all)
  and `--exclude-namespaces` (default `kube-system,kube-public,kube-node-lease`).

## Object reconciliation

- **CTL-3** Desired objects are computed per 02-flux-objects and applied
  idempotently: reconciling twice without input changes performs no writes.

## Git convergence and its guards

The controller writes to Git for exactly one purpose: making markers agree
with annotations.

- **CTL-4** *Live equals Git.* Before setting a marker the controller requires
  that the image name and tag Git produces at the located site (LOC-10) equal
  the live container's image. Otherwise something the locator does not model
  decides the image; it writes nothing and reports `ImageMismatch`. For a
  release that has failed, see CTL-17.
- **CTL-5** *Sync guard.* The controller writes to Git for a workload only
  while its source is in sync (DSC-8) and the local clone's head is the synced
  revision. Otherwise the live annotations may not reflect Git yet; it waits
  and reports `WaitingForSync`, except for a release that has failed
  (CTL-17). The guard also holds at commit time: the
  commit is made only as a child of the synced revision, so if the branch
  moved after the check nothing is pushed and the controller waits again.
- **CTL-17** *A release that has failed is not waited for.* Where the
  Kustomization has applied the GitRepository's revision and the HelmRelease
  has failed (DSC-16), the controller does not report `WaitingForSync` and
  does not come back on a timer: the wait would not end, and what is held
  back may be the marker that lets the release recover. It reports
  `ReleaseFailed` with helm-controller's message and converges the markers
  as for a workload in sync, with one difference: the tag is left out of
  the comparison of CTL-4, because after a failed upgrade Git is ahead of
  what runs, or what runs is what Helm rolled back to. The image's name is
  still the one the values name (LOC-13). A marker set through the API
  (GIT-10, GIT-15) for a workload whose release has failed is compared the
  same way, whether or not the Kustomization has caught up. Nothing is
  written in a loop while the release stays failed. The controller writes
  markers and never a tag. A marker that is in Git is not written again
  (YML-2), so a reconcile that finds it makes no commit (GIT-2). A commit is
  made only on the revision the Kustomization has applied (CTL-5), so after
  its one commit the controller waits for that commit to be applied,
  whatever the release does. The tag that repairs the release is written
  once for each version the policy selects, by Flux's automation at the
  marker, or by a person (WEB-6). The controller asks no HelmRelease to
  reconcile.
- **CTL-6** When a marker is confirmed present in Git for a container, the
  controller records that on the `ImagePolicy` with the annotation
  `P/marked: "true"`. The record is cleared once the marker is confirmed
  absent.
- **CTL-7** Markers are converged for automated workloads (ensure present) and
  for any container whose policy is recorded as marked but whose workload is
  no longer automated (ensure absent). Workloads that are neither are never
  looked up in Git.
- **CTL-8** The `ImageUpdateAutomation` for a source is created only after at
  least one marker for it is confirmed present, so automation never runs
  against a repository with nothing to update.
- **CTL-9** A failure for one workload does not stop reconciliation of the
  others in the namespace.

## Status

- **CTL-10** Per-workload results (state, reasons, last commit) are kept in an
  in-memory status store read by the web layer, and each change of reason is
  emitted as a Kubernetes Event on the workload's object (`Warning` for
  refusals, `Normal` for commits).
- **CTL-11** After pushing a commit the controller requests a reconcile of the
  GitRepository by setting `reconcile.fluxcd.io/requestedAt`, so the change is
  picked up without waiting for the source interval.
- **CTL-15** A commit pushed by Flux gets the same request. When a managed
  `ImageUpdateAutomation` reports a `status.lastPushCommit` that its
  GitRepository does not hold, the controller requests a reconcile of that
  GitRepository, once per pushed commit. It does not ask when the
  GitRepository's artifact is that commit or was fetched after
  `status.lastPushTime`. The GitRepository asked is the one the workloads
  are applied from: the automation's `P/applied-from` annotation where it
  has one (FLX-10), its `spec.sourceRef` otherwise. An
  `ImageUpdateAutomation` flux-retro does not manage is left alone.

## StatefulSets, DaemonSets and CronJobs

- **CTL-21** StatefulSets, DaemonSets and CronJobs in a namespace are
  reconciled with its Deployments, by the same rules: objects (FLX-22), the
  marker and its guards (CTL-4 to CTL-7), the automation (CTL-8), status
  and events. Their status is kept under `<Kind>/<name>`, apart from a
  Deployment of the same name, whose status stays under its name alone.
  Events are recorded on the object. A commit names them: its subject says
  `statefulset`, `daemonset` or `cronjob <namespace>/<name>` (FLX-22), its
  body `Workload: <Kind> <namespace>/<name>`. Within a namespace workloads
  are taken by name, and among those of one name in the order Deployment,
  StatefulSet, DaemonSet, CronJob (DSC-19), so that the workload that
  decides a shared scanner's credentials (FLX-4) is the same at every
  reconcile. An object that an operator made (DSC-20) is reconciled like
  any workload without a source: scanned when tracked, never written.

## Charts and FluxInstances

- **CTL-16** Charts (DSC-10) and FluxInstances (DSC-12) in a namespace are
  reconciled with its Deployments, by the same rules: objects (FLX-18,
  FLX-19), the marker and its guards (CTL-4 to CTL-7), the automation
  (CTL-8), status and events, which are recorded on the OCIRepository or
  the FluxInstance. Their status is kept under `<Kind>/<name>`, apart from
  a pod workload of the same name. A commit names them: its subject says
  `chart <namespace>/<name>` or `Flux <namespace>/<name>`, its body
  `Workload: <Kind> <namespace>/<name>`. A namespace is also reconciled
  when an OCIRepository or a FluxInstance in it changes, when a HelmRelease
  that takes its chart from an OCIRepository in it changes, and when a
  Kustomization that applies one of them changes. A namespace with a
  FluxInstance is looked at again every ten minutes, since the operator's
  Event (FLX-19) is not watched. The kinds are watched only where the
  cluster serves them.

## Locking

- **CTL-12** A locked workload (ANN-16) is treated as not automated when
  markers are converged: markers recorded as present are removed, and no
  `ImageUpdateAutomation` is kept on its account. Its scanners remain, so the
  UI keeps showing what is available.

## Retrying

- **CTL-14** When a Git operation fails (clone, fetch, push, credentials) the
  failure is reported on the workload as `GitError` and the namespace is
  reconciled again after 30 seconds. A failed Git operation changes nothing
  in the cluster, so no watch event would otherwise retry it.

## Setup mode

- **CTL-13** flux-retro needs the API server to serve `Kustomization`,
  `GitRepository` and, at `image.toolkit.fluxcd.io/v1`, `ImageRepository`,
  `ImagePolicy` and `ImageUpdateAutomation`. If any is missing the controller
  does not start: the web layer runs alone, lists workloads without image
  data, and reports what is missing (WEB-15). When the missing kinds appear
  the process exits so that it is restarted with the controller running.
