# Building and releasing

One workflow, [ci.yaml](../.github/workflows/ci.yaml), does everything, so
the image that is published is the image that was tested.

## What CI builds

| When | Checks | End-to-end run | Image and chart | Published |
| --- | --- | --- | --- | --- |
| a pull request | yes | no | the image is built for `linux/amd64` and `linux/arm64` and started once; the chart is packaged and installed from a registry | nothing |
| a commit on `main` | yes | no | the same | the image, as `ghcr.io/kingdonb/flux-retro:main-<sha8>-<unix time>`: the canary |
| a tag `vX.Y.Z` or `vX.Y.Z-rc.N` | yes | yes, before the image | the same | the image, as `ghcr.io/kingdonb/flux-retro:X.Y.Z`, then the chart, as `oci://ghcr.io/kingdonb/flux-retro/chart` version `X.Y.Z`: a release |
| started by hand, on any branch | yes | yes | not built | nothing |

The checks are `make check` (formatting, vet, every requirement in
[docs/spec](spec/README.md) cited by a test, and all tests), `make helm-lint`
and `make build`. The image job waits for them, and the chart job waits for
the image, so nothing is built from a commit that fails and a published chart
never names an image that is not there.

The end-to-end run is the `e2e` job: [run.sh](../hack/e2e/run.sh), the same
script as `make e2e`, on `ubuntu-latest`. It creates a kind cluster, installs
Flux, runs Gitea in the cluster as the Git server, builds the image from the
commit, installs flux-retro from the chart, and walks the whole story through
the API: the setup guide, automate, the update that Flux's automation pushes,
a tag picked by hand, lock, release, untrack, an annotation pushed to Git,
a HelmRelease whose image tag is automated and which is then moved to its
chart, and a StatefulSet, a DaemonSet and a CronJob tracked together in one
commit and automated. Each of the three is followed until its change is live
by its kind's own rule; the CronJob's ends once it holds the version, and no
run is waited for. It proves that the commit installs and works against real
Flux, which the checks cannot. It builds its own image and pushes nothing.

It takes about eight minutes, and pulls images from ghcr.io and Docker
Hub, so it does not run for a pull request or on `main`. The job is stopped
after 45 minutes. On a tag the image job waits for it, and the chart job for
the image, so a release or a candidate cannot be published from a commit that
fails it. When it fails, the script prints what flux-retro reports for each
workload, its events and its log, and the state of the Flux objects; all of
it is in the job's log. Nothing is uploaded.

To run it for a branch before tagging, start the workflow by hand: "Run
workflow" on the workflow's page, or `gh workflow run ci.yaml --ref <branch>`.
A run started by hand runs the checks and the end-to-end run, and builds and
publishes nothing. It does not wait for, cancel or replace a run that a
push to the same branch started. The workflow has to be on the default branch
before GitHub offers this.

The flux CLI in the job is pinned in the workflow, as the action's tag and as
its `version`; the script installs the controllers of that version. kind,
kubectl, Helm and jq are the ones on the runner; the job prints the version
of each before it starts.

Sign-in has an end-to-end run of its own, `make e2e-oidc`
([oidc.sh](../hack/e2e/oidc.sh)). CI does not run it. Run it by hand before
a release that changes sign-in.

"Started once" means `docker run <image> --help`: enough to know that the
binary runs in the final image, as its non-root user, before anything is
pushed.

"Installed from a registry" means the chart is pushed to a throwaway registry
inside the job, pulled back with Helm under the name it is published as, and
rendered. Helm names what it pushes after the chart, which would be
`…/flux-retro/flux-retro`; the chart is published next to the image as
`…/flux-retro/chart` instead, so [chart.sh](../hack/ci/chart.sh) copies it
there, byte for byte, and proves on every run that Helm installs it from that
name.

Tags are never moved. There is no `latest`. Every build of `main` gets a tag
of its own, and running a release again fails rather than replace an image or
a chart.

A pull request's image is named `pr-<number>-<sha8>-<unix time>`. It is never
pushed; the name is there so that a build log says what it built.

## What is cached

| Cache | What it saves | Kept by |
| --- | --- | --- |
| Go modules and build cache, for the checks | downloading and compiling dependencies in `make check` and `make build` | `actions/cache`, one per `go.sum` |
| BuildKit layers | any Dockerfile step whose inputs did not change | `cache-to: type=gha,mode=max` |
| Go modules and build cache, inside the image build | compiling everything again when only some source changed | `actions/cache` and the cache mounts in the [Dockerfile](../Dockerfile), one per `go.sum` |

The third matters most. Almost every commit changes source, which invalidates
the layer that compiles; without the Go build cache that step would compile
every dependency for both platforms each time.

GitHub decides who can read a cache:

- A run reads caches written on **its own branch** and on **`main`**. It
  writes to its own branch.
- So the second push to a pull request is faster than the first, whatever
  `main` has.
- A new pull request starts from the caches of `main`. Until `main` has been
  built once, with this workflow, a new pull request starts cold.
- A release tag reads the caches of `main`, so a tag on a commit that `main`
  already built is quick.
- A tag saves nothing. No other run can read what a tag saved: not the next
  tag, and not the branch it was cut from.
- A release tag is always on a commit that `main` has built, so its
  build starts from what `main` saved for that commit.

The two Go caches are saved once per `go.sum`: they hold compiled
dependencies, and flux-retro's own packages are compiled each time. A run
with a new `go.sum` starts from the newest cache it may read and saves its
own. GitHub
drops caches unused for a week, and the oldest once a repository holds more
than 10 GB.

## How work reaches `main`

`main` can always be released as a patch. That decides what merges when.

- **A bug fix** merges when it is ready, and goes out as the next patch of
  the series that has the bug: 0.3.1, 0.3.2. It does not wait for the next
  minor release.
- **A feature, or a change that breaks something**, is a pull request of its
  own, and merges only when its minor release is due. Until then it waits,
  checked by its pull request's CI and rebased as `main` moves. Two features
  are two pull requests.
- **Docs, tests, and CI** merge when they are ready, like a fix.

When a minor release is due, its pull requests merge one at a time, each
after the one before it has passed on `main`; then the candidates are
tagged. A branch such as `release/0.4` is made only if a release needs many
merges that each wait on review, or if a fix is needed for a series that
`main` has moved past; it starts from that series' last tag.

Everything that merges is running on the test cluster minutes later
(see [Running `main` on a cluster](#running-main-on-a-cluster)), which is
where a merge is seen working before it is released.

## Making a release

Versions are `MAJOR.MINOR.PATCH`. The chart's `version` and `appVersion` are
always the same, and they are the release: the chart at tag `vX.Y.Z` installs
image `X.Y.Z`.

1. Open a pull request that sets `version` and `appVersion` in
   [Chart.yaml](../charts/flux-retro/Chart.yaml) to the new version.
   `make check` fails if the two differ.
2. Merge it, and **wait for `main`'s run of the workflow to pass**. It
   publishes a canary of that commit. Do not tag before it has finished: CI
   refuses the tag.
3. Tag the merged commit and push the tag:

   ```bash
   git fetch origin
   git tag vX.Y.Z origin/main
   git push origin vX.Y.Z
   ```

4. CI checks that `main` passed this commit, runs the checks again and the
   end-to-end run, then builds and pushes the image
   `ghcr.io/kingdonb/flux-retro:X.Y.Z`, then the chart
   `oci://ghcr.io/kingdonb/flux-retro/chart` version `X.Y.Z`. Allow about ten
   minutes, eight of them the end-to-end run.
5. Check it the way a user would:

   ```bash
   helm show chart oci://ghcr.io/kingdonb/flux-retro/chart --version X.Y.Z
   ```

6. Write the GitHub Release for the tag by hand: the "vibe coded" label,
   what the release adds, how to upgrade to it, and a link to the Roadmap's
   section on how it was checked. CI does not make it, and candidates get
   none.

   ```bash
   gh release create vX.Y.Z --title 'flux-retro X.Y.Z: <theme>' --notes-file notes.md
   ```

The end-to-end run is on the tag on purpose. A pull request's checks should
be enough that nobody worries a release is at risk; the end-to-end run is the
last safeguard, for what is too slow to check on every change and must not
break. It costs a release about ten minutes, and a release is the only thing
that pays it. Speed comes from the other side: a merge is running on the test
cluster within minutes, without a release.

CI refuses the tag, before building anything, when

- it is not `vMAJOR.MINOR.PATCH` (a pre-release such as `v1.2.3-rc.1` is
  allowed),
- the chart at that commit has a different `version` or `appVersion`, or
- `main` did not build and pass that commit: the commit is not one `main`
  was pushed to (a commit on a pull request's branch, for instance), or
  `main`'s run for it is still going, failed, or was cancelled because a
  newer push queued behind it.
  [tag-from-main.sh](../hack/ci/tag-from-main.sh) asks GitHub for `main`'s
  runs of the commit and says which.

When that happens nothing was published. If `main` was only still building,
run the failed job again from the tag's run once `main` has passed; nothing
else has to change. If `main` cancelled its run for a newer push, delete the
tag and tag that newer commit once it has passed; do not run the cancelled
run again, which would publish an older commit as the newest canary.
Otherwise delete the tag
(`git push origin :refs/tags/vX.Y.Z`), fix `main`, and tag the commit that
passes. Once an image is published its tag is final: fix a bad release with
a new version.

GitHub can be asked to enforce some of this as well; see
[What GitHub enforces](#what-github-enforces).

If the end-to-end run fails, nothing was published either. When the commit
is at fault, delete the tag, fix `main` and tag again. When the run is at
fault (a registry that did not answer, for instance), run the failed job
again from the workflow run's page; the image and the chart follow it.

If the image is published and the chart job then fails, run the failed job
again from the workflow run's page. Only that job runs, so the image is not
touched.

### Release candidates

Every minor release from 0.1.0 on is tried on a real cluster first, as a
candidate: `vX.Y.Z-rc.N`. The release is the last candidate with its
version line changed. A candidate is made the same way as a release:
a pull request sets the chart to `X.Y.Z-rc.N`, it merges, `main` passes it,
and that commit is tagged. A fix found in a candidate merges to `main` and
makes the next one, `rc.N+1`. A published candidate is final like any other
version.

Nobody gets a candidate by accident. A semver range such as `>=0.0.1`, in
Helm or in a Flux `OCIRepository` or `ImagePolicy`, does not select a
pre-release; it has to be asked for by its exact version, or with a range
that allows pre-releases, such as `semver:0.x-0`.

Before the release itself, set the chart back to `X.Y.Z`. A patch release
may skip the candidate when its fixes have run on the test cluster from
`main`: the release is built from the same source.

Between releases, the chart on `main` names the last release. To run `main`
itself, see the next section.

### The packages

There are two packages on GHCR: `flux-retro`, the image, and
`flux-retro/chart`, the chart. Both are public, as the installation guide
assumes, and both are linked to this repository, whose workflow is what may
push to them.

## Running `main` on a cluster

A cluster that should show what was merged, minutes after it merged, follows
the canaries instead of the releases. That is a staging cluster: fast, and
never where a release is decided. The test cluster runs this way.

Install a released chart and let Flux move the image tag to each new build
of `main`. With flux-retro's own annotations on its HelmRelease:

```yaml
metadata:
  annotations:
    image-automation.fluxcd.io/automated: "true"
    image-automation.fluxcd.io/policy: numerical:asc
    image-automation.fluxcd.io/filter: '^main-[a-f0-9]+-(?P<ts>[0-9]+)'
    image-automation.fluxcd.io/extract: '$ts'
spec:
  values:
    image:
      repository: ghcr.io/kingdonb/flux-retro
      tag: main-c19e093b-1797297038
```

The filter keeps only tags built from `main` and captures the number at the
end, the build's time, under the name `ts` (`(?P<name>…)` is a named group);
`extract` makes that number what is compared, and `numerical:asc` picks the
highest. The commit in the middle says what is in the image but is not
compared: commit ids do not sort. flux-retro automates an image in a
HelmRelease's values only when `repository` and `tag` are written there
together. The first time, set `tag` to any canary;
flux-retro adds the marker, and Flux's image automation keeps the line
current.

Keep the chart itself on a release: stop automating its OCIRepository and
pin it to the last release. The chart on `main` is not published, and a
chart from one release with an image from a later `main` works only while
the chart has what the image needs. When a release changes the chart (its
ClusterRole, for instance, as 0.3.0 did), pin the chart to that release
before the canaries that need it arrive.

How long it takes, from the merge: `main`'s run builds and publishes the
image (3 to 7 minutes); the ImageRepository finds it at its next scan (the
chart's `scanInterval`, 5 minutes unless set); the ImageUpdateAutomation
commits the new tag; and the HelmRelease upgrades once its GitRepository has
fetched that commit, at the GitRepository's own interval. Measured once on the
test cluster: 6 minutes 20 seconds from the merge to a ready pod, of which
the build was under 3 minutes, the wait for the next scan over 3, and
everything after the scan 18 seconds.

The scan is the part that waits. A shorter `scanInterval` makes it quicker,
and asks the registry more often. A webhook takes it away: GitHub can call a
Flux [Receiver](https://fluxcd.io/flux/guides/webhook-receivers/) when a
package is published, and the Receiver has the ImageRepository scanned at
once. flux-retro does not set that up. It is a few objects on the cluster
and a webhook on the repository, and it is worth having only for a workload
that is being developed, on the cluster it is developed on; everywhere else
the interval is enough. The Receiver for flux-retro's own objects selects
them by label:

```yaml
apiVersion: notification.toolkit.fluxcd.io/v1
kind: Receiver
metadata:
  name: flux-retro-images
  namespace: flux-retro
spec:
  type: github
  events: ["ping", "package", "registry_package"]
  secretRef:
    name: flux-retro-webhook-token
  resources:
    - apiVersion: image.toolkit.fluxcd.io/v1
      kind: ImageRepository
      name: "*"
      matchLabels:
        app.kubernetes.io/managed-by: flux-retro
```

The Secret's `token` is the webhook's secret on GitHub, and the webhook's
address is the cluster's, followed by the Receiver's
`status.webhookPath`. The Receiver has to be reachable from GitHub, which is
a decision about the cluster and not about flux-retro.

To go back to releases, remove the four annotations, set `tag` back to a
release or delete it so the chart's own version is used, and pin or
automate the chart again.

## What GitHub enforces

Less than the rule asks. A tag ruleset, which a public repository on the
free plan can have, can stop anyone not on its bypass list from creating,
moving or deleting `v*` tags. Nothing in GitHub's documentation lets a ruleset
require that a tagged commit is on `main`, or that a run on `main` passed it,
when the tag is pushed. (Rulesets replaced "protected tags" in 2024.)

So the rule is kept in two places: here, and in the tag's own run, which
refuses the tag before the end-to-end run and before anything is published.
A tag that is refused is a tag pushed too early, not a release. This
repository has no tag ruleset; with one maintainer, it would only list who
may already push.

## What a release does not include

- **No GitHub Release for a candidate**, or for a release before 0.2.0. The
  tag, the image and the chart are what is published for those.
- **No chart for `main`.** Canary images are published; a canary chart is
  not. To run `main`, install a released chart with `image.tag` set to a
  canary, as [above](#running-main-on-a-cluster).
