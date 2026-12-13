# Building and releasing

One workflow, [ci.yaml](../.github/workflows/ci.yaml), does everything, so
the image that is published is the image that was tested.

## What CI builds

| When | Checks | Image | Pushed as |
| --- | --- | --- | --- |
| a pull request | yes | built for `linux/amd64` and `linux/arm64`, and started once | nothing is pushed |
| a commit on `main` | yes | the same | `ghcr.io/kingdonb/flux-retro:main-<sha8>-<unix time>`, the canary |
| a tag `vX.Y.Z` | yes | the same | `ghcr.io/kingdonb/flux-retro:X.Y.Z`, a release |

The checks are `make check` (formatting, vet, every requirement in
[docs/spec](spec/README.md) cited by a test, and all tests), `make helm-lint`
and `make build`. The image job waits for them, so nothing is built from a
commit that fails.

"Started once" means `docker run <image> --help`: enough to know that the
binary runs in the final image, as its non-root user, before anything is
pushed.

Tags are never moved. There is no `latest`. Every build of `main` gets a tag
of its own, and running a release again fails rather than replace it.

A pull request's image is named `pr-<number>-<sha8>-<unix time>`. It is never
pushed; the name is there so that a build log says what it built.

## What is cached

| Cache | What it saves | Kept by |
| --- | --- | --- |
| Go modules and build cache, for the checks | downloading and compiling dependencies in `make check` and `make build` | `actions/setup-go`, one per `go.sum` |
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

The two Go caches are saved once per `go.sum`: they hold compiled
dependencies, and flux-retro's own packages are compiled each time. GitHub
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
   git tag v0.0.1 origin/main
   git push origin v0.0.1
   ```

4. CI runs the checks again, builds, and pushes
   `ghcr.io/kingdonb/flux-retro:0.0.1`.

CI refuses the tag, before building anything, when

- it is not `vMAJOR.MINOR.PATCH` (a pre-release such as `v1.2.3-rc.1` is
  allowed), or
- the chart at that commit has a different `version` or `appVersion`.

When that happens nothing was published, so the tag can be deleted
(`git push origin :refs/tags/v0.0.1`), the chart fixed on `main`, and the tag
made again. Once an image is published its tag is final: fix a bad release
with a new version.

Between releases, the chart on `main` names the last release. To run `main`
itself, set `image.tag` to a canary tag, or let Flux follow the canaries; the
[README](../README.md#install) has the annotations.

### The first release

The chart already says `0.0.1`, so the first release is steps 3 and 4.

The first image pushed creates the package
`ghcr.io/kingdonb/flux-retro`. Check once that it is public, as the chart
and the README assume: `docker pull` it from a machine that is not logged in
to `ghcr.io`, or look at the package's settings on GitHub and change its
visibility there.

## What a release does not include

- **The chart is not published to a registry.** Install it from a checkout of
  the release tag: `git checkout v0.0.1 && helm install flux-retro ./charts/flux-retro …`.
- **No GitHub Release is created.** The Git tag and the image are the release.
