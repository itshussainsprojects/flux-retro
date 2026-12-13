#!/usr/bin/env bash
# Packages the chart, proves that it installs from the name it is published
# under, and publishes it when asked to (DEP-11).
#
#   hack/ci/chart.sh <registry>              package and test; push nothing
#   PUBLISH=1 hack/ci/chart.sh <registry>    the same, then push
#
# <registry> is a throwaway registry, as host:port over plain HTTP. The chart
# goes to oci://$CHART_REPOSITORY (ghcr.io/kingdonb/flux-retro/chart unless
# set), with the chart's version as its tag.
#
# Helm names what it pushes after the chart: oci://<host>/<path>/flux-retro.
# The chart is published next to the image instead, as <image>/chart. So Helm
# pushes it to the throwaway registry, and it is copied from there, byte for
# byte, under the name it is published as. Before anything is published, Helm
# pulls it by that name and renders it, which is what a user will do.
#
# CHART_REPOSITORY_TLS=false publishes over plain HTTP, to try this script
# against a second throwaway registry.
set -euo pipefail

staging=${1:?usage: chart.sh <registry host:port>}
repository=${CHART_REPOSITORY:-ghcr.io/kingdonb/flux-retro/chart}
tls=${CHART_REPOSITORY_TLS:-true}
chart=$(dirname "$0")/../../charts/flux-retro

version=$(helm show chart "$chart" | sed -n 's/^version:[[:space:]]*//p' | tr -d "\"'")
if ! [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "chart version \"$version\" is not MAJOR.MINOR.PATCH[-PRERELEASE]" >&2
  exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The name in the throwaway registry is the published name without its host.
local_repository=$staging/${repository#*/}

helm package "$chart" --destination "$work" >/dev/null
helm push "$work/flux-retro-$version.tgz" "oci://$staging/helm-push" --plain-http >/dev/null 2>&1 || {
  echo "helm push to $staging failed" >&2
  exit 1
}
skopeo copy --quiet --preserve-digests --src-tls-verify=false --dest-tls-verify=false \
  "docker://$staging/helm-push/flux-retro:$version" "docker://$local_repository:$version"

mkdir "$work/pulled"
helm pull "oci://$local_repository" --version "$version" --plain-http --destination "$work/pulled" >/dev/null
rendered=$(helm template flux-retro "$work"/pulled/*.tgz --namespace flux-retro --set insecureNoAuth=true)
# The chart installs the image of the same version (DEP-10).
if ! grep -q "image: \"[^\"]*:$version\"" <<<"$rendered"; then
  echo "the chart pulled from $local_repository does not install an image tagged $version" >&2
  exit 1
fi
echo "chart $version installs from oci://$local_repository" >&2

if [[ ${PUBLISH:-} != 1 ]]; then
  echo "not publishing" >&2
  exit 0
fi

# Tags are never moved (DEP-8). --raw: only ask whether the tag exists.
if skopeo inspect --raw --tls-verify="$tls" "docker://$repository:$version" >/dev/null 2>&1; then
  echo "$repository:$version is already published, and tags are never moved. Release a new version instead." >&2
  exit 1
fi
skopeo copy --quiet --preserve-digests --src-tls-verify=false --dest-tls-verify="$tls" \
  "docker://$local_repository:$version" "docker://$repository:$version"
echo "$repository:$version"
