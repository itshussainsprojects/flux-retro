#!/usr/bin/env bash
# Refuses a release tag unless main has already built and passed its commit
# (DEP-17; docs/releasing.md).
#
# A release is tagged on a commit of main after main's own run of this
# workflow has finished, so that what is released is what main tested and
# published as a canary, and the tag does not race main's build. The run on
# main is found by the commit: a run of ci.yaml, started by a push to main,
# for exactly this commit. A commit that main never built (one from a pull
# request's branch, or one in the middle of a merge) has none, and is refused.
#
#   main passed it             ->  prints the run, exits 0
#   main is still building it  ->  refused; run the failed job again later
#   main cancelled it          ->  refused; tag the newer commit main ran
#   main failed it             ->  refused
#   main never built it        ->  refused
#
# Reads GITHUB_REPOSITORY and GITHUB_SHA, as GitHub Actions sets them, and
# asks the API with gh, which needs GH_TOKEN and the permission actions: read.
# RUNS names a file holding the API's answer instead, for tests.
set -euo pipefail

sha=${GITHUB_SHA:?GITHUB_SHA is not set}
if ! [[ $sha =~ ^[a-f0-9]{40}$ ]]; then
  echo "GITHUB_SHA is not a commit id: $sha" >&2
  exit 1
fi

if [[ -n ${RUNS:-} ]]; then
  runs=$(cat "$RUNS")
else
  repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is not set}
  runs=$(gh api "repos/$repo/actions/workflows/ci.yaml/runs?branch=main&event=push&head_sha=$sha")
fi

# One line per run of main for this commit: its status, its conclusion, its
# page.
lines=$(jq -r --arg sha "$sha" '
  .workflow_runs[]
  | select(.head_sha == $sha and .head_branch == "main" and .event == "push")
  | "\(.status) \(.conclusion // "none") \(.html_url)"' <<<"$runs")

if [[ -z $lines ]]; then
  echo "main never built ${sha::8}: tag a commit of main, after main's CI has passed it" >&2
  exit 1
fi

passed=$(awk '$1 == "completed" && $2 == "success" { print $3; exit }' <<<"$lines")
if [[ -n $passed ]]; then
  echo "main passed ${sha::8}: $passed"
  exit 0
fi

running=$(awk '$1 != "completed" { print $3; exit }' <<<"$lines")
if [[ -n $running ]]; then
  echo "main is still building ${sha::8}: $running" >&2
  echo "when it has passed, run this job again from the tag's run" >&2
  exit 1
fi

if ! awk '$2 != "cancelled" { found = 1 } END { exit !found }' <<<"$lines"; then
  # Runs on main go one at a time, and a waiting run is cancelled when a
  # newer push queues behind it. Running it again would publish an older
  # commit as the newest canary.
  echo "main cancelled its run for ${sha::8}, for a newer push:" >&2
  awk '{ print "  " $3 }' <<<"$lines" >&2
  echo "tag the newer commit of main once main has passed it; do not run the cancelled run again" >&2
  exit 1
fi

echo "main did not pass ${sha::8}:" >&2
awk '{ print "  " $2 ": " $3 }' <<<"$lines" >&2
echo "fix main, then tag the commit that passes" >&2
exit 1
