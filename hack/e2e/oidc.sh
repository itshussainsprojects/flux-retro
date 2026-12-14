#!/usr/bin/env bash
# End-to-end test of sign-in: flux-retro behind an HTTPS Gateway, against a
# real Pocket ID.
#
# Creates its own kind cluster with its own kubeconfig (your current context
# is not touched), makes a certificate authority, and installs Flux, Traefik
# as the Gateway API implementation with an HTTP and an HTTPS listener, Pocket
# ID behind the HTTPS listener under one host name, and flux-retro from the
# chart under another: first in LAN mode behind the HTTP listener, then moved
# to sign-in behind the HTTPS one with a single helm upgrade. Then it signs
# two people in the way a browser would, with curl and a cookie jar, and
# checks:
#
#   0. the move from LAN mode to sign-in is one helm upgrade
#   1. without a session the API answers 401 and the page goes to sign-in
#   2. over plain HTTP the host name does not serve the app, which it did in
#      LAN mode
#   3. the authorization-code flow with PKCE against Pocket ID ends in a
#      session; its cookie is Secure and HttpOnly
#   4. the user name and groups are the ones Pocket ID has
#   5. each person sees the namespace their group is bound to, and no other
#   6. a write without the Kubernetes permission is refused
#   7. signing out ends the session at flux-retro (the same cookie is then
#      refused) and at Pocket ID
#
# Pocket ID signs people in with passkeys. The test uses its login codes
# instead (one-time access tokens made through the admin API), which is the
# way Pocket ID offers to sign in without one.
#
# Needs: docker, kind, kubectl, helm, flux, openssl, curl, jq, and network
# access to ghcr.io, docker.io and github.com.
#
#   hack/e2e/oidc.sh            # run, then delete the cluster
#   KEEP=1 hack/e2e/oidc.sh     # leave the cluster up and print how to sign in
set -euo pipefail

CLUSTER=flux-retro-oidc
IMAGE=${IMAGE:-flux-retro:oidc-e2e}
# The versions this was last seen to pass with.
POCKET_ID_IMAGE=${POCKET_ID_IMAGE:-ghcr.io/pocket-id/pocket-id:v3.0.0}
TRAEFIK_CHART_VERSION=${TRAEFIK_CHART_VERSION:-43.2.0}
GATEWAY_API_VERSION=${GATEWAY_API_VERSION:-v1.7.0}
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
TMP=$(mktemp -d -t flux-retro-oidc.XXXXXX)
export KUBECONFIG=$TMP/kubeconfig
HTTPS_PORT=${HTTPS_PORT:-18443}
HTTP_PORT=${HTTP_PORT:-18080}
# Names under .localhost belong to nobody and need no DNS record on this
# machine. In the cluster, CoreDNS is told where the issuer's name leads.
ID_HOST=id.localhost
UI_HOST=flux-retro.localhost
ISSUER=https://$ID_HOST:$HTTPS_PORT
UI=https://$UI_HOST:$HTTPS_PORT
CLIENT_ID=flux-retro
API_KEY=$(LC_ALL=C tr -dc 'a-zA-Z0-9' </dev/urandom | head -c 32 || true)
CREATED=

say() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
fail() { printf '\n\033[31mFAIL: %s\033[0m\n' "$*" >&2; exit 1; }

cleanup() {
  code=$?
  if [ "$code" -ne 0 ] && [ -n "$CREATED" ]; then
    echo; echo "--- flux-retro ---"
    kubectl -n flux-retro get pods,httproute 2>/dev/null || true
    kubectl -n flux-retro logs deploy/flux-retro --tail=40 2>/dev/null || true
    echo "--- Pocket ID ---"
    kubectl -n pocket-id get pods,httproute 2>/dev/null || true
    kubectl -n pocket-id logs deploy/pocket-id --tail=40 2>/dev/null | grep -v 'Cron job' || true
    echo "--- Gateway ---"
    kubectl -n traefik get gateway,pods 2>/dev/null || true
    kubectl -n traefik logs deploy/traefik --tail=20 2>/dev/null | cut -c1-300 || true
    echo "--- events ---"
    kubectl get events -A --field-selector type=Warning 2>/dev/null | tail -15 || true
  fi
  if [ -z "$CREATED" ]; then
    rm -rf "$TMP"
  elif [ -z "${KEEP:-}" ]; then
    kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
    rm -rf "$TMP"
  else
    cat <<EOF

Cluster "$CLUSTER" is still running.
  export KUBECONFIG=$KUBECONFIG
  open $UI        # the certificate authority is $TMP/tls/ca.crt
  kind delete cluster --name $CLUSTER && rm -rf $TMP      # when done
To sign in as alice or bob without a passkey, open one of these first. They
are Pocket ID login codes, which last 15 minutes and work once:
EOF
    for who in alice bob; do
      id=$(cat "$TMP/$who.id" 2>/dev/null || true)
      [ -z "$id" ] || echo "  $who: $ISSUER/lc/$(login_code "$id" 2>/dev/null || echo '(Pocket ID did not answer)')"
    done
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

# curl as a browser on this machine would reach the Gateway: both names lead
# to the ports kind publishes on loopback, and the test's CA is trusted.
curl_() {
  curl -sS --cacert "$TMP/tls/ca.crt" \
    --resolve "$ID_HOST:$HTTPS_PORT:127.0.0.1" --resolve "$UI_HOST:$HTTPS_PORT:127.0.0.1" \
    --resolve "$UI_HOST:$HTTP_PORT:127.0.0.1" "$@"
}
# as WHO curl-arguments...   (the browser of one person: a cookie jar each)
as() { local who=$1; shift; curl_ -b "$TMP/$who.jar" -c "$TMP/$who.jar" "$@"; }
# status_of curl-arguments...   -> the HTTP status; the body goes to $TMP/body
status_of() { curl_ -o "$TMP/body" -w '%{http_code}' "$@"; }
# next_of curl-arguments...   -> where the response redirects to
next_of() { curl_ -o /dev/null -w '%{redirect_url}' "$@"; }
# pocket_id METHOD PATH [JSON]   (Pocket ID's admin API, with the static API key)
pocket_id() {
  local method=$1 path=$2 body=${3:-}
  curl_ -f -X "$method" "$ISSUER$path" -H "X-API-Key: $API_KEY" -H 'Content-Type: application/json' ${body:+--data "$body"}
}
login_code() { pocket_id POST "/api/admin/users/$1/one-time-access-token" '{}' | jq -r .token; }
cookie_of() { awk -v n="$2" '$6 == n {print $7}' "$TMP/$1.jar"; }
me() { as "$1" "$UI/api/v1/me"; }
workloads() { as "$1" "$UI/api/v1/workloads"; }
# write WHO NAMESPACE   -> the status of asking to automate that namespace's workload
write() {
  as "$1" -o "$TMP/body" -w '%{http_code}' -X PUT "$UI/api/v1/workloads/$2/podinfo/automation?dryRun=true" \
    -H "X-CSRF-Token: $(me "$1" | jq -r .csrfToken)" -H 'Content-Type: application/json' --data '{"automated":true}'
}

# sign_in WHO   Walks the authorization-code flow as a browser does, with a
# login code where a person would use a passkey.
sign_in() {
  local who=$1 id to interaction step answer status
  id=$(cat "$TMP/$who.id")
  rm -f "$TMP/$who.jar"

  # flux-retro sends an anonymous browser to /auth/login, and that to the issuer.
  to=$(as "$who" -o /dev/null -w '%{redirect_url}' "$UI/")
  [ "$to" = "$UI/auth/login?return_to=%2F" ] || fail "the page did not send $who to sign-in, but to: $to"
  to=$(as "$who" -o /dev/null -w '%{redirect_url}' "$to")
  case "$to" in
    "$ISSUER/authorize?"*) ;;
    *) fail "/auth/login did not redirect to the issuer's authorization endpoint, but to: $to" ;;
  esac
  for want in response_type=code "client_id=$CLIENT_ID" code_challenge_method=S256 code_challenge= state= nonce= \
    "redirect_uri=https%3A%2F%2F$UI_HOST%3A$HTTPS_PORT%2Fauth%2Fcallback" scope=openid+profile+email+groups; do
    case "$to" in *"$want"*) ;; *) fail "the authorization request lacks $want: $to" ;; esac
  done

  # Pocket ID: nobody is signed in, so it opens an interaction and shows its sign-in page.
  to=$(as "$who" -o /dev/null -w '%{redirect_url}' "$to")
  case "$to" in
    "$ISSUER/interaction?interaction="*) interaction=${to##*interaction=} ;;
    *) fail "Pocket ID did not ask $who to sign in, but redirected to: $to" ;;
  esac
  status=$(as "$who" -o "$TMP/body" -w '%{http_code}' -X POST "$ISSUER/api/one-time-access-token" \
    -H 'Content-Type: application/json' --data "{\"token\":\"$(login_code "$id")\"}")
  [ "$status" = 200 ] || { cat "$TMP/body"; fail "Pocket ID refused the login code of $who (HTTP $status)"; }

  # The page then confirms each step Pocket ID asks for: signed in, and
  # consent the first time this person uses the client.
  step=authenticate to=
  while [ -z "$to" ]; do
    answer=$(as "$who" -X POST "$ISSUER/api/oidc/interactions/$interaction/complete" \
      -H 'Content-Type: application/json' --data "{\"step\":\"$step\"}")
    to=$(echo "$answer" | jq -r '.redirectUrl // empty')
    [ -n "$to" ] && break
    [ "$(echo "$answer" | jq -r '.interaction.currentStep // empty')" != "$step" ] || fail "Pocket ID did not accept the $step step: $answer"
    step=$(echo "$answer" | jq -r '.interaction.currentStep // empty')
    [ -n "$step" ] || fail "Pocket ID did not accept the interaction: $answer"
  done

  # Back through the authorization endpoint to flux-retro's callback, with a code.
  to=$(as "$who" -o /dev/null -w '%{redirect_url}' "$ISSUER$to")
  case "$to" in
    "$UI/auth/callback?"*code=*) ;;
    *) fail "Pocket ID did not send $who back to the callback with a code, but to: $to" ;;
  esac
  status=$(as "$who" -D "$TMP/$who.callback" -o "$TMP/body" -w '%{http_code}' "$to")
  [ "$status" = 302 ] || { cat "$TMP/body"; fail "flux-retro refused the sign-in of $who (HTTP $status)"; }
  echo "ok: $who signed in"
}

for tool in docker kind kubectl helm flux openssl curl jq; do
  command -v "$tool" >/dev/null || fail "$tool is not installed"
done
if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  fail "a kind cluster named $CLUSTER already exists, perhaps kept by an earlier run. Delete it first: kind delete cluster --name $CLUSTER"
fi

say "image"
docker build -q -t "$IMAGE" "$ROOT"   # always: never test a stale image

say "certificate authority, and one certificate for both host names"
mkdir "$TMP/tls"
cat >"$TMP/tls/openssl.cnf" <<EOF
[req]
distinguished_name = dn
prompt = no
[dn]
CN = flux-retro e2e CA
[ca]
basicConstraints = critical, CA:TRUE
keyUsage = critical, keyCertSign, cRLSign
subjectKeyIdentifier = hash
[leaf]
basicConstraints = critical, CA:FALSE
keyUsage = critical, digitalSignature, keyEncipherment
extendedKeyUsage = serverAuth
subjectAltName = DNS:$ID_HOST, DNS:$UI_HOST
EOF
openssl req -x509 -newkey rsa:2048 -nodes -sha256 -days 7 -config "$TMP/tls/openssl.cnf" -extensions ca \
  -keyout "$TMP/tls/ca.key" -out "$TMP/tls/ca.crt" 2>/dev/null
openssl req -new -newkey rsa:2048 -nodes -config "$TMP/tls/openssl.cnf" -subj "/CN=$UI_HOST" \
  -keyout "$TMP/tls/tls.key" -out "$TMP/tls/tls.csr" 2>/dev/null
openssl x509 -req -in "$TMP/tls/tls.csr" -CA "$TMP/tls/ca.crt" -CAkey "$TMP/tls/ca.key" -CAserial "$TMP/tls/ca.srl" -CAcreateserial \
  -sha256 -days 7 -extfile "$TMP/tls/openssl.cnf" -extensions leaf -out "$TMP/tls/tls.crt" 2>/dev/null
openssl verify -CAfile "$TMP/tls/ca.crt" "$TMP/tls/tls.crt"

say "kind cluster $CLUSTER (kubeconfig: $KUBECONFIG)"
cat >"$TMP/kind.yaml" <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    extraPortMappings:
      - {containerPort: 30443, hostPort: $HTTPS_PORT, listenAddress: "127.0.0.1", protocol: TCP}
      - {containerPort: 30080, hostPort: $HTTP_PORT, listenAddress: "127.0.0.1", protocol: TCP}
EOF
kind create cluster --name "$CLUSTER" --kubeconfig "$KUBECONFIG" --config "$TMP/kind.yaml" --wait 120s
CREATED=1
kind load docker-image "$IMAGE" --name "$CLUSTER"

say "Flux, with the image controllers"
flux install --components=source-controller,kustomize-controller \
  --components-extra=image-reflector-controller,image-automation-controller

say "Gateway API $GATEWAY_API_VERSION, and Traefik with an HTTP and an HTTPS listener"
kubectl apply -f "https://github.com/kubernetes-sigs/gateway-api/releases/download/$GATEWAY_API_VERSION/standard-install.yaml" >/dev/null
kubectl create namespace traefik
kubectl -n traefik create secret tls gateway-tls --cert="$TMP/tls/tls.crt" --key="$TMP/tls/tls.key"
cat >"$TMP/traefik.yaml" <<EOF
providers:
  kubernetesGateway: {enabled: true}
  kubernetesIngress: {enabled: false}
  kubernetesCRD: {enabled: false}
ingressRoute:
  dashboard: {enabled: false}
gateway:
  listeners:
    web:
      namespacePolicy: {from: All}
    websecure:
      port: 8443
      protocol: HTTPS
      namespacePolicy: {from: All}
      certificateRefs:
        - name: gateway-tls
# One port number for a listener everywhere: on this machine, where kind
# publishes the node port, and in the cluster, on the Service. So the issuer
# has the same URL for the browser and for flux-retro's pod.
service:
  spec: {type: NodePort}
ports:
  web: {exposedPort: $HTTP_PORT, nodePort: 30080}
  websecure: {exposedPort: $HTTPS_PORT, nodePort: 30443}
EOF
helm install traefik oci://ghcr.io/traefik/helm/traefik --version "$TRAEFIK_CHART_VERSION" \
  --namespace traefik --values "$TMP/traefik.yaml" --wait --timeout 300s >/dev/null
kubectl -n traefik wait gateway/traefik-gateway --for=condition=Programmed --timeout=120s

say "DNS in the cluster: the issuer's name leads to the Gateway, as it does for the browser"
kubectl -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}' \
  | awk -v rule="    rewrite name $ID_HOST traefik.traefik.svc.cluster.local" '{print} /^ *ready *$/ {print rule}' >"$TMP/Corefile"
grep -q "rewrite name $ID_HOST" "$TMP/Corefile" || fail "could not add the rewrite rule to the Corefile"
kubectl -n kube-system create configmap coredns --from-file=Corefile="$TMP/Corefile" --dry-run=client -o yaml \
  | kubectl -n kube-system replace -f - >/dev/null
kubectl -n kube-system rollout restart deployment/coredns >/dev/null
kubectl -n kube-system rollout status deployment/coredns --timeout=120s

say "Pocket ID ($POCKET_ID_IMAGE) behind the HTTPS listener, as $ISSUER"
kubectl create namespace pocket-id
kubectl -n pocket-id create secret generic pocket-id \
  --from-literal=encryption-key="$(openssl rand -base64 32)" --from-literal=static-api-key="$API_KEY"
kubectl -n pocket-id apply -f - <<EOF
apiVersion: apps/v1
kind: Deployment
metadata: {name: pocket-id}
spec:
  selector: {matchLabels: {app: pocket-id}}
  template:
    metadata: {labels: {app: pocket-id}}
    spec:
      securityContext: {fsGroup: 65532}
      containers:
        - name: pocket-id
          image: $POCKET_ID_IMAGE
          env:
            - {name: APP_URL, value: "$ISSUER"}
            - {name: TRUST_PROXY, value: "true"}
            - {name: ANALYTICS_DISABLED, value: "true"}
            - {name: VERSION_CHECK_DISABLED, value: "true"}
            - name: ENCRYPTION_KEY
              valueFrom: {secretKeyRef: {name: pocket-id, key: encryption-key}}
            - name: STATIC_API_KEY
              valueFrom: {secretKeyRef: {name: pocket-id, key: static-api-key}}
          ports: [{containerPort: 1411}]
          readinessProbe: {httpGet: {path: /healthz, port: 1411}, periodSeconds: 3}
          volumeMounts:
            - {name: data, mountPath: /app/data}
            - {name: cache, mountPath: /app/cache}
      volumes:
        - {name: data, emptyDir: {}}
        - {name: cache, emptyDir: {}}
---
apiVersion: v1
kind: Service
metadata: {name: pocket-id}
spec:
  selector: {app: pocket-id}
  ports: [{port: 1411, targetPort: 1411}]
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: pocket-id}
spec:
  parentRefs: [{name: traefik-gateway, namespace: traefik, sectionName: websecure}]
  hostnames: ["$ID_HOST"]
  rules:
    - backendRefs: [{name: pocket-id, port: 1411}]
EOF
kubectl -n pocket-id rollout status deploy/pocket-id --timeout=300s
wait_for "Pocket ID answers through the Gateway, over HTTPS" 120 curl_ -f "$ISSUER/.well-known/openid-configuration"
curl_ -f "$ISSUER/.well-known/openid-configuration" >"$TMP/discovery.json"
jq '{issuer, authorization_endpoint, token_endpoint, end_session_endpoint, code_challenge_methods_supported, scopes_supported, claims_supported}' "$TMP/discovery.json"
jq -e --arg issuer "$ISSUER" '.issuer == $issuer and (.code_challenge_methods_supported | index("S256")) and (.scopes_supported | index("groups"))
  and (.end_session_endpoint | startswith($issuer))' "$TMP/discovery.json" >/dev/null || fail "the discovery document is not what flux-retro needs"
echo "Pocket ID $(pocket_id GET /api/version/current | jq -r .currentVersion)"

say "Pocket ID: two groups, a person in each, and the client; alice's address is verified, bob's is not"
for pair in alice:team-a bob:team-b; do
  who=${pair%%:*} group=${pair##*:}
  verified=false; [ "$who" = alice ] && verified=true
  gid=$(pocket_id POST /api/admin/user-groups "{\"name\":\"$group\",\"friendlyName\":\"$group\"}" | jq -r .id)
  pocket_id POST /api/admin/users "{\"username\":\"$who\",\"email\":\"$who@example.com\",\"firstName\":\"$who\",\"lastName\":\"Example\",\"displayName\":\"$who Example\",\"emailVerified\":$verified}" \
    | jq -r .id >"$TMP/$who.id"
  pocket_id PUT "/api/admin/user-groups/$gid/users" "{\"userIds\":[\"$(cat "$TMP/$who.id")\"]}" \
    | jq -r '"\(.users[0].username) is in \(.name)"'
done
pocket_id POST /api/admin/clients "{\"id\":\"$CLIENT_ID\",\"name\":\"flux-retro\",\"callbackURLs\":[\"$UI/auth/callback\"],\"logoutCallbackURLs\":[\"$UI/\"],\"pkceEnabled\":true}" >"$TMP/client.json"
jq '{id, callbackURLs, logoutCallbackURLs, isPublic, pkceEnabled}' "$TMP/client.json"
CLIENT_SECRET=$(jq -r '.createdSecret.secret // empty' "$TMP/client.json")
[ -n "$CLIENT_SECRET" ] || CLIENT_SECRET=$(pocket_id POST "/api/admin/clients/$CLIENT_ID/secrets" '{}' | jq -r .secret)
[ -n "$CLIENT_SECRET" ] && [ "$CLIENT_SECRET" != null ] || fail "Pocket ID gave no client secret"

say "two namespaces with a workload each; Kubernetes RBAC for the two groups"
for ns in team-a team-b; do
  kubectl create namespace "$ns"
  kubectl -n "$ns" create deployment podinfo --image=ghcr.io/stefanprodan/podinfo:6.5.0
done
# team-a may change what is in its namespace; team-b may only look at its own.
kubectl -n team-a create rolebinding flux-retro-team-a --clusterrole=edit --group=team-a
kubectl -n team-b create rolebinding flux-retro-team-b --clusterrole=view --group=team-b

# route_accepted LISTENER   (the Gateway accepted flux-retro's route on that listener)
route_accepted() {
  kubectl -n flux-retro get httproute flux-retro -o json | jq -e --arg listener "$1" '[.status.parents[]?
    | select(.parentRef.sectionName == $listener) | .conditions[] | select(.type == "Accepted" and .status == "True")] | length == 1'
}
# plain_http PATH   -> the status of the HTTP listener for flux-retro's host name
plain_http() { status_of "http://$UI_HOST:$HTTP_PORT$1"; }

say "flux-retro (chart), as it is on a home network: LAN mode, behind the HTTP listener"
kubectl create namespace flux-retro
cat >"$TMP/lan.yaml" <<EOF
image: {repository: "${IMAGE%%:*}", tag: "${IMAGE##*:}", pullPolicy: Never}
lanMode:
  enabled: true
httpRoute:
  enabled: true
  parentRefs:
    - {name: traefik-gateway, namespace: traefik, sectionName: web}
  hostnames:
    - $UI_HOST
EOF
helm install flux-retro "$ROOT/charts/flux-retro" --namespace flux-retro --values "$TMP/lan.yaml" --wait --timeout 180s >/dev/null
wait_for "the Gateway accepted flux-retro's route on the HTTP listener" 60 route_accepted web
serves_lan_mode() { [ "$(plain_http /api/v1/me)" = 200 ] && jq -e '.authMode == "lan"' "$TMP/body"; }
wait_for "flux-retro answers in LAN mode, over plain HTTP, without sign-in" 120 serves_lan_mode

say "0. from LAN mode to sign-in through Pocket ID in one step: one helm upgrade (DEP-14)"
kubectl -n flux-retro create secret generic flux-retro-oidc \
  --from-literal=oidc-client-secret="$CLIENT_SECRET" --from-literal=session-key="$(openssl rand -base64 32)"
kubectl -n flux-retro create configmap flux-retro-oidc-ca --from-file=ca.crt="$TMP/tls/ca.crt"
cat >"$TMP/values.yaml" <<EOF
image: {repository: "${IMAGE%%:*}", tag: "${IMAGE##*:}", pullPolicy: Never}
oidc:
  issuerURL: $ISSUER
  clientID: $CLIENT_ID
  redirectURL: $UI/auth/callback
  existingSecret: flux-retro-oidc
  usernameClaim: preferred_username
  caBundle:
    configMap: flux-retro-oidc-ca
httpRoute:
  enabled: true
  parentRefs:
    - {name: traefik-gateway, namespace: traefik, sectionName: websecure}
  hostnames:
    - $UI_HOST
EOF
helm upgrade flux-retro "$ROOT/charts/flux-retro" --namespace flux-retro --values "$TMP/values.yaml" --wait --timeout 180s >/dev/null
wait_for "the Gateway accepted flux-retro's route on the HTTPS listener" 60 route_accepted websecure
wait_for "flux-retro answers through the Gateway, over HTTPS, as $UI" 120 curl_ -f "$UI/static/app.js"
left_plain_http() { [ "$(plain_http /api/v1/me)" = 404 ]; }
wait_for "the HTTP listener stopped serving it" 60 left_plain_http

say "1. without a session: the API answers 401, the page goes to sign-in (AUTH-6)"
for path in /api/v1/me /api/v1/workloads /api/v1/history /api/v1/setup; do
  status=$(status_of "$UI$path")
  [ "$status" = 401 ] || fail "GET $path without a session answered $status"
  jq -e '.error.code == "Unauthenticated"' "$TMP/body" >/dev/null || fail "GET $path: the 401 is not flux-retro's"
done
status=$(status_of -X PUT "$UI/api/v1/workloads/team-a/podinfo/automation" -H 'Content-Type: application/json' --data '{"automated":true}')
[ "$status" = 401 ] || fail "a write without a session answered $status"
status=$(status_of -H 'Cookie: fluxretro_session=not-a-session' "$UI/api/v1/workloads")
[ "$status" = 401 ] || fail "a made-up session cookie answered $status"
[ "$(next_of "$UI/")" = "$UI/auth/login?return_to=%2F" ] || fail "the page does not redirect to sign-in"
echo "ok"

say "2. over plain HTTP the host name does not serve the app, which it did in LAN mode"
for path in / /api/v1/me /auth/login /static/app.js; do
  status=$(plain_http "$path")
  [ "$status" = 404 ] || fail "http://$UI_HOST:$HTTP_PORT$path answered $status; the route must be on the HTTPS listener only"
  ! grep -q 'flux-retro' "$TMP/body" || fail "plain HTTP served something of flux-retro at $path"
done
echo "ok: the HTTP listener answers 404 for $UI_HOST"

say "3. sign in through Pocket ID: authorization code, PKCE, the callback (AUTH-1, AUTH-2)"
sign_in alice
sign_in bob
for who in alice bob; do
  cookie=$(tr -d '\r' <"$TMP/$who.callback" | grep -i '^set-cookie: fluxretro_session=') || fail "the callback set no session cookie for $who"
  for attribute in Secure HttpOnly SameSite=Lax 'Path=/'; do
    echo "$cookie" | grep -qi "; $attribute" || fail "the session cookie of $who is not $attribute: $cookie"
  done
done
echo "ok: the session cookie is Secure, HttpOnly and SameSite=Lax (AUTH-3)"

say "4. who they are: the user name and the groups Pocket ID has (AUTH-5); only a verified address is kept (AUTH-15)"
for pair in alice:team-a:alice@example.com bob:team-b:; do
  IFS=: read -r who group email <<<"$pair"
  me "$who" | jq -c '{username, name, email, groups, authMode}'
  me "$who" | jq -e --arg who "$who" --arg group "$group" --arg email "$email" '.username == $who and .groups == [$group] and (.email // "") == $email
    and .name == ($who + " Example") and .authMode == "oidc" and (.authDisabled | not) and (.csrfToken | length > 20)' >/dev/null \
    || fail "$who is not who Pocket ID says"
done
kubectl -n flux-retro logs deploy/flux-retro | grep '^{' | jq -c 'select(.msg == "signed in") | del(.ts)' | tee "$TMP/signins"
for pair in alice:team-a bob:team-b; do
  IFS=: read -r who group <<<"$pair"
  jq -e -s --arg who "$who" --arg group "$group" \
    'map(select(.username == $who)) | length == 1 and (.[0] | .groups == [$group] and (keys - ["level", "logger", "msg", "username", "groups", "caller"] | length == 0))' \
    "$TMP/signins" >/dev/null || fail "the sign-in of $who is not logged once, with the user name and groups and nothing else (AUTH-16)"
done
echo "ok: each sign-in is logged with the user name and groups (AUTH-16)"

say "5. each sees the namespace their group is bound to, and no other (AUTHZ-1)"
for pair in alice:team-a bob:team-b; do
  who=${pair%%:*} ns=${pair##*:}
  workloads "$who" | jq -c '[.workloads[] | {workload: (.namespace + "/" + .name), canWrite}]'
  workloads "$who" | jq -e --arg ns "$ns" '[.workloads[].namespace] == [$ns]' >/dev/null || fail "$who does not see exactly the workload of $ns"
done
workloads alice | jq -e '.workloads[0].canWrite' >/dev/null || fail "alice may not change team-a's workload, though her group has edit"
workloads bob | jq -e '.workloads[0].canWrite | not' >/dev/null || fail "bob may change team-b's workload, though his group has only view"

say "6. a write without the Kubernetes permission is refused (AUTHZ-2, AUTH-7)"
status=$(write bob team-b); echo "bob, who may only view team-b  ->  $status $(cat "$TMP/body")"
[ "$status" = 403 ] && jq -e '.error.code == "Forbidden"' "$TMP/body" >/dev/null || fail "expected 403 Forbidden"
status=$(write bob team-a); echo "bob, who cannot see team-a      ->  $status $(cat "$TMP/body")"
[ "$status" = 404 ] || fail "expected 404: a namespace bob cannot see must look empty to him"
status=$(write alice team-b); echo "alice, who cannot see team-b    ->  $status $(cat "$TMP/body")"
[ "$status" = 404 ] || fail "expected 404"
status=$(as alice -o "$TMP/body" -w '%{http_code}' -X PUT "$UI/api/v1/workloads/team-a/podinfo/automation?dryRun=true" \
  -H 'Content-Type: application/json' --data '{"automated":true}'); echo "alice, without the CSRF token   ->  $status $(cat "$TMP/body")"
[ "$status" = 403 ] && jq -e '.error.code == "CSRF"' "$TMP/body" >/dev/null || fail "expected 403 CSRF"
# Allowed by Kubernetes, so it gets as far as the workload itself, which no
# Flux Kustomization applies: refused for that reason, not for who asks.
status=$(write alice team-a); echo "alice, who may edit team-a      ->  $status $(cat "$TMP/body")"
[ "$status" = 409 ] && jq -e '.error.code == "Unmanaged"' "$TMP/body" >/dev/null || fail "expected 409 Unmanaged: alice is allowed, the workload is not from Git"

say "7. sign out: the session ends at flux-retro and at Pocket ID (AUTH-11, AUTH-12)"
old=$(cookie_of alice fluxretro_session)
[ -n "$old" ] || fail "alice has no session cookie to sign out of"
[ "$(as alice -o /dev/null -w '%{http_code}' "$ISSUER/api/users/me")" = 200 ] || fail "alice is not signed in at Pocket ID"
status=$(as alice -o "$TMP/signout.json" -w '%{http_code}' -X POST "$UI/auth/logout" -H "X-CSRF-Token: $(me alice | jq -r .csrfToken)")
[ "$status" = 200 ] || { cat "$TMP/signout.json"; fail "sign-out answered $status"; }
[ -z "$(cookie_of alice fluxretro_session)" ] || fail "sign-out did not clear the session cookie"
status=$(status_of -H "Cookie: fluxretro_session=$old" "$UI/api/v1/me")
[ "$status" = 401 ] || fail "the session cookie still works after sign-out (HTTP $status)"
echo "ok: the cookie alice had is refused"
to=$(jq -r '.redirect // empty' "$TMP/signout.json")
case "$to" in
  "$(jq -r .end_session_endpoint "$TMP/discovery.json")?"*id_token_hint=*) ;;
  *) fail "sign-out does not send the browser to the issuer's end_session_endpoint with an id_token_hint, but to: ${to%%id_token_hint=*}" ;;
esac
to=$(as alice -o /dev/null -w '%{redirect_url}' "$to")
[ "$to" = "$UI/" ] || fail "Pocket ID did not end the session and send alice back to $UI/, but to: $to"
[ "$(as alice -o /dev/null -w '%{http_code}' "$ISSUER/api/users/me")" = 401 ] || fail "alice is still signed in at Pocket ID"
echo "ok: Pocket ID ended its session too, and sent the browser back to $UI/"
# Back at the page she is nobody: sign-in starts again, and Pocket ID asks who she is.
to=$(as alice -o /dev/null -w '%{redirect_url}' "$UI/auth/login")
to=$(as alice -o /dev/null -w '%{redirect_url}' "$to")
case "$to" in "$ISSUER/interaction?interaction="*) ;; *) fail "after sign-out Pocket ID did not ask alice to sign in again: $to" ;; esac
me bob | jq -e '.username == "bob"' >/dev/null || fail "signing alice out ended the session of bob"
echo "ok: bob is still signed in"

printf '\n\033[32mPASS\033[0m\n'
