# flux-retro specification

flux-retro brings back the Flux v1 + Weave Cloud workflow on top of Flux v2:
annotate a workload, or the HelmRelease that renders it (or tick a checkbox
in a web UI), and the image automation
machinery — `ImageRepository`, `ImagePolicy`, `ImageUpdateAutomation`, and the
`# {"$imagepolicy": ...}` setter marker in Git — is produced for you.

This directory is the source of truth for behaviour. Code and tests follow it,
not the other way round. If the implementation needs to differ, the spec is
changed first.

| File | Area | ID prefix |
| --- | --- | --- |
| [01-annotations.md](01-annotations.md) | The annotation contract | `ANN` |
| [02-flux-objects.md](02-flux-objects.md) | Source discovery and generated Flux objects | `DSC`, `FLX` |
| [03-git-writeback.md](03-git-writeback.md) | Locating manifests, editing YAML, committing | `LOC`, `YML`, `GIT` |
| [04-controller.md](04-controller.md) | Reconciliation and its safety guards | `CTL` |
| [05-web.md](05-web.md) | HTTP API, OIDC login, authorization, UI | `WEB`, `AUTH`, `AUTHZ`, `UI` |
| [06-deployment.md](06-deployment.md) | Packaging, RBAC, pod security | `DEP` |

## Principles

1. **Git stays the source of truth.** flux-retro never patches a workload. Every
   user-visible change (an annotation, a marker, a tag) is a Git commit that
   Flux then applies. The only cluster objects it writes are the derived Flux
   image objects, which are a pure function of the annotations.
2. **The annotation is the API.** There is no flux-retro CRD. Deleting the
   annotation undoes everything flux-retro did, including in Git.
3. **Flux does the scanning and the updating.** flux-retro does not talk to
   container registries and does not bump tags on a schedule; it configures
   image-reflector-controller and image-automation-controller to do so.
4. **Fail safe, and say why.** When flux-retro cannot be certain which line of
   which file decides a container's tag, it writes nothing and reports a
   specific reason.
5. **Edits are surgical.** A commit made by flux-retro changes only the lines it
   means to change. No reformatting, no reordering, no lost comments.

## Workload states

| State | Annotation | What exists |
| --- | --- | --- |
| Untracked | none | nothing (unless `--scan-mode=all`) |
| Tracked | `automated: "false"` | `ImageRepository` + `ImagePolicy`; the UI shows the latest tag and offers "update now" |
| Automated | `automated: "true"` | the above + setter marker in Git + `ImageUpdateAutomation` |

## Architecture

One binary, `manager`, runs two things that share an informer cache:

```
                     ┌────────────────────── manager ───────────────────────┐
 Workloads ────────▶ │  controller  ──▶ ImageRepository / ImagePolicy /     │
 Kustomizations ───▶ │      │            ImageUpdateAutomation (cluster)    │
 GitRepositories ──▶ │      │                                               │
                     │      ▼                                               │
                     │   gitops.Writer ──▶ commit + push (markers,          │
                     │      ▲              annotations, tags)               │
                     │      │                                               │
 browser ── OIDC ──▶ │   web (API + embedded UI)                            │
                     └──────────────────────────────────────────────────────┘
```

Flux's own controllers close the loop: kustomize-controller applies the commit,
image-reflector-controller scans, image-automation-controller bumps the tag at
the marker.

## Non-goals (for now)

- Jobs, bare Pods, and workload kinds of other API groups (Argo Rollouts,
  Knative).
- Chart versions from a `HelmRepository` or `HelmChart`, and image tags
  that a `HelmRelease`'s values do not name (the chart's defaults,
  `valuesFrom`).
- Sources other than `GitRepository` with a branch ref (OCI, Bucket, tags).
- Pull-request write-back; commits go straight to the tracked branch.
- Git commit signing, GitHub App and cloud-provider Git authentication.
- Listing every tag in a registry. The UI offers what Flux reports.

## Requirement IDs and traceability

Each requirement is a list item that starts with a bold ID, for example
`- **ANN-1** ...`. Every ID must be cited by at least one test (a `Spec: ANN-1`
comment or the ID in a subtest name). `make spec-check` fails if a requirement
has no test or a test cites an ID that does not exist.
