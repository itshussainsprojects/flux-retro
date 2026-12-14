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

It takes about a quarter of an hour, and pulls images from ghcr.io and Docker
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
- A tag cut from a branch that is not `main`, as a release candidate may be,
  cannot read that branch's caches either. It starts from the closest cache
  `main` has, and compiles what the branch changed.

The two Go caches are saved once per `go.sum`: they hold compiled
dependencies, and flux-retro's own packages are compiled each time. A run
with a new `go.sum` starts from the newest cache it may read and saves its
own. GitHub
drops caches unused for a week, and the oldest once a repository holds more
than 10 GB.

## Making a release

Versions are `MAJOR.MINOR.PATCH`. The chart's `version` and `appVersion` are
always the same, and they are the release: the chart at tag `vX.Y.Z` installs
image `X.Y.Z`.

1. Open a pull request that sets `version` and `appVersion` in
   [Chart.yaml](../charts/flux-retro/Chart.yaml) to the new version.
   `make check` fails if the two differ.
2. Merge it. `main` publishes a canary of that commit.
3. Tag the merged commit and push the tag:

   ```bash
   git fetch origin
   git tag vX.Y.Z origin/main
   git push origin vX.Y.Z
   ```

4. CI runs the checks again and the end-to-end run, then builds and pushes
   the image `ghcr.io/kingdonb/flux-retro:X.Y.Z`, then the chart
   `oci://ghcr.io/kingdonb/flux-retro/chart` version `X.Y.Z`. Allow about
   half an hour.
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

CI refuses the tag, before building anything, when

- it is not `vMAJOR.MINOR.PATCH` (a pre-release such as `v1.2.3-rc.1` is
  allowed), or
- the chart at that commit has a different `version` or `appVersion`.

When that happens nothing was published, so the tag can be deleted
(`git push origin :refs/tags/vX.Y.Z`), the chart fixed on `main`, and the tag
made again. Once an image is published its tag is final: fix a bad release
with a new version.

If the end-to-end run fails, nothing was published either. When the commit
is at fault, delete the tag, fix `main` and tag again. When the run is at
fault (a registry that did not answer, for instance), run the failed job
again from the workflow run's page; the image and the chart follow it.

If the image is published and the chart job then fails, run the failed job
again from the workflow run's page. Only that job runs, so the image is not
touched.

### Release candidates

Every release from 0.1.0 on is tried on a real cluster first, as a
candidate: `vX.Y.Z-rc.N`. The release is the last candidate with its
version line changed. A candidate is made the same way as a release, with
two differences.

- It may be tagged on a pull request's branch, before anything merges: set
  `version` and `appVersion` to `X.Y.Z-rc.N` on the branch, push, and tag
  that commit. The next candidate is `rc.N+1`; a published one is final like
  any other version.
- Nobody gets it by accident. A semver range such as `>=0.0.1`, in Helm or
  in a Flux `OCIRepository` or `ImagePolicy`, does not select a pre-release;
  it has to be asked for by its exact version.

Before the release itself, set the chart back to `X.Y.Z`.

Between releases, the chart on `main` names the last release. To run `main`
itself, set `image.tag` to a canary tag, or let Flux follow the canaries; the
[README](../README.md#install) has the annotations.

### The packages

There are two packages on GHCR: `flux-retro`, the image, and
`flux-retro/chart`, the chart. Both are public, as the installation guide
assumes, and both are linked to this repository, whose workflow is what may
push to them.

## What a release does not include

- **No GitHub Release for a candidate**, or for a release before 0.2.0. The
  tag, the image and the chart are what is published for those.
- **No chart for `main`.** Canary images are published; a canary chart is
  not. To run `main`, install a released chart, or the chart from a checkout,
  with `image.tag` set to a canary.
