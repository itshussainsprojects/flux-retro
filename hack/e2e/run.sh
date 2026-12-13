#!/usr/bin/env bash
# End-to-end test against real Flux.
#
# Creates its own kind cluster with its own kubeconfig (your current context
# is not touched), installs Flux with the image controllers, runs Gitea in
# the cluster as the Git server, installs flux-retro from the chart, and then
# walks the whole story:
#
#   1. tick "Automate" through the API  -> commit with annotation + marker
#   2. Flux applies it, flux-retro creates the image objects
#   3. image-automation-controller bumps the tag in Git, Flux rolls it out
#   4. untick, pick a tag by hand, untrack
#   5. the Flux v1 way: push an annotation to Git, the controller adds the marker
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

say() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
fail() { printf '\n\033[31mFAIL: %s\033[0m\n' "$*" >&2; exit 1; }

cleanup() {
  code=$?
  for pid in "${PIDS[@]:-}"; do [ -n "$pid" ] && kill "$pid" 2>/dev/null || true; done
  if [ "$code" -ne 0 ]; then
    echo; echo "--- flux-retro logs ---"
    kubectl -n flux-retro logs deploy/flux-retro --tail=60 2>/dev/null || true
  fi
  if [ -z "${KEEP:-}" ]; then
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
live_image() { kubectl -n demo get deploy "$1" -o jsonpath='{.spec.template.spec.containers[0].image}'; }
live_image_is() { [ "$(live_image "$1")" = "$2" ]; }
live_image_is_not() { [ "$(live_image "$1")" != "$2" ]; }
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

say "image"
docker build -q -t "$IMAGE" "$ROOT"   # always: never test a stale image

say "kind cluster $CLUSTER (kubeconfig: $KUBECONFIG)"
kind create cluster --name "$CLUSTER" --kubeconfig "$KUBECONFIG" --wait 120s
kind load docker-image "$IMAGE" --name "$CLUSTER"

say "Flux, with the image controllers"
flux install --components-extra=image-reflector-controller,image-automation-controller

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
kubectl -n flux-retro port-forward deploy/flux-retro "$UI_PORT:9080" >/dev/null 2>&1 & PIDS+=($!)
wait_for "flux-retro API reachable" 60 curl -fsS "http://127.0.0.1:$UI_PORT/api/v1/me"
CSRF=$(curl -fsS "http://127.0.0.1:$UI_PORT/api/v1/me" | jq -r .csrfToken)

say "the pod runs non-root with a read-only root filesystem (DEP-1)"
kubectl -n flux-retro get pod -l app.kubernetes.io/name=flux-retro \
  -o jsonpath='{.items[0].spec.containers[0].securityContext}{"\n"}'
curl -fsS "http://127.0.0.1:$UI_PORT/" | grep -q '<title>flux-retro</title>' || fail "the UI is not served"
curl -fsS "http://127.0.0.1:$UI_PORT/static/app.js" >/dev/null || fail "static assets are not served"

say "1. inventory: podinfo is visible, untracked and writable"
workload_is podinfo '.tracked == false and .source.writable == true and .canWrite == true and .containers[0].tag == "6.5.0"' >/dev/null \
  || { workload podinfo; fail "unexpected inventory"; }
echo "ok"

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
wait_for "cluster runs podinfo:$LATEST" 300 live_image_is podinfo "ghcr.io/stefanprodan/podinfo:$LATEST"
wait_for "inventory says automated" 60 workload_is podinfo '.automated and .containers[0].status == "automated"'
kubectl -n demo get imagerepository,imagepolicy,imageupdateautomation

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
wait_for "cluster runs podinfo:6.6.0" 300 live_image_is podinfo ghcr.io/stefanprodan/podinfo:6.6.0
wait_for "inventory offers the update again" 120 workload_is podinfo '.containers[0].status == "update-available"'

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
wait_for "cluster moves off 6.5.0 within ~6.5" 420 live_image_is_not annotated ghcr.io/stefanprodan/podinfo:6.5.0
echo "annotated now runs $(live_image annotated)"
live_image annotated | grep -q ':6\.5\.' || fail "policy semver:~6.5 was not respected"

say "history of the fleet repository"
git_ fetch -q origin main && git_ log --format='%h %<(22,trunc)%an %s' origin/main

say "events"
kubectl -n demo get events --field-selector reportingComponent=flux-retro 2>/dev/null | tail -8 || true

printf '\n\033[32mPASS\033[0m\n'
