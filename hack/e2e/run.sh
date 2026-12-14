#!/usr/bin/env bash
# End-to-end test against real Flux.
#
# Creates its own kind cluster with its own kubeconfig (your current context
# is not touched), installs Flux without the image controllers, runs Gitea in
# the cluster as the Git server, installs flux-retro from the chart, and then
# walks the whole story:
#
#   0. setup mode: the guide reports the missing image controllers; installing
#      them makes flux-retro restart and carry on
#   1. dry run, then tick "Automate" through the API -> commit with annotation + marker
#   2. Flux applies it, flux-retro creates the image objects
#   3. image-automation-controller bumps the tag in Git, Flux rolls it out;
#      the history shows it
#   4. untick, pick a tag by hand, lock, unlock, release, untrack
#   5. the Flux v1 way: push an annotation to Git, the controller adds the marker
#   6. a HelmRelease whose chart comes from an OCIRepository: the Deployment
#      it renders names its release and chart, and the chart names the
#      release; the image tag in its values is automated, then the release
#      is moved to its chart in one commit, and each change says how long
#      its steps took
#  11. the other kinds: a StatefulSet, a DaemonSet and a CronJob from plain
#      manifests are tracked together, automated, and each is updated; the
#      CronJob's change is done once it holds the version, and no run is
#      waited for
#
# Needs: docker, kind, kubectl, helm, flux, git, curl, jq, and network access
# to ghcr.io and Docker Hub.
#
#   hack/e2e/run.sh            # run, then delete the cluster
#   KEEP=1 hack/e2e/run.sh     # leave the cluster up and print how to reach the UI
set -euo pipefail

CLUSTER=${CLUSTER:-flux-retro-e2e}
IMAGE=${IMAGE:-flux-retro:e2e}
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
TMP=$(mktemp -d -t flux-retro-e2e.XXXXXX)
export KUBECONFIG=${E2E_KUBECONFIG:-$TMP/kubeconfig}
GITEA_PORT=${GITEA_PORT:-13000}
UI_PORT=${UI_PORT:-19080}
GIT_USER=fluxbot
GIT_PASS=$(LC_ALL=C tr -dc 'a-zA-Z0-9' </dev/urandom | head -c 24 || true)
PIDS=()
CREATED=

say() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
fail() { printf '\n\033[31mFAIL: %s\033[0m\n' "$*" >&2; exit 1; }

cleanup() {
  code=$?
  if [ "$code" -ne 0 ]; then
    # What flux-retro itself says is wrong is on the workloads, not in its log.
    echo; echo "--- what flux-retro reports per workload ---"
    curl -sS -m 5 "http://127.0.0.1:$UI_PORT/api/v1/workloads" 2>/dev/null \
      | jq -c '.workloads[] | {workload: (.kind + " " + .namespace + "/" + .name), tracked, automated, inSync, pending, invalid, reasons, source: .source.reason}' 2>/dev/null || true
    echo "--- can this script still reach the Git server? ---"
    git_ fetch origin main 2>&1 | tail -3 || true
    git_ log --format='%h %an %s' -5 origin/main 2>/dev/null || true
    echo "--- events ---"
    kubectl get events -A --field-selector reportingComponent=flux-retro 2>/dev/null | tail -15 || true
    echo "--- Flux ---"
    kubectl -n flux-system get gitrepository,kustomization 2>/dev/null || true
    kubectl get imagerepository,imagepolicy,imageupdateautomation -A 2>/dev/null || true
    kubectl get ocirepository,helmrelease -A 2>/dev/null || true
    kubectl -n demo get statefulset,daemonset,cronjob -o wide 2>/dev/null || true
    echo "--- flux-retro logs ---"
    kubectl -n flux-retro logs deploy/flux-retro --tail=60 2>/dev/null || true
  fi
  for pid in "${PIDS[@]:-}"; do [ -n "$pid" ] && kill "$pid" 2>/dev/null || true; done
  if [ -z "$CREATED" ]; then
    # Not ours: a cluster of that name was there before this run.
    rm -rf "$TMP"
  elif [ -z "${KEEP:-}" ]; then
    kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
    rm -rf "$TMP"
  else
    cat <<EOF

Cluster "$CLUSTER" is still running.
  export KUBECONFIG=$KUBECONFIG
  kubectl -n flux-retro port-forward deploy/flux-retro $UI_PORT:9080   # then open http://127.0.0.1:$UI_PORT
  kind delete cluster --name $CLUSTER                                  # when done
EOF
  fi
  exit "$code"
}
trap cleanup EXIT

# wait_for "what" timeout_seconds command...   (retries until the command succeeds)
wait_for() {
  local what=$1 timeout=$2; shift 2
  local deadline=$((SECONDS + timeout))
  until "$@" >/dev/null 2>&1; do
    [ $SECONDS -lt $deadline ] || fail "timed out after ${timeout}s waiting for: $what"
    sleep 3
  done
  echo "ok: $what"
}

git_() { git -c credential.helper= -c user.name=dev -c user.email=dev@example.com -C "$TMP/fleet" "$@"; }
remote_file() { git_ fetch -q origin main && git_ show "origin/main:$1"; }
remote_has() { remote_file "$1" | grep -qF -- "$2"; }
remote_lacks() { ! remote_has "$1" "$2"; }
live_image() { # live_image KIND NAME; a CronJob's pod template is that of its job template (DSC-19)
  local path='{.spec.template.spec.containers[0].image}'
  [ "$1" != cronjob ] || path='{.spec.jobTemplate.spec.template.spec.containers[0].image}'
  kubectl -n demo get "$1" "$2" -o jsonpath="$path"
}
live_image_is() { [ "$(live_image "$1" "$2")" = "$3" ]; }
live_image_is_not() { [ "$(live_image "$1" "$2")" != "$3" ]; }
# moved KIND NAME: the object holds a podinfo 6.5.x that is not 6.5.0.
moved() { case "$(live_image "$1" "$2")" in *:6.5.0) return 1 ;; *:6.5.*) return 0 ;; *) return 1 ;; esac; }
api() { # api METHOD PATH [JSON]  -> prints "<status> <body>"
  local method=$1 path=$2 body=${3:-}
  curl -sS -o "$TMP/body" -w '%{http_code}' -X "$method" "http://127.0.0.1:$UI_PORT$path" \
    -H "X-CSRF-Token: ${CSRF:-}" -H 'Content-Type: application/json' ${body:+--data "$body"}
  printf ' '; cat "$TMP/body"; echo
}
expect() { # expect STATUS METHOD PATH [JSON]
  local want=$1; shift
  local out; out=$(api "$@")
  echo "$*  ->  $out"
  [ "${out%% *}" = "$want" ] || fail "expected HTTP $want"
}
workload() { curl -sS "http://127.0.0.1:$UI_PORT/api/v1/workloads" | jq -e --arg n "$1" '.workloads[] | select(.namespace=="demo" and .name==$n)'; }
workload_is() { workload "$1" | jq -e "$2"; }
# row KIND NAMESPACE NAME: a workload of any kind, in any namespace.
row() { curl -sS "http://127.0.0.1:$UI_PORT/api/v1/workloads" | jq -e --arg k "$1" --arg ns "$2" --arg n "$3" '.workloads[] | select(.kind==$k and .namespace==$ns and .name==$n)'; }
row_is() { row "$1" "$2" "$3" | jq -e --arg k "$1" --arg n "$3" "$4"; }   # the filter may use $k and $n
# trail KIND NAMESPACE NAME: how the row's last change went, a line a step (WEB-24).
trail() {
  row "$1" "$2" "$3" | jq -r '
    def at: (sub("\\.[0-9]+"; "") | fromdate) + ("0" + (capture("(?<f>\\.[0-9]+)").f // ".0") | tonumber);
    def took: if .end then "\(((.end | at) - (.start | at)) * 10 | round / 10) s" else "open" end;
    def line: "\(.id)\(if .of then " " + .of else "" end)\t\(took)\(if .note then "\t(" + .note + ")" else "" end)";
    .trail | "\(.action) \(.commit[0:7]): \(.outcome // "open"), \(took) in all",
      (.steps[] | "  " + line, (.steps[]? | "      " + line))'
}
chart_tag() { remote_file apps/shop-chart.yaml | sed -n 's/^ *tag: *\([^ ]*\) *#.*/\1/p'; }
chart_tag_moved() { local t; t=$(chart_tag); [ -n "$t" ] && [ "$t" != "6.5.0" ]; }
release_field() { kubectl -n shop get helmrelease podinfo -o jsonpath="{.status.history[0].$1}"; }
release_runs_chart() { # the release's newest history entry is this chart version, deployed
  local v; v=$(release_field chartVersion)
  [ "$(release_field status)" = "deployed" ] || return 1
  case "$v" in "$1"|"$1+"*) return 0 ;; *) return 1 ;; esac
}
shop_image() { kubectl -n shop get deploy podinfo -o jsonpath='{.spec.template.spec.containers[0].image}'; }
shop_image_is() { [ "$(shop_image)" = "$1" ]; }
setup() { curl -sS "http://127.0.0.1:$UI_PORT/api/v1/setup"; }
setup_is() { setup | jq -e "$1"; }
history_has() { curl -sS "http://127.0.0.1:$UI_PORT/api/v1/history" | jq -e "$1"; }
restarts() { kubectl -n flux-retro get pod -l app.kubernetes.io/name=flux-retro -o jsonpath='{.items[0].status.containerStatuses[0].restartCount}'; }
restarted() { [ "$(restarts)" -ge 1 ]; }
UI_PF=
forward_ui() { # (re)start the port-forward to the UI and pick up the session's CSRF token
  [ -z "$UI_PF" ] || kill "$UI_PF" 2>/dev/null || true
  kubectl -n flux-retro port-forward deploy/flux-retro "$UI_PORT:9080" >/dev/null 2>&1 & UI_PF=$!; PIDS+=($UI_PF)
  wait_for "flux-retro API reachable" 60 curl -fsS "http://127.0.0.1:$UI_PORT/api/v1/me"
  CSRF=$(curl -fsS "http://127.0.0.1:$UI_PORT/api/v1/me" | jq -r .csrfToken)
}

say "image"
docker build -q -t "$IMAGE" "$ROOT"   # always: never test a stale image

say "kind cluster $CLUSTER (kubeconfig: $KUBECONFIG)"
if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  fail "a kind cluster named $CLUSTER already exists, perhaps kept by an earlier run. Delete it first: kind delete cluster --name $CLUSTER"
fi
kind create cluster --name "$CLUSTER" --kubeconfig "$KUBECONFIG" --wait 120s
CREATED=1
kind load docker-image "$IMAGE" --name "$CLUSTER"

say "Flux, without the image controllers (they come later, as the setup guide asks)"
flux install

say "Gitea"
kubectl create namespace gitea
kubectl -n gitea apply -f - <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata: {name: gitea}
spec:
  selector: {matchLabels: {app: gitea}}
  template:
    metadata: {labels: {app: gitea}}
    spec:
      containers:
        - name: gitea
          image: gitea/gitea:1.22-rootless
          env:
            - {name: GITEA__security__INSTALL_LOCK, value: "true"}
            - {name: GITEA__database__DB_TYPE, value: sqlite3}
            - {name: GITEA__service__DISABLE_REGISTRATION, value: "true"}
            - {name: GITEA__server__ROOT_URL, value: "http://gitea.gitea.svc.cluster.local:3000/"}
          ports: [{containerPort: 3000}]
          readinessProbe: {httpGet: {path: /api/healthz, port: 3000}, periodSeconds: 3}
---
apiVersion: v1
kind: Service
metadata: {name: gitea}
spec:
  selector: {app: gitea}
  ports: [{port: 3000, targetPort: 3000}]
EOF
kubectl -n gitea rollout status deploy/gitea --timeout=300s
kubectl -n gitea exec deploy/gitea -- gitea admin user create --username "$GIT_USER" --password "$GIT_PASS" \
  --email fluxbot@example.com --admin --must-change-password=false >/dev/null
kubectl -n gitea port-forward svc/gitea "$GITEA_PORT:3000" >/dev/null 2>&1 & PIDS+=($!)
wait_for "Gitea reachable" 60 curl -fsS "http://127.0.0.1:$GITEA_PORT/api/healthz"
curl -fsS -u "$GIT_USER:$GIT_PASS" -H 'Content-Type: application/json' \
  -d '{"name":"fleet","default_branch":"main","private":true}' "http://127.0.0.1:$GITEA_PORT/api/v1/user/repos" >/dev/null

say "fleet repository"
mkdir -p "$TMP/fleet/apps"
git -C "$TMP/fleet" init -q -b main
git_ remote add origin "http://$GIT_USER:$GIT_PASS@127.0.0.1:$GITEA_PORT/$GIT_USER/fleet.git"
cat >"$TMP/fleet/apps/namespace.yaml" <<'EOF'
apiVersion: v1
kind: Namespace
metadata:
  name: demo
EOF
cat >"$TMP/fleet/apps/podinfo.yaml" <<'EOF'
# podinfo, as a person would write it: comments, flow style, odd spacing.
apiVersion: apps/v1
kind: Deployment
metadata:
  name: podinfo
  namespace: demo
spec:
  replicas: 1   # one is plenty here
  selector:
    matchLabels: {app: podinfo}
  template:
    metadata:
      labels: {app: podinfo}
    spec:
      containers:
        - name: podinfod
          image: ghcr.io/stefanprodan/podinfo:6.5.0
          ports:
            - containerPort: 9898   # http
EOF
git_ add -A && git_ commit -qm "seed" && git_ push -q origin main

kubectl -n flux-system create secret generic fleet-auth \
  --from-literal=username="$GIT_USER" --from-literal=password="$GIT_PASS"
kubectl apply -f - <<'EOF'
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: fleet, namespace: flux-system}
spec:
  interval: 1m
  url: http://gitea.gitea.svc.cluster.local:3000/fluxbot/fleet.git
  ref: {branch: main}
  secretRef: {name: fleet-auth}
---
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: apps, namespace: flux-system}
spec:
  interval: 1m
  path: ./apps
  prune: true
  sourceRef: {kind: GitRepository, name: fleet}
EOF
kubectl -n flux-system wait kustomization/apps --for=condition=Ready --timeout=300s
kubectl -n demo rollout status deploy/podinfo --timeout=300s

say "flux-retro (chart, no-auth mode on loopback)"
helm install flux-retro "$ROOT/charts/flux-retro" --namespace flux-retro --create-namespace \
  --set image.repository="${IMAGE%%:*}" --set image.tag="${IMAGE##*:}" --set image.pullPolicy=Never \
  --set insecureNoAuth=true --set devUser=jane@example.com \
  --set scanInterval=1m --set automationInterval=1m --wait --timeout 180s
forward_ui

say "the pod runs non-root with a read-only root filesystem (DEP-1)"
kubectl -n flux-retro get pod -l app.kubernetes.io/name=flux-retro \
  -o jsonpath='{.items[0].spec.containers[0].securityContext}{"\n"}'
curl -fsS "http://127.0.0.1:$UI_PORT/" | grep -q '<title>flux-retro</title>' || fail "the UI is not served"
curl -fsS "http://127.0.0.1:$UI_PORT/static/app.js" >/dev/null || fail "static assets are not served"

say "0. setup mode (CTL-13, WEB-15): the guide names what is missing"
setup | jq -r '.steps[] | "\(.state)\t\(.title)"'
setup_is '.ready == false and .next == "image-controllers" and .controllerRunning == false and .distribution == "install"' >/dev/null \
  || { setup; fail "setup does not report the missing image controllers"; }
setup | jq -r '.steps[1].fixes[] | "[\(.label)] \(.text)"'
setup_is '.steps[1].fixes | any(.text | contains("image-reflector-controller,image-automation-controller"))' >/dev/null \
  || fail "the guide does not say how to install the image controllers"
expect 409 PUT /api/v1/workloads/demo/podinfo/automation '{"automated":true}'
grep -q SetupIncomplete "$TMP/body" || fail "writes are not refused with SetupIncomplete"

say "0b. install the image controllers; flux-retro restarts by itself and the guide moves on"
flux install --components-extra=image-reflector-controller,image-automation-controller
wait_for "flux-retro restarted" 240 restarted
kubectl -n flux-retro rollout status deploy/flux-retro --timeout=180s
forward_ui
wait_for "setup: controllers running, push check passed (GIT-17)" 240 \
  setup_is '.controllerRunning and .steps[1].state == "done" and .steps[2].state == "done" and .steps[2].sources[0].state == "ok" and .next == "first-workload"'
setup | jq -r '.steps[] | "\(.state)\t\(.title)"'

say "1. inventory: podinfo is visible, untracked and writable"
workload_is podinfo '.tracked == false and .source.writable == true and .canWrite == true and .containers[0].tag == "6.5.0"' >/dev/null \
  || { workload podinfo; fail "unexpected inventory"; }
echo "ok"

say "1b. dry run (WEB-12): the plan, and nothing pushed"
HEAD_BEFORE=$(git_ ls-remote origin main | cut -f1)
expect 200 PUT '/api/v1/workloads/demo/podinfo/automation?dryRun=true' '{"automated":true,"policy":"semver:^6.0.0"}'
jq -e '.dryRun and .changed and (.plans[0].files[0].lines | length > 0)' "$TMP/body" >/dev/null || fail "the dry run has no plan"
jq -r '.plans[0] | "commit to \(.repository) (\(.branch)): \(.subject)", (.files[] | .path, (.lines[] | "  \(.op) \(.text)"))' "$TMP/body"
[ "$(git_ ls-remote origin main | cut -f1)" = "$HEAD_BEFORE" ] || fail "a dry run pushed a commit"

say "2. tick Automate (WEB-4): one commit adds the annotations and the setter marker"
expect 202 PUT /api/v1/workloads/demo/podinfo/automation '{"automated":true,"policy":"semver:^6.0.0"}'
remote_has apps/podinfo.yaml 'image-automation.fluxcd.io/automated: "true"' || fail "annotation not committed"
remote_has apps/podinfo.yaml '# {"$imagepolicy": "demo:podinfo-podinfod"}' || fail "marker not committed"
remote_has apps/podinfo.yaml 'replicas: 1   # one is plenty here' || fail "formatting was not preserved"
git_ log -1 --format='%an <%ae> / committer %cn%n%B' origin/main
git_ log -1 --format='%an' origin/main | grep -q 'jane@example.com' || fail "the commit author is not the signed-in user"

say "3. Flux applies it; flux-retro creates ImageRepository, ImagePolicy and ImageUpdateAutomation"
wait_for "ImagePolicy demo/podinfo-podinfod" 180 kubectl -n demo get imagepolicy podinfo-podinfod
wait_for "ImageUpdateAutomation in demo" 180 sh -c 'kubectl -n demo get imageupdateautomation -o name | grep -q .'
kubectl -n demo wait imagepolicy/podinfo-podinfod --for=condition=Ready --timeout=300s
LATEST=$(kubectl -n demo get imagepolicy podinfo-podinfod -o jsonpath='{.status.latestRef.tag}')
echo "policy semver:^6.0.0 resolves to $LATEST"
[ "$LATEST" != "6.5.0" ] || fail "expected something newer than 6.5.0"

say "4. image-automation-controller pushes the bump, Flux rolls it out"
wait_for "Git has podinfo:$LATEST" 300 remote_has apps/podinfo.yaml "ghcr.io/stefanprodan/podinfo:$LATEST # {\"\$imagepolicy\": \"demo:podinfo-podinfod\"}"
git_ log -1 --format='%an <%ae>%n%B' origin/main
git_ log -1 --format='%B' origin/main | grep -q "$LATEST" || fail "the automation commit message does not name the new tag"
git_ log -1 --format='%s' origin/main | grep -qx 'flux-retro: update images' || fail "the automation commit does not use flux-retro's subject (FLX-15)"
git_ log -1 --format='%B' origin/main | grep -q "^- demo:podinfo-podinfod: .*6\.5\.0 -> .*$LATEST\$" || fail "the automation commit does not name its setter (FLX-15)"
wait_for "cluster runs podinfo:$LATEST" 300 live_image_is deploy podinfo "ghcr.io/stefanprodan/podinfo:$LATEST"
wait_for "inventory says automated" 60 workload_is podinfo '.automated and .containers[0].status == "automated"'
kubectl -n demo get imagerepository,imagepolicy,imageupdateautomation

say "4b. history (WEB-14): both commits, traced to the workload, and applied"
wait_for "history has the automated release, applied" 180 \
  history_has "[.entries[] | select(.action == \"automation\" and .applied and any(.workloads[]; .name == \"podinfo\") and any(.changes[]; .new == \"$LATEST\" and .container == \"podinfod\"))] | length == 1"
history_has '[.entries[] | select(.action == "automate" and .author == "jane@example.com")] | length == 1' >/dev/null || fail "the history misses the Automate commit"
curl -sS "http://127.0.0.1:$UI_PORT/api/v1/history" | jq -r '.entries[] | "\(.commit[0:7]) \(.action)\t\(.author)\tapplied=\(.applied)"'

say "5. manual update is refused while automated (WEB-6)"
expect 409 POST /api/v1/workloads/demo/podinfo/image '{"container":"podinfod","tag":"6.6.0"}'

say "6. untick Automate: the marker goes, scanning stays"
wait_for "no pending change" 180 workload_is podinfo '.pending == null and .inSync'
expect 202 PUT /api/v1/workloads/demo/podinfo/automation '{"automated":false}'
remote_lacks apps/podinfo.yaml '$imagepolicy' || fail "marker still present"
remote_has apps/podinfo.yaml 'image-automation.fluxcd.io/automated: "false"' || fail "annotation not flipped"
wait_for "inventory says tracked, not automated" 240 workload_is podinfo '.tracked and (.automated | not) and .pending == null'

say "7. one-click update to a tag picked by hand (WEB-6)"
expect 202 POST /api/v1/workloads/demo/podinfo/image '{"container":"podinfod","tag":"6.6.0"}'
remote_has apps/podinfo.yaml 'image: ghcr.io/stefanprodan/podinfo:6.6.0' || fail "tag not committed"
wait_for "cluster runs podinfo:6.6.0" 300 live_image_is deploy podinfo ghcr.io/stefanprodan/podinfo:6.6.0
wait_for "inventory offers the update again" 120 workload_is podinfo '.containers[0].status == "update-available"'

say "7b. lock (WEB-11): a locked workload refuses tag changes"
wait_for "no pending change" 180 workload_is podinfo '.pending == null and .inSync'
expect 202 PUT /api/v1/workloads/demo/podinfo/lock '{"locked":true,"message":"e2e freeze"}'
remote_has apps/podinfo.yaml 'image-automation.fluxcd.io/locked: "true"' || fail "lock not committed"
wait_for "inventory says locked" 240 workload_is podinfo '.locked and .lockedBy == "jane@example.com" and .lockedMessage == "e2e freeze" and .pending == null and .inSync'
expect 409 POST /api/v1/workloads/demo/podinfo/image "{\"container\":\"podinfod\",\"tag\":\"$LATEST\"}"
grep -q '"Locked"' "$TMP/body" || fail "the refusal is not about the lock"
expect 202 PUT /api/v1/workloads/demo/podinfo/lock '{"locked":false}'
remote_lacks apps/podinfo.yaml 'image-automation.fluxcd.io/locked' || fail "lock annotations still present"
wait_for "inventory says unlocked" 240 workload_is podinfo '(.locked | not) and .pending == null and .inSync'

say "7c. release (WEB-13): the chosen updates in one commit"
expect 202 POST /api/v1/releases "{\"updates\":[{\"namespace\":\"demo\",\"name\":\"podinfo\",\"container\":\"podinfod\",\"tag\":\"$LATEST\"}]}"
remote_has apps/podinfo.yaml "image: ghcr.io/stefanprodan/podinfo:$LATEST" || fail "release not committed"
wait_for "cluster runs podinfo:$LATEST" 300 live_image_is deploy podinfo "ghcr.io/stefanprodan/podinfo:$LATEST"

say "8. untrack (WEB-5): annotations go, the image objects are pruned"
wait_for "no pending change" 180 workload_is podinfo '.pending == null and .inSync'
expect 202 DELETE /api/v1/workloads/demo/podinfo/automation
remote_lacks apps/podinfo.yaml 'image-automation.fluxcd.io' || fail "annotations still present"
wait_for "ImagePolicy pruned" 300 sh -c '! kubectl -n demo get imagepolicy podinfo-podinfod'
wait_for "ImageUpdateAutomation pruned" 120 sh -c '! kubectl -n demo get imageupdateautomation -o name | grep -q .'

say "9. the Flux v1 way: push an annotation, the controller does the rest"
git_ pull -q --ff-only origin main
cat >"$TMP/fleet/apps/annotated.yaml" <<'EOF'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: annotated
  namespace: demo
  annotations:
    image-automation.fluxcd.io/automated: "true"
    image-automation.fluxcd.io/policy: semver:~6.5
spec:
  selector:
    matchLabels: {app: annotated}
  template:
    metadata:
      labels: {app: annotated}
    spec:
      containers:
        - name: app
          image: ghcr.io/stefanprodan/podinfo:6.5.0
EOF
git_ add -A && git_ commit -qm "add annotated workload" && git_ push -q origin main
wait_for "controller commits the marker" 300 remote_has apps/annotated.yaml '# {"$imagepolicy": "demo:annotated-app"}'
git_ log -1 --format='%an <%ae>%n%B' origin/main
wait_for "cluster moves off 6.5.0 within ~6.5" 420 live_image_is_not deploy annotated ghcr.io/stefanprodan/podinfo:6.5.0
echo "annotated now runs $(live_image deploy annotated)"
live_image deploy annotated | grep -q ':6\.5\.' || fail "policy semver:~6.5 was not respected"

say "10. a HelmRelease whose chart comes from an OCIRepository in another namespace"
git_ pull -q --ff-only origin main
cat >"$TMP/fleet/apps/shop-chart.yaml" <<'EOF'
apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: podinfo-chart
  namespace: flux-system
spec:
  interval: 1m
  url: oci://ghcr.io/stefanprodan/charts/podinfo
  ref:
    tag: 6.5.0   # an old chart, on purpose
EOF
cat >"$TMP/fleet/apps/shop-release.yaml" <<'EOF'
apiVersion: v1
kind: Namespace
metadata:
  name: shop
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: podinfo
  namespace: shop
spec:
  interval: 1m
  chartRef:
    kind: OCIRepository
    name: podinfo-chart
    namespace: flux-system
  values:
    replicaCount: 1   # one is plenty here
    image:
      repository: ghcr.io/stefanprodan/podinfo
      tag: 6.5.1   # pinned: this, not the chart, decides the image
EOF
git_ add -A && git_ commit -qm "add a HelmRelease" && git_ push -q origin main
wait_for "HelmRelease shop/podinfo installed" 420 kubectl -n shop wait helmrelease/podinfo --for=condition=Ready --timeout=5s
wait_for "cluster runs the pinned podinfo:6.5.1" 120 shop_image_is ghcr.io/stefanprodan/podinfo:6.5.1

say "10a. inventory (DSC-9, WEB-19): the Deployment is traced to its release and chart; the chart is a row too"
wait_for "the release's row: untracked, writable, tag pinned in the values" 180 \
  row_is Deployment shop podinfo '.tracked == false and .source.writable and .canWrite and .source.helmRelease == "shop/podinfo"
    and .containers[0].tag == "6.5.1" and .containers[0].pin == "tag"
    and .chart.namespace == "flux-system" and .chart.name == "podinfo-chart" and (.chart.automated | not)'
wait_for "the chart's row: used by the release" 60 \
  row_is OCIRepository flux-system podinfo-chart '.tracked == false and .source.writable and (.usedBy | index("shop/podinfo") != null)'

say "10b. automate the image tag (WEB-4): annotations on the HelmRelease, marker on the tag line of its values"
expect 202 PUT /api/v1/workloads/shop/podinfo/automation '{"automated":true,"policy":"semver:^6.0.0"}'
# Flux's automation rewrites the line within seconds: read the commit the API named.
AUTO=$(jq -r .commit "$TMP/body")
git_ fetch -q origin main
git_ show "$AUTO:apps/shop-release.yaml" >"$TMP/release-marked"
grep -qF 'image-automation.fluxcd.io/automated: "true"' "$TMP/release-marked" || fail "annotation not committed to the HelmRelease"
grep -qE 'tag: 6\.5\.1 +# \{"\$imagepolicy": "shop:[^"]+:tag"\}' "$TMP/release-marked" || fail "marker not committed on the tag line of the values"
grep -B1 -E 'tag: 6\.5\.1 +# \{' "$TMP/release-marked" | grep -qF '# pinned: this, not the chart, decides the image' \
  || fail "the comment that was on the tag line is not on the line above the marker"
grep -qF 'replicaCount: 1   # one is plenty here' "$TMP/release-marked" || fail "formatting was not preserved"
wait_for "Git has the values at $LATEST" 240 remote_has apps/shop-release.yaml "tag: $LATEST "
wait_for "the release upgraded: cluster runs podinfo:$LATEST" 240 shop_image_is "ghcr.io/stefanprodan/podinfo:$LATEST"
row_is Deployment shop podinfo '.trail.outcome != "unseen"' >/dev/null || fail "the change was not followed to the end within ten minutes"
wait_for "the change is live, with every step and part ended (WEB-24)" 120 \
  row_is Deployment shop podinfo '.automated and .trail.action == "automate" and .trail.outcome == "live"
    and ([.trail.steps[].id] | index("commit") != null and index("write") != null and index("rollout") != null)
    and all(.trail.steps[] | ., (.steps[]?); .end != null)
    and (.trail.steps[-1].steps | map(.of) | any(startswith("HelmRelease")) and any(startswith("Deployment")))'
trail Deployment shop podinfo

say "10c. move the release to its chart (WEB-20, WEB-22): the plan, then one commit"
wait_for "no pending change" 180 row_is Deployment shop podinfo '.pending == null and .inSync'
HEAD_BEFORE=$(git_ ls-remote origin main | cut -f1)
expect 200 PUT '/api/v1/workloads/flux-system/podinfo-chart/automation?kind=OCIRepository&dryRun=true' '{"automated":true,"unpin":true}'
jq -r '.plans[] | "commit to \(.repository) (\(.branch)): \(.subject)", (.files[] | .path, (.lines[] | "  \(.op) \(.text)"))' "$TMP/body"
[ "$(jq '.plans | length' "$TMP/body")" = 1 ] || fail "the move to the chart is planned as more than one commit"
[ "$(git_ ls-remote origin main | cut -f1)" = "$HEAD_BEFORE" ] || fail "a dry run pushed a commit"
expect 202 PUT '/api/v1/workloads/flux-system/podinfo-chart/automation?kind=OCIRepository' '{"automated":true,"unpin":true}'
[ "$(jq '.commits | length' "$TMP/body")" = 1 ] || fail "the move to the chart made more than one commit"
MOVE=$(jq -r .commit "$TMP/body")
git_ fetch -q origin main
[ "$(git_ rev-parse "$MOVE^")" = "$HEAD_BEFORE" ] || fail "the move to the chart is not the one commit after $HEAD_BEFORE"
git_ show "$MOVE:apps/shop-chart.yaml" | grep -qE 'tag: 6\.5\.0 +# \{"\$imagepolicy": "flux-system:[^"]+:tag"\}' || fail "no marker on the chart's ref.tag"
git_ show "$MOVE:apps/shop-chart.yaml" | grep -B1 -E 'tag: 6\.5\.0 +# \{' | grep -qF '# an old chart, on purpose' \
  || fail "the comment that was on the chart's tag line is not on the line above the marker"
git_ show "$MOVE:apps/shop-chart.yaml" | grep -qF 'image-automation.fluxcd.io/automated: "true"' || fail "the chart is not annotated as automated"
git_ show "$MOVE:apps/shop-release.yaml" >"$TMP/release-after"
! grep -qF '$imagepolicy' "$TMP/release-after" || fail "the image tag's marker is still in the values"
! grep -qF 'image-automation.fluxcd.io' "$TMP/release-after" || fail "the HelmRelease still carries the image automation's annotations"
! grep -q '^ *tag:' "$TMP/release-after" || fail "the pinned tag is still in the values"
grep -qF 'repository: ghcr.io/stefanprodan/podinfo' "$TMP/release-after" || fail "more than the tag was taken out of the values"
git_ log -1 --format='%an%n%B' "$MOVE"

say "10d. Flux raises the chart, the release upgrades, and the image is the chart's"
wait_for "Git has a newer chart version on the marked line" 240 chart_tag_moved
CHART=$(chart_tag)
echo "the chart moved from 6.5.0 to $CHART"
wait_for "the release runs chart $CHART" 240 release_runs_chart "$CHART"
APP=$(release_field appVersion)
wait_for "cluster runs the chart's own image, podinfo:$APP" 240 shop_image_is "ghcr.io/stefanprodan/podinfo:$APP"
row_is OCIRepository flux-system podinfo-chart '.trail.outcome != "unseen"' >/dev/null || fail "the change was not followed to the end within ten minutes"
wait_for "the chart's row: automated, and the change is live down to the release (WEB-24)" 120 \
  row_is OCIRepository flux-system podinfo-chart '.tracked and .automated and .trail.outcome == "live"
    and (.trail.steps[-1] | .id == "rollout" and ([.steps[].of] | any(startswith("HelmRelease"))))
    and all(.trail.steps[] | ., (.steps[]?); .end != null)'
trail OCIRepository flux-system podinfo-chart
wait_for "the release's row is led by its chart" 120 row_is Deployment shop podinfo '.chart.automated and (.automated | not)'
wait_for "the image's own policy is pruned" 300 sh -c 'out=$(kubectl -n shop get imagepolicy -o name) && [ -z "$out" ]'
kubectl get ocirepository,helmrelease -A

say "11. a StatefulSet, a DaemonSet and a CronJob, from plain manifests (DSC-19, DEP-2)"
git_ pull -q --ff-only origin main
cat >"$TMP/fleet/apps/store.yaml" <<'EOF'
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: store
  namespace: demo
spec:
  replicas: 1
  serviceName: store
  selector:
    matchLabels: {app: store}
  template:
    metadata:
      labels: {app: store}
    spec:
      containers:
        - name: app
          image: ghcr.io/stefanprodan/podinfo:6.5.0
EOF
cat >"$TMP/fleet/apps/agent.yaml" <<'EOF'
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: agent
  namespace: demo
spec:
  selector:
    matchLabels: {app: agent}
  template:
    metadata:
      labels: {app: agent}
    spec:
      containers:
        - name: app
          image: ghcr.io/stefanprodan/podinfo:6.5.0
EOF
cat >"$TMP/fleet/apps/nightly.yaml" <<'EOF'
apiVersion: batch/v1
kind: CronJob
metadata:
  name: nightly
  namespace: demo
spec:
  schedule: "0 3 * * *"
  suspend: true   # the test waits for no run
  jobTemplate:
    spec:
      template:
        spec:
          restartPolicy: Never
          containers:
            - name: app
              image: ghcr.io/stefanprodan/podinfo:6.5.0
EOF
git_ add -A && git_ commit -qm "add a StatefulSet, a DaemonSet and a CronJob" && git_ push -q origin main
# The three, a line each: kind, the name kubectl takes, the object's name,
# and the word that ends its policy's name (FLX-22).
OTHERS="StatefulSet statefulset store statefulset
DaemonSet daemonset agent daemonset
CronJob cronjob nightly cronjob"
while read -r kind res name word <&3; do
  wait_for "the $kind is a row: untracked and writable (the ClusterRole lets flux-retro read it)" 300 \
    row_is "$kind" demo "$name" '.tracked == false and .source.writable and .canWrite and .containers[0].name == "app" and .containers[0].tag == "6.5.0"'
done 3<<<"$OTHERS"
expect 404 PUT '/api/v1/workloads/demo/store/automation?dryRun=true' '{"automated":false}'   # no Deployment demo/store (WEB-17)
expect 400 PUT '/api/v1/workloads/demo/store/automation?kind=Job&dryRun=true' '{"automated":false}'

say "11a. \"Track all\" takes the three in one commit (WEB-25)"
expect 202 POST /api/v1/tracks '{"workloads":[{"kind":"StatefulSet","namespace":"demo","name":"store"},{"kind":"DaemonSet","namespace":"demo","name":"agent"},{"kind":"CronJob","namespace":"demo","name":"nightly"}]}'
[ "$(jq '.commits | length' "$TMP/body")" = 1 ] || fail "tracking the three made more than one commit"
TRACK=$(jq -r .commit "$TMP/body")
git_ fetch -q origin main
git_ log -1 --format='%an%n%B' "$TRACK"
git_ log -1 --format='%s' "$TRACK" | grep -qx 'flux-retro: track 3 workloads' || fail "the commit's subject is not that of tracking three"
while read -r kind res name word <&3; do
  git_ show "$TRACK:apps/$name.yaml" | grep -qF 'image-automation.fluxcd.io/automated: "false"' || fail "the $kind is not annotated as tracked"
  ! git_ show "$TRACK:apps/$name.yaml" | grep -qF '$imagepolicy' || fail "tracking the $kind set a marker"
  git_ log -1 --format='%B' "$TRACK" | grep -qx "Workload: $kind demo/$name" || fail "the commit does not name the $kind"
done 3<<<"$OTHERS"
while read -r kind res name word <&3; do
  wait_for "the $kind is tracked, and its policy has a version" 300 \
    row_is "$kind" demo "$name" '.tracked and (.automated | not) and .pending == null and .inSync and (.containers[0].latest // "") != ""'
  kubectl -n demo get imagepolicy "$name-app.$word" >/dev/null || fail "no ImagePolicy demo/$name-app.$word (FLX-22)"
done 3<<<"$OTHERS"

say "11b. automate each (WEB-17): the kind is named, and the marker is on its image line (FLX-22, LOC-19)"
while read -r kind res name word <&3; do
  expect 202 PUT "/api/v1/workloads/demo/$name/automation?kind=$kind" '{"automated":true,"policy":"semver:~6.5"}'
  # Flux's automation rewrites the line within seconds: read the commit the API named.
  SHA=$(jq -r .commit "$TMP/body")
  git_ fetch -q origin main
  git_ show "$SHA:apps/$name.yaml" >"$TMP/marked"
  grep -qF 'image-automation.fluxcd.io/automated: "true"' "$TMP/marked" || fail "the $kind is not annotated as automated"
  grep -qF "image: ghcr.io/stefanprodan/podinfo:6.5.0 # {\"\$imagepolicy\": \"demo:$name-app.$word\"}" "$TMP/marked" \
    || { cat "$TMP/marked"; fail "no marker demo:$name-app.$word on the $kind's image line"; }
  git_ log -1 --format='%s' "$SHA" | grep -qx "flux-retro: automate $word demo/$name" || fail "the commit's subject does not name the $word"
done 3<<<"$OTHERS"
grep -qF 'suspend: true   # the test waits for no run' "$TMP/marked" || fail "the CronJob's formatting was not preserved"

say "11c. Flux writes the version for each, and each takes it"
while read -r kind res name word <&3; do
  wait_for "Git: the $kind's image line left 6.5.0" 420 remote_lacks "apps/$name.yaml" 'podinfo:6.5.0'
done 3<<<"$OTHERS"
while read -r kind res name word <&3; do
  wait_for "cluster: the $kind holds a newer 6.5.x" 420 moved "$res" "$name"
  echo "$kind demo/$name now has $(live_image "$res" "$name")"
done 3<<<"$OTHERS"

say "11d. how each change went (WEB-24, WEB-28): live, by the kind's own rule"
while read -r kind res name word <&3; do
  row_is "$kind" demo "$name" '.trail.outcome != "unseen"' >/dev/null \
    || { trail "$kind" demo "$name"; fail "the $kind's change was not followed to the end within ten minutes"; }
  wait_for "the $kind's change is live, with every step and part ended" 240 \
    row_is "$kind" demo "$name" '.automated and .trail.action == "automate" and .trail.outcome == "live"
      and .trail.steps[-1].id == "rollout"
      and all(.trail.steps[] | ., (.steps[]?); .end != null)
      and (.trail.steps[-1].steps | any(.of == $k + " demo/" + $n))'
  trail "$kind" demo "$name"
done 3<<<"$OTHERS"
row_is CronJob demo nightly '.trail.steps[-1].steps | any((.of | startswith("CronJob")) and .note == "next-run")' >/dev/null \
  || fail "the CronJob's part of the rollout does not say next-run"
row_is StatefulSet demo store '.trail.steps[-1].steps | all(.note == null)' >/dev/null \
  || fail "the StatefulSet's rollout has a note: it was not waited for"
[ -z "$(kubectl -n demo get jobs -o name)" ] || fail "a Job exists: the CronJob's change must not wait for or start a run"
kubectl -n demo rollout status statefulset/store --timeout=15s
kubectl -n demo rollout status daemonset/agent --timeout=15s
while read -r kind res name word <&3; do
  wait_for "the history has an automated release that names the $kind (WEB-14)" 60 \
    history_has "any(.entries[]; .action == \"automation\" and any(.workloads[]; .kind == \"$kind\" and .name == \"$name\") and any(.changes[]; .kind == \"$kind\" and .container == \"app\" and .old == \"6.5.0\"))"
done 3<<<"$OTHERS"
kubectl -n demo get statefulset,daemonset,cronjob -o wide

say "history of the fleet repository"
git_ fetch -q origin main && git_ log --format='%h %<(22,trunc)%an %s' origin/main

say "events"
kubectl get events -A --field-selector reportingComponent=flux-retro 2>/dev/null | tail -12 || true

printf '\n\033[32mPASS\033[0m\n'
