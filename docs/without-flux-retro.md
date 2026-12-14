# Doing it without flux-retro

Image update automation is part of Flux. flux-retro does not do it: it writes
down what Flux needs, and Flux does the rest. What it writes is three objects
and a comment on one line of YAML. This page shows them, so that you can
write them yourself, or remove flux-retro and keep what it made.

That is the better way. flux-retro is vibe coded, a prop: it shows that the
automation is useful before you know how it works. It is not a product to
depend on.

[Flux's image update guide](https://fluxcd.io/flux/guides/image-update/) is
the full account, and nothing here repeats it.

## What you need

- Flux's image-reflector-controller and image-automation-controller, which
  are optional parts of Flux:
  [Install Flux](https://fluxcd.io/flux/guides/image-update/#install-flux).
- A `GitRepository` whose key may push to the branch Flux applies from.

## The example

A Deployment `podinfo` in the namespace `default`, whose container `podinfod`
runs `ghcr.io/stefanprodan/podinfo:6.5.0`. Flux applies it from the
`GitRepository` `flux-system` in `flux-system`, branch `main`: what
`flux bootstrap` sets up.

Every manifest below is what flux-retro generates for it, less
[what it adds for itself](#what-flux-retro-adds). A test in this repository
holds the page to that.

## Track

Two objects. An `ImageRepository` has Flux list the tags of the image, and an
`ImagePolicy` chooses one.

```yaml
apiVersion: image.toolkit.fluxcd.io/v1
kind: ImageRepository
metadata:
  name: ghcr-io-stefanprodan-podinfo-a39829ff
  namespace: default
spec:
  image: ghcr.io/stefanprodan/podinfo
  interval: 5m0s
---
apiVersion: image.toolkit.fluxcd.io/v1
kind: ImagePolicy
metadata:
  name: podinfo-podinfod
  namespace: default
spec:
  imageRepositoryRef:
    name: ghcr-io-stefanprodan-podinfo-a39829ff
  policy:
    semver:
      range: ^6.0.0
```

`flux get image policy podinfo-podinfod -n default` shows the version chosen,
which the dashboard calls *latest*. Nothing changes yet.

The names are flux-retro's, and any will do. An image that is not public
needs `spec.secretRef`; flux-retro copies the Deployment's first image pull
secret there. The
[ImagePolicy reference](https://fluxcd.io/flux/components/image/imagepolicies/)
has the other ways to choose: by number, by alphabet, by a pattern in the
tag.

## Automate

One comment and a third object. The comment is the *marker*. It ends the line
that holds the version, and names the policy as `<namespace>:<name>`:

```yaml
          image: ghcr.io/stefanprodan/podinfo:6.5.0 # {"$imagepolicy": "default:podinfo-podinfod"}
```

The `ImageUpdateAutomation` has Flux write each policy's version onto the
lines marked for it, commit and push:

```yaml
apiVersion: image.toolkit.fluxcd.io/v1
kind: ImageUpdateAutomation
metadata:
  name: flux-retro-flux-system-flux-system
  namespace: default
spec:
  interval: 5m0s
  sourceRef:
    kind: GitRepository
    name: flux-system
    namespace: flux-system
  git:
    checkout:
      ref:
        branch: main
    commit:
      author:
        name: flux-retro
        email: flux-retro@users.noreply.github.com
      messageTemplate: |
        flux-retro: update images

        {{ range $_, $change := .Changed.Changes -}}
        - {{ $change.Setter }}: {{ $change.OldValue }} -> {{ $change.NewValue }}
        {{ end -}}
    push:
      branch: main
  update:
    strategy: Setters
```

One serves every marked line in the repository that names a policy in its
namespace. It commits straight to the branch Flux applies from; Flux's guide
shows how to
[push to another branch](https://fluxcd.io/flux/guides/image-update/#push-updates-to-a-different-branch)
and review first.

## The same in other files

The objects do not depend on the kind of file. The line does.

**A StatefulSet, a DaemonSet or a CronJob.** Nothing changes: the same two
objects, and the marker on the `image:` line of the container. A CronJob's
containers are further in, under `spec.jobTemplate.spec.template`.

**An image tag in the values of a HelmRelease.** The same two objects. The
line holds a tag and not a whole image, so the marker ends in `:tag`:

```yaml
    image:
      repository: ghcr.io/stefanprodan/podinfo
      tag: 6.5.0 # {"$imagepolicy": "default:podinfo-podinfod:tag"}
```

Where the values hold one string, `image: name:tag`, the marker is the one
without `:tag`.

**A chart version in an OCIRepository.** Flux lists a chart's versions as it
lists an image's tags. The image to scan is the chart's `spec.url` without
`oci://`, and the marker goes on `spec.ref.tag`:

```yaml
apiVersion: image.toolkit.fluxcd.io/v1
kind: ImageRepository
metadata:
  name: ghcr-io-stefanprodan-charts-podinfo-061e31b7
  namespace: default
spec:
  image: ghcr.io/stefanprodan/charts/podinfo
  interval: 5m0s
---
apiVersion: image.toolkit.fluxcd.io/v1
kind: ImagePolicy
metadata:
  name: podinfo.chart
  namespace: default
spec:
  imageRepositoryRef:
    name: ghcr-io-stefanprodan-charts-podinfo-061e31b7
  policy:
    semver:
      range: ^6.0.0
```

```yaml
  url: oci://ghcr.io/stefanprodan/charts/podinfo
  ref:
    tag: 6.5.0 # {"$imagepolicy": "default:podinfo.chart:tag"}
```

A chart that needs no commit for each upgrade needs none of this. With
`ref.semver: "6.x"` in place of the tag, Flux follows the range by itself
([OCIRepository reference](https://fluxcd.io/flux/components/source/ocirepositories/#reference)).

flux-retro does the same for the Flux version of a Flux Operator
`FluxInstance`, on `spec.distribution.version`. Flux's guide has
[markers for other files](https://fluxcd.io/flux/guides/image-update/#configure-image-update-for-custom-resources).

## Lock

A line without a marker is not changed. To lock, delete the comment and
commit; to unlock, put it back. flux-retro's lock does that and records who
and why in annotations, which a commit message does as well. The two objects
stay, so the policy goes on showing what is new.

To stop every update at once,
[suspend the automation](https://fluxcd.io/flux/guides/image-update/#suspend-automation):
`flux suspend image update flux-retro-flux-system-flux-system -n default`,
or `spec.suspend: true` in Git.

## Release a tag by hand

Change the tag on the line, commit, push. Flux applies it.

On a marked line the automation writes the policy's version back at its next
run, which is why flux-retro refuses this for an automated workload. To hold
such a line at a version, narrow the policy's range to it (`range: 6.5.0`):
[Revert image updates](https://fluxcd.io/flux/guides/image-update/#revert-image-updates).

## What flux-retro adds

For its own use. Flux needs none of it, and the manifests above leave it out.

- The label `app.kubernetes.io/managed-by: flux-retro` on all three objects,
  and `spec.policySelector` on the `ImageUpdateAutomation`, which limits it
  to policies with that label. Without a selector it serves every policy in
  its namespace.
- On each `ImagePolicy`, the annotations
  `image-automation.fluxcd.io/workload`,
  `image-automation.fluxcd.io/container` and
  `image-automation.fluxcd.io/marked`, and an owner reference to the
  workload, so that the policy is deleted with it.
- `spec.exclusionList` on the `ImageRepository`, to keep the tags of
  signatures out.
- A second policy where the range is not `*`: `podinfo-podinfod.newest`,
  with the range `*` and no marker. From it the dashboard shows that a newer
  version exists.
- Annotations on the workload in Git (`image-automation.fluxcd.io/automated`
  and others). Flux does not read them.

## Leaving

To remove flux-retro and keep the automation:

1. **Leave the annotations in Git, and untrack nothing.** Removing them is
   how a running flux-retro takes the automation away: it removes the
   markers and deletes its objects.
   [Uninstalling](install.md#uninstalling) has that way out.

2. **Uninstall it.**

   ```bash
   helm uninstall flux-retro --namespace flux-retro
   ```

   This removes nothing flux-retro made. The objects are not part of the Helm
   release and flux-retro does not own them; the markers are comments in
   your repository. Flux goes on as before.

3. **Put the objects in Git.** They are in the cluster and nowhere else, and
   each `ImagePolicy` is still owned by its workload. When the Deployment,
   StatefulSet, DaemonSet or CronJob, the `OCIRepository` or the
   `FluxInstance` is deleted, or deleted and made again, Kubernetes deletes the policy with it. flux-retro used to make it again. Now nothing
   does: the marker stays, nothing reports an error, and the line is no
   longer updated. So export them from each namespace that has any, and
   commit the files where a Flux `Kustomization` applies them:

   ```bash
   flux export image repository --all -n default > image-repositories.yaml
   flux export image policy --all -n default > image-policies.yaml
   flux export image update --all -n default > image-updates.yaml
   ```

   The export has no owner reference, and Flux makes again whatever goes
   missing. To keep the objects out of Git, take the owner reference off
   each policy instead:

   ```bash
   kubectl -n default patch imagepolicy podinfo-podinfod --type=json \
     -p '[{"op":"remove","path":"/metadata/ownerReferences"}]'
   ```

flux-retro's label, annotations and selector stay on the objects and do no
harm. The policies whose names end in `.newest` served the dashboard alone:
no line is marked for them, and they can be deleted or left out of the
export. Deleting a line from an exported file may not take it off the object,
since Flux did not put it there: check with `kubectl get -o yaml`, and
remove what remains with `kubectl`. Two things first:

- The automation finds its policies by the label. See that
  `spec.policySelector` is gone from the automation before you take the
  label off a policy.
- A flux-retro that is installed again takes every object with its label for
  its own, and reads the workloads' annotations to decide what should exist.
  With the annotations gone it does what untracking does. Keep the
  annotations or take the label off.

Three things change without it:

- **Commits are applied later.** flux-retro asked Flux to fetch each commit
  the automation pushed. Now one is applied when the `GitRepository` next
  fetches: at its `interval`, or at once with a
  [webhook receiver](https://fluxcd.io/flux/guides/webhook-receivers/).
- **A new marker waits for the automation's interval.** flux-retro asked
  the `ImageUpdateAutomation` for a run when a marker appeared on a line
  that was tracked already, because the policy had not changed and nothing
  else would wake it. Now that line is written at the automation's next
  `interval`, or at once with `flux reconcile image update <name>`.
- **An automated Flux version stops rising.** flux-retro kept the range of a
  `FluxInstance`'s policy, `<name>.flux`, no later than the newest Flux the
  installed Flux Operator ships, and raised it as the operator was upgraded.
  Nothing raises it now. Raise it yourself, or drop the marker and give the
  `FluxInstance` a range, `version: "2.x"`, which the operator follows by
  itself
  ([FluxInstance reference](https://fluxoperator.dev/docs/crd/fluxinstance/)).

## Everything else

[Flux's image update guide](https://fluxcd.io/flux/guides/image-update/)
covers private registries, cloud providers, digests, commit messages and
incidents. The API references are
[ImageRepository](https://fluxcd.io/flux/components/image/imagerepositories/),
[ImagePolicy](https://fluxcd.io/flux/components/image/imagepolicies/) and
[ImageUpdateAutomation](https://fluxcd.io/flux/components/image/imageupdateautomations/).
And there is a good deal more in
[Flux's documentation](https://fluxcd.io/flux/) than image automation.
