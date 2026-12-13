#!/usr/bin/env bash
# Prints the image tag for what CI is building (DEP-8, DEP-9, DEP-10).
#
#   a branch        ->  <branch>-<sha8>-<unix time>   main-1a2b3c4d-1797132276
#   a tag vX.Y.Z    ->  X.Y.Z                         v0.0.1 -> 0.0.1
#   a pull request  ->  pr-<number>-<sha8>-<unix time>, which is never pushed
#
# The branch form is Flux's sortable-tag convention
# (https://fluxcd.io/flux/guides/sortable-image-tags/): the branch says where
# the image came from, the commit says what is in it, and the timestamp makes
# the newest build the highest number. An ImagePolicy selects it with
#
#   filterTags: {pattern: '^main-[a-f0-9]+-(?P<ts>[0-9]+)', extract: '$ts'}
#   policy:     {numerical: {order: asc}}
#
# A release is refused unless the chart is the same version, so that the chart
# at the tag installs the image built from it.
#
# Reads GITHUB_REF and GITHUB_SHA, as GitHub Actions sets them. BUILD_TIME
# overrides the clock and CHART the chart, for tests.
set -euo pipefail

ref=${GITHUB_REF:?GITHUB_REF is not set}
sha=${GITHUB_SHA:?GITHUB_SHA is not set}
chart=${CHART:-$(dirname "$0")/../../charts/flux-retro/Chart.yaml}

# <sha8>-<unix time>, the part of a tag that says which build it is.
build() {
  if ! [[ $sha =~ ^[a-f0-9]{40}$ ]]; then
    echo "GITHUB_SHA is not a commit id: $sha" >&2
    return 1
  fi
  echo "${sha::8}-${BUILD_TIME:-$(date +%s)}"
}

# The value of a top-level field of the chart, without its quotes.
chart_field() {
  sed -n "s/^$1:[[:space:]]*//p" "$chart" | tr -d "\"'" | tr -d '[:space:]'
}

case "$ref" in
  refs/tags/v*)
    version=${ref#refs/tags/v}
    # Releases are semver, so that semver policies can order them.
    if ! [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
      echo "tag ${ref#refs/tags/} is not vMAJOR.MINOR.PATCH[-PRERELEASE]" >&2
      exit 1
    fi
    for field in version appVersion; do
      got=$(chart_field "$field")
      if [[ $got != "$version" ]]; then
        echo "tag ${ref#refs/tags/} does not match the chart: $field is \"$got\" in $chart" >&2
        echo "set version and appVersion to $version, merge that, and tag the merged commit" >&2
        exit 1
      fi
    done
    echo "$version"
    ;;
  refs/heads/*)
    branch=${ref#refs/heads/}
    # A tag may hold only [A-Za-z0-9_.-]; a branch may hold more.
    branch=$(printf '%s' "$branch" | tr -c 'A-Za-z0-9_.' '-')
    build=$(build)
    echo "${branch}-${build}"
    ;;
  refs/pull/*/merge)
    number=${ref#refs/pull/}
    number=${number%/merge}
    if ! [[ $number =~ ^[0-9]+$ ]]; then
      echo "do not know how to tag an image for $ref" >&2
      exit 1
    fi
    build=$(build)
    echo "pr-${number}-${build}"
    ;;
  *)
    echo "do not know how to tag an image for $ref" >&2
    exit 1
    ;;
esac
