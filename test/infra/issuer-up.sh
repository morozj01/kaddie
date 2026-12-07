#!/usr/bin/env bash
# (Re)builds the mock OIDC issuer image and (re)starts its container on the
# kind network, then writes test/infra/.generated/<cluster>/oidc.json.
#
#   issuer-up.sh [cluster-name]
#
# ISSUER_USERS (space separated sub[=group,group]) are the people /authorize can
# sign in; any other login_hint signs in a user of that name with no groups.
# Default: operator@example.com in e2e-operators, the group the e2e chart binds
# to kaddie-operator, and limited@example.com in e2e-limited, which the kaddie-ui
# tests give fewer rights. ISSUER_ARGS adds raw oidc-issuer flags.
set -euo pipefail

CLUSTER="${1:-kaddie-e2e}"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
GEN="$ROOT/test/infra/.generated/$CLUSTER"
ISSUER_CONTAINER="$CLUSTER-oidc"
ISSUER_IMAGE="kaddie-oidc-issuer:dev"
ISSUER_USERS="${ISSUER_USERS:-operator@example.com=e2e-operators limited@example.com=e2e-limited}"

hostpath() { if command -v cygpath >/dev/null 2>&1; then cygpath -m "$1"; else echo "$1"; fi; }
[ -f "$GEN/tls.crt" ] || { echo "issuer-up: $GEN has no issuer certificate; run kind-up first" >&2; exit 1; }
GEN_DIR="$(hostpath "$GEN")"

echo "issuer-up: building the mock issuer image"
case "$(docker info --format '{{.Architecture}}')" in
  aarch64|arm64) GOARCH=arm64 ;;
  *) GOARCH=amd64 ;;
esac
mkdir -p "$GEN/image"
CGO_ENABLED=0 GOOS=linux GOARCH=$GOARCH go build -trimpath -o "$GEN/image/oidc-issuer" "$ROOT/test/mocks/oidc/cmd/oidc-issuer"
printf 'FROM scratch\nCOPY oidc-issuer /oidc-issuer\nENTRYPOINT ["/oidc-issuer"]\n' > "$GEN/image/Dockerfile"
docker build -q -t "$ISSUER_IMAGE" "$(hostpath "$GEN/image")" >/dev/null

echo "issuer-up: starting the mock issuer on the kind network"
args=()
for u in $ISSUER_USERS; do args+=(-user "$u"); done
read -ra extra <<< "${ISSUER_ARGS:-}"
args+=("${extra[@]}")
docker rm -f "$ISSUER_CONTAINER" >/dev/null 2>&1 || true
MSYS_NO_PATHCONV=1 docker run -d --name "$ISSUER_CONTAINER" --network kind --network-alias kaddie-oidc \
  -p 127.0.0.1::8443 -v "$GEN_DIR:/certs:ro" "$ISSUER_IMAGE" "${args[@]}" >/dev/null
PORT="$(docker port "$ISSUER_CONTAINER" 8443/tcp | head -1 | sed 's/.*://')"
HOST_URL="https://127.0.0.1:$PORT"
for _ in $(seq 1 30); do
  if curl -sf --cacert "$GEN/ca.crt" "$HOST_URL/healthz" >/dev/null; then break; fi
  sleep 1
done
curl -sf --cacert "$GEN/ca.crt" "$HOST_URL/healthz" >/dev/null || { echo "issuer-up: issuer not reachable at $HOST_URL" >&2; exit 1; }

cat > "$GEN/oidc.json" <<JSON
{
  "issuer": "https://kaddie-oidc:8443",
  "hostURL": "$HOST_URL",
  "caFile": "$(hostpath "$GEN/ca.crt")",
  "clientID": "kaddie-ui",
  "usernamePrefix": "oidc:",
  "groupsPrefix": "oidc:"
}
JSON
echo "issuer-up: issuer at $HOST_URL"
