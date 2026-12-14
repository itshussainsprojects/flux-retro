# 01 — Annotation contract

Annotations are read from `metadata.annotations` of a pod workload (DSC-19),
or of what renders it (ANN-18). `P` is the annotation prefix, `image-automation.fluxcd.io` unless changed with
`--annotation-prefix`.

| Annotation | Values | Default |
| --- | --- | --- |
| `P/automated` | `"true"` \| `"false"` | absent = untracked |
| `P/policy` | policy expression | `semver:*` |
| `P/policy.<container>` | policy expression | falls back to `P/policy` |
| `P/filter`, `P/filter.<container>` | regular expression over tags | none |
| `P/extract`, `P/extract.<container>` | replacement template, e.g. `$ts` | none |
| `P/containers` | comma-separated container names | all regular containers |

## Tracking and automation

- **ANN-1** A workload is *tracked* when `P/automated` is present with the value
  `true` or `false`. It is *automated* only when the value is `true`.
- **ANN-2** Any other value of `P/automated` is an error. The workload is
  reported as invalid and flux-retro changes nothing for it — in particular it
  does not treat the workload as untracked and tear things down.
- **ANN-3** A workload without `P/automated` is untracked even if other `P/`
  annotations are present.

## Containers

- **ANN-4** With no `P/containers`, every container of the pod template
  (DSC-19) is selected. Init containers are not.
- **ANN-5** `P/containers` selects exactly the named containers; names may refer
  to regular or init containers. Whitespace around names is ignored.
- **ANN-6** A name in `P/containers` that matches no container is an error for
  that workload (ANN-2 handling).

## Policy expressions

- **ANN-7** `semver:<range>` selects the highest tag in the semver range.
  The range is required and passed through to Flux unchanged.
- **ANN-8** `numerical:asc`, `numerical:desc`, `alphabetical:asc`,
  `alphabetical:desc` select by ordering. The order may be omitted and defaults
  to `asc`.
- **ANN-9** `glob:<pattern>` and `regexp:<pattern>` (the Flux v1 spellings)
  restrict tags to those matching and pick the alphabetically last one.
  A glob is translated to an anchored regular expression where `*` matches any
  run of characters and every other character is literal.
- **ANN-10** `P/filter` adds a tag filter (`filterTags.pattern`) to any
  ordering policy and `P/extract` sets `filterTags.extract`. `P/extract`
  without a filter is an error. `P/filter` together with a `glob:` or
  `regexp:` policy is an error, as both define the filter.
- **ANN-11** The per-container form (`P/policy.<container>` and friends) wins
  over the workload-wide form for that container.
- **ANN-12** With no policy annotation the policy is `semver:*`, the latest
  stable release.
- **ANN-13** An unknown policy kind, an empty argument where one is required,
  an unknown order, or a filter that is not a valid regular expression is an
  error (ANN-2 handling).

## Flux v1 compatibility

Enabled with `--legacy-annotations`.

- **ANN-14** `fluxcd.io/automated` is read as `P/automated` and
  `fluxcd.io/tag.<container>` as `P/policy.<container>` when the modern
  annotation is absent. The modern annotation wins when both are present.
  flux-retro never writes the legacy annotations.

## Rendering

- **ANN-15** The set of annotations flux-retro writes for a requested state is
  minimal and deterministic: `P/automated` always; `P/policy` only when a
  policy other than the default is requested; nothing else is added and
  unrelated annotations are untouched. A request that names no policy leaves
  an existing `P/policy` as it is; a request that names the default policy
  removes the key. Untracking removes every `P/` annotation.

## Locking

- **ANN-16** `P/locked: "true"` locks a workload: neither automation nor a
  manual tag change may alter its images through flux-retro. `"false"` and an
  absent key mean unlocked; any other value is invalid (ANN-2). Locking is
  independent of tracking: `P/locked` alone does not make a workload tracked.
- **ANN-17** Locking writes `P/locked: "true"`, `P/locked_user` (who locked
  it) and, when a reason is given, `P/locked_msg`; without a reason an
  existing `P/locked_msg` is removed. Unlocking removes all three. The user
  and message are informational and never interpreted.

## Workloads rendered by a HelmRelease

- **ANN-18** For a pod workload that a HelmRelease renders (DSC-2) the
  annotations are the HelmRelease's: read from the HelmRelease in the
  cluster and written to its document in Git. Annotations on the rendered
  object are the chart's, are lost at the next upgrade, and are never
  read. They hold for every pod workload the release renders, of any kind,
  and a container name in them selects that container in each.

## Charts and FluxInstances

- **ANN-19** For a chart (DSC-10) and for a FluxInstance (DSC-12) the
  annotations are the object's own: those of the OCIRepository or of the
  FluxInstance, read in the cluster and written to its document in Git. The
  object has one version line, named `chart` for a chart and `flux` for a
  FluxInstance, and that name stands where a container's name does: in
  `P/containers`, and in the per-container forms of the policy annotations.
