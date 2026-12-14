# 03 — Git write-back

Three layers: the **locator** finds where in the repository a container's tag
is decided; the **editor** changes exactly that spot; the **repository** layer
clones, commits and pushes.

## Locator

Input: a read-only view of the repository tree, the resolved source (DSC-7) and
a workload (kind, namespace, name, container names). The kind is one of
DSC-19, or what LOC-12, LOC-17 and LOC-18 say. Output: the manifest document
that declares the workload and, per container, the *site* that decides its tag.

The locator follows the same graph kustomize-controller builds; it does not
grep the repository.

- **LOC-1** The walk starts at the Kustomization's `spec.path`. A path that
  escapes the repository root is refused.
- **LOC-2** A directory with a `kustomization.yaml`, `kustomization.yml` or
  `Kustomization` file is a kustomization: its `resources`, `bases` and
  `components` are followed — local files as manifests, local directories
  recursively. Remote entries (URLs) are skipped.
- **LOC-3** A start directory without a kustomization file is treated as Flux
  treats it: every `.yaml`/`.yml` file beneath it is a manifest, except that a
  subdirectory with its own kustomization file is walked as a kustomization.
- **LOC-4** A document matches the workload when it is of the workload's
  kind and of that kind's API version (`apps/v1`; `batch/v1` for a CronJob);
  when its name, after applying the `namePrefix`/`nameSuffix` of every
  kustomization on the way out and of the Flux Kustomization, equals the
  workload name; and when its namespace, as decided by the Flux
  `targetNamespace`, else the outermost kustomization `namespace`, else the
  document itself, equals the workload namespace. A namespace decided by
  nobody matches any workload namespace.
- **LOC-5** No matching document is `ManifestNotFound`. More than one is
  `AmbiguousManifest`, and names the candidates.
- **LOC-6** By default the site for a container is the scalar value of its
  `image` field in the matched document, found by container name under
  `containers` or `initContainers`.
- **LOC-7** A strategic-merge patch file (`patches[].path` or
  `patchesStrategicMerge`) on the way out that sets the container's `image`
  moves the site to that patch file's `image` field. A patch counts when it
  is for the workload's kind: by the `kind` of its target, or without a
  target by its own `kind`.
- **LOC-8** A kustomization `images` entry on the way out whose `name` equals
  the image name at that point moves the site to that entry's `newTag` when it
  has one (a tag-only site). An entry with `newName` changes the image name
  seen by outer kustomizations.
- **LOC-9** Situations where a marker cannot work are refused per container
  with a specific reason: an `images` entry that sets `newName` without
  `newTag` or sets `digest` (`ImageOverridden`); an inline or JSON6902 patch
  that sets the image (`UnsupportedPatch`); an image overridden by the Flux
  Kustomization's `spec.images` (`KustomizationImages`); an image containing
  `${` (`Substituted`); an image pinned by digest (`DigestPinned`). A patch
  counts for a workload as in LOC-7; a target that names no kind is for
  every kind.
- **LOC-19** For a CronJob the containers of LOC-6 and LOC-7 are those under
  `spec.jobTemplate.spec.template.spec`, in the document and in a
  strategic-merge patch. A JSON6902 patch that sets an image there is
  refused as in LOC-9; one on `/spec/template/spec`, where a CronJob has no
  containers, is not.
- **LOC-10** The site reports the image name and tag that Git currently
  produces, so callers can compare against the live workload (CTL-4).
- **LOC-11** The walk is bounded: it never revisits a directory on the current
  path (cycles), never descends more than 32 levels, and never follows a
  symbolic link out of the repository.

### Workloads rendered by a HelmRelease

The tag of a container that a chart renders is decided in the HelmRelease's
values. The locator is then given the HelmRelease as the workload (DSC-2),
and for each container the image it is running.

- **LOC-12** The document to find is the `HelmRelease` of the
  `helm.toolkit.fluxcd.io` group, in any version, matched by the HelmRelease's
  name and namespace as LOC-4 and LOC-5 match a pod workload. Its annotations
  are the ones reported for the workload.
- **LOC-13** A container's site is found in the document's `spec.values`,
  with what an overlay lays over them (DSC-18), by
  the image the container runs, never by the container's name. Mappings and
  sequences are searched at any depth for either of:
  - a mapping with a scalar `repository` and a scalar `tag`, whose
    `repository` (joined to `registry` with a `/` when the mapping has one)
    equals the running image name. A mapping without `registry` also matches
    when the running image name ends with `/` and its `repository`, for charts
    that put a registry in front. The site is the `tag` scalar, a tag-only
    site.
  - a scalar under a key `image` that holds `name:tag` with the running image
    name. The site is that scalar.
- **LOC-14** Exactly one place must match. More than one is `AmbiguousValues`
  and names the places. None is `ValuesImageNotFound`: the chart's defaults,
  or values from somewhere else (`spec.valuesFrom`), decide the image, and
  the message says how to hand it over: write the repository and the running
  tag into `spec.values`. A mapping that names the image and has no tag, or
  an empty one, is `ValuesTagUnset`.
- **LOC-15** Refused per container, as LOC-9 refuses for a manifest: a tag
  containing `${` (`Substituted`); a tag or image pinned by digest, in the
  value or in a `digest` key beside it (`DigestPinned`); a kustomize `images`
  entry for the image in the HelmRelease's `spec.postRenderers`
  (`PostRendered`); a patch on the way out that sets something under the
  HelmRelease's `spec.values` in a way that is not followed
  (`UnsupportedPatch`, DSC-18). Kustomize
  `images` entries and the Flux Kustomization's `spec.images` do not reach
  into values and are ignored.
- **LOC-16** The site reports the running image name and the tag the values
  hold (LOC-10), so a tag that Git and the cluster disagree on is caught by
  the same comparison as for a manifest (CTL-4).

### Charts and FluxInstances

- **LOC-17** For a chart (DSC-10) the document to find is the
  `OCIRepository` of that namespace and name, and its one site, named
  `chart`, is the scalar `spec.ref.tag`. The site is tag-only, and reports
  the chart's name (DSC-10) and that tag. A document with `spec.ref.digest`
  is refused with `DigestPinned`, one with `spec.ref.semver` with
  `FollowsRange`, one with no tag with `VersionUnset`; LOC-9 and LOC-10
  apply to the tag as they do to an image line.
- **LOC-18** For a FluxInstance (DSC-12) the document to find is the
  `FluxInstance` of that namespace and name, and its one site, named `flux`,
  is the scalar `spec.distribution.version`. It is tag-only and reports
  `<registry>/flux-manifests` and that version. A version that is not exact
  is refused with `FollowsRange`, a missing one with `VersionUnset`. Flux's
  releases are tagged with a leading `v` and a FluxInstance takes a version
  with or without it. The marker writes the tag as published, so a version
  written without the `v` gains it at the first automated commit.

## Editor

Operates on the bytes of one file, addressed by document index and a path of
mapping keys and sequence selectors.

- **YML-1** Setting a marker appends ` # <marker>` to the line holding the
  target scalar. Every other byte of the file is unchanged.
- **YML-2** Setting a marker where the same marker already exists is a no-op
  that returns the input unchanged.
- **YML-3** A marker for a *different* policy already on the line is someone
  else's automation: the edit is refused with `ForeignMarker`.
- **YML-4** An ordinary comment already on the line is preserved by moving it
  to its own line directly above, at the same indentation.
- **YML-5** Removing a marker deletes the marker comment and the whitespace
  before it, only when the marker references the expected policy. Absent
  marker: no-op. Foreign marker: left alone, no-op.
- **YML-6** Setting a scalar value replaces only the value's text, keeping the
  existing quoting style, and keeping any line comment (including a marker).
  A value that cannot be written plainly in a plain-style scalar is
  double-quoted.
- **YML-7** Setting a mapping entry replaces the value when the key exists;
  otherwise inserts a new line as the last entry of the mapping, indented
  like its siblings. When the mapping itself is absent it is created as the
  last entry of its parent (so a new `annotations:` lands after `name:` and
  `namespace:`), using the document's indentation step; a mapping that is
  `{}` or null is filled in place. Comments that trail a block are left with
  whatever follows them. Inserted values are always double-quoted strings.
- **YML-8** Removing a mapping entry deletes its line. Removing the last entry
  of a mapping also removes the mapping's own key. Absent key: no-op.
- **YML-9** Line endings (LF or CRLF), the presence or absence of a final
  newline, document separators, blank lines and all unrelated comments are
  preserved.
- **YML-10** Multi-document files are supported; only the addressed document
  is touched.
- **YML-11** Edits the editor cannot make surgically are refused, not
  approximated: a target inside a flow-style collection, a multi-line scalar,
  an alias, or a value not on the same line as its key (`UnsupportedYAML`).
- **YML-12** Every edit is verified before it is returned: the result is
  parsed again and must equal the original document tree with exactly the
  intended change applied. A mismatch is an internal error and nothing is
  written.

## Repository

- **GIT-1** Each (URL, branch) has one local clone under `--work-dir`,
  shallow and single-branch. Before use the remote head is compared with the
  clone and the clone is refreshed if they differ.
- **GIT-2** A change is expressed as a function over the working tree. It is
  applied, committed and pushed to the tracked branch; if nothing changed, no
  commit is made and the current head is returned.
- **GIT-3** If the push is rejected because the branch moved, the clone is
  refreshed and the change function re-applied to the new tree, up to three
  attempts. Change functions are therefore idempotent.
- **GIT-4** The committer is always the bot identity (`--git-author-name`,
  `--git-author-email`). The author is the bot for controller commits and the
  signed-in user for UI commits.
- **GIT-5** Commit messages have a one-line subject starting with
  `flux-retro: `, and a body naming the workload and, for UI commits, a
  `Requested-by:` trailer.
- **GIT-6** Operations on one clone are serialised. Operations on different
  clones run concurrently.
- **GIT-7** Authentication uses the credentials of DSC-6. HTTPS and SSH URLs
  are supported; `file://` URLs are accepted for tests. Credentials are never
  written to disk or logged.
- **GIT-8** File access inside the clone is confined to the clone: paths and
  symbolic links that lead outside are refused.

## Workload operations

Built from the three layers; each is one commit.

- **GIT-9** *Ensure markers*: for each selected container whose site was
  located, set the marker (automated) or remove it (not automated).
- **GIT-10** *Set automation* (UI): write the annotations of ANN-15 into the
  matched manifest document and set or remove the markers, in the same commit.
- **GIT-11** *Set tag* (UI): replace the tag at the container's site with the
  requested tag — the tag part of a full image reference, or the whole value of
  a tag-only site. Tags are validated against `[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}`.
- **GIT-12** An operation in which any targeted container cannot be located or
  edited makes no commit at all and returns every reason.
- **GIT-13** *Dry run.* Every operation can be planned without committing. The
  plan reports the same problems the real operation would and, when there are
  none, each file that would change as removed and added lines with their line
  numbers.
- **GIT-14** *Release many.* Tag changes for several workloads declared in the
  same repository and branch land in a single commit whose body names every
  workload — or, if any of them is refused, not at all. A refusal names the
  workload it is about as `<namespace>/<name>`, and a StatefulSet, DaemonSet
  or CronJob as `<namespace>/<Kind>/<name>`, apart from a Deployment of the
  same name in the same change.
- **GIT-15** *Set lock* (UI): write the annotations of ANN-17 into the matched
  manifest document. Locking removes the workload's markers in the same
  commit; unlocking an automated workload sets them again, under the guard of
  CTL-4.
- **GIT-18** *Hand an image to its chart* (UI): for a container of a
  pod workload that a HelmRelease renders, remove the `tag` entry of its
  tag-only site in the values (LOC-13), marker and all, in the same commit
  as the rest of the operation. The `repository` beside it stays. Where the
  values name the image without a tag (`ValuesTagUnset`) or do not name it
  (`ValuesImageNotFound`) there is nothing to remove and nothing is refused.
  A site that is one `image: name:tag` string has no line of its own for
  the tag and is refused with `ValuesTagNotSeparate`; a tag in a patch
  that stands over another one is refused as DSC-18 says; any other reason
  the site cannot be found refuses as in GIT-12.

## Reading

- **GIT-16** *Log.* The most recent commits of a branch (SHA, subject, body,
  author, time) can be read without touching the working clone.
- **GIT-17** *Push check.* Whether a repository's credentials may push is
  determined without pushing anything, by opening the receiving side of the
  transport. A refusal is reported as "cannot push" with the server's reason.
  The check is of credentials only: a rule on the branch shows at the first
  push (GIT-19).
- **GIT-19** *Refused by a branch rule.* A push that the Git host turns
  down for the branch after accepting the credentials (a protected branch,
  a ruleset, a declining hook) is told apart from every other failure. It
  is not retried. Its message carries what the host said, in the host's own
  words, names the branch, and says what to do: image automation commits
  straight to the branch Flux deploys from, so the rule is to be removed for
  that branch or the pushing key exempted from it. A push that failed
  because the branch moved is not such a refusal and is retried (GIT-3).
  Control characters in what the host said are left out, here and in the
  reason of the push check (GIT-17): GitHub puts a NUL in front of
  "error:". A tab becomes a space. The words are otherwise the host's.
- **GIT-21** *The last refusal is remembered.* The writer remembers, for
  each repository and branch, the last push that was refused by a branch
  rule (GIT-19): when, and what the host said. It forgets it when a push to
  that repository and branch goes through. The controller and the web layer
  commit with one writer, so the record is the same whoever asked for the
  commit.
- **GIT-20** *How long it took.* A change reports how long its three parts
  took: bringing the clone to the head of the branch, working out and
  writing the files, and committing and pushing. Every attempt is counted
  (GIT-3). A change that writes nothing reports no push.
