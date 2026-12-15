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
  reconcile. A chart or FluxInstance that has failed (DSC-22) is treated
  the same way, and reported as `Failed` with its controller's message: a
  person or Flux's automation repairs it with a new version in Git, which
  the wait would hold back.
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
  refusals, `Normal` for commits). Each distinct message is an Event of its own,
  also where the reason is the same as before, so that the newest message
  is in `kubectl get events`. The same message again is not a new Event:
  it is counted on the one that carries it. They are core `v1` Events: the
  recorder for `events.k8s.io` folds a changed message into the first Event
  of its reason, which keeps the old message.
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
- **CTL-18** *The automation is woken.* When the controller records a
  marker as present (CTL-6) for a workload whose `ImageUpdateAutomation`
  existed before that reconcile, it asks image-automation-controller for a
  run of that automation by setting `reconcile.fluxcd.io/requestedAt` on
  it. The policy of a workload that was already tracked does not change
  when it is automated, so nothing else runs the automation before its
  interval. It asks once for each marker that becomes present, since the
  record is written once, and once for the automation however many markers
  are new in a reconcile. An automation that is created in the same
  reconcile is not asked: it runs when it is created. The controller asks,
  not the web layer, so that it happens with no page open and when the
  annotation was pushed to Git by hand. Failing to ask costs only the wait
  and does not fail the reconcile.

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
  in the cluster, so no watch event would otherwise retry it. A push
  refused by a branch rule is not such a failure (CTL-19).
- **CTL-19** *Refused by a branch rule.* A commit of the controller that
  the Git host refuses for the branch (GIT-19) is not a failed Git
  operation: the host is there, and it would refuse again. It is reported
  on the workload as `PushRefused`, with the host's words and what to do,
  and is not retried after 30 seconds. The same commit is held back for ten
  minutes, however often the namespace is reconciled in between, and then
  tried once more: nothing in the cluster says that the rule was removed.
  It is tried at once when Flux has applied another revision of the branch
  or the markers wanted for the workload have changed. Setup's verdict for
  the repository and branch is `refused`, as for a change made in the
  dashboard (WEB-23), because the refusal is remembered by the writer both
  share (GIT-21).

## Setup mode

- **CTL-13** flux-retro needs the API server to serve `Kustomization`,
  `GitRepository` and, at `image.toolkit.fluxcd.io/v1`, `ImageRepository`,
  `ImagePolicy` and `ImageUpdateAutomation`. If any is missing the controller
  does not start: the web layer runs alone, lists workloads without image
  data, and reports what is missing (WEB-15). When the missing kinds appear
  the process exits so that it is restarted with the controller running.
- **CTL-22** The controller watches `HelmRelease`, `OCIRepository` and
  `FluxInstance` only if the API server serves them when the process
  starts. While it runs, discovery is asked again every 15 seconds. When
  one of those kinds is served that was not at start, and two checks in a
  row agree, the process logs which kinds appeared and exits so that it is
  restarted watching them. A kind that stops being served does not cause a
  restart: only a kind missing at start can, so the restarted process does
  not restart again for it. A failed discovery counts as no change.

## Read-only

- **CTL-23** Started with `--read-only`, the process runs no controller,
  whatever the API server serves: nothing is reconciled, no Flux object is
  created, changed or deleted, no Event is recorded, no annotation is
  patched and no repository is cloned. The work directory is not prepared.
  The process does not exit when kinds appear (CTL-13, CTL-22), because it
  has no controller to restart with. The web layer runs alone, as a
  read-only one (WEB-29), and is given no Git writer, no reader of Secrets
  and no client in the place it writes from. The client it reads with is
  kept from writing by its permissions (DEP-18), not by its type. The store of findings (CTL-10) stays
  empty: findings are made by reconciling, and are kept in the process that
  reconciles. Who is let in is decided as for any other instance (AUTH-9,
  AUTH-10): `--read-only` loosens nothing.
