#!/usr/bin/env bash
# Layer S (SCN-OPS-002): applies the kustomize base in deploy/k8s/base to a kind cluster, with PostgreSQL and MinIO
# outside the cluster, waits until the pods are ready, and runs the Compose quickstart check against it.
# It needs kind, kubectl, Docker and the image ghcr.io/alternayte/parley:latest (just image).
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
reports="${PARLEY_REPORTS:-tmp/reports}"
mkdir -p "$reports"
report="$reports/k8s.jsonl"
: > "$report"

cluster=parley-smoke
image="${PARLEY_IMAGE:-ghcr.io/alternayte/parley:latest}"
queuebox_image=ghcr.io/alternayte/queuebox:0.9.2
pg=parley-smoke-pg
s3=parley-smoke-s3
work=""
forward_pid=""

cleanup() {
  [ -n "$forward_pid" ] && kill "$forward_pid" 2>/dev/null || true
  kind delete cluster --name "$cluster" >/dev/null 2>&1 || true
  docker rm -f "$pg" "$s3" >/dev/null 2>&1 || true
  [ -n "$work" ] && rm -rf "$work"
  return 0
}
cleanup
trap cleanup EXIT
mkdir -p tmp && work="$(cd "$(mktemp -d tmp/k8s.XXXXXX)" && pwd)"

fail() {
  echo "k8s smoke: $1" >&2
  kubectl get pods -o wide 2>&1 || true
  kubectl logs job/parley-migrate --tail=40 2>&1 || true
  kubectl logs deploy/parley --all-containers --tail=40 2>&1 || true
  kubectl logs deploy/queuebox --tail=40 2>&1 || true
  echo "{\"scn\":\"SCN-OPS-002\",\"pass\":false,\"reason\":\"$1\"}" >> "$report"
  cat "$report"
  exit 1
}

secret() { head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
pg_password=$(secret) owner_password=$(secret) app_password=$(secret) queuebox_password=$(secret)
deliver_token=$(secret) qb_admin_token=$(secret) ingest_token=$(secret) s3_password=$(secret)
master_key=$(head -c 32 /dev/urandom | base64) anchor_key=$(head -c 32 /dev/urandom | base64)

kind create cluster --name "$cluster" --wait 180s >/dev/null 2>&1 || fail "kind could not create the cluster"
kubectl config use-context "kind-$cluster" >/dev/null

# External services on the Docker network of the kind nodes, so pods reach them by container name.
docker run -d --name "$pg" --network kind -e POSTGRES_DB=parley -e POSTGRES_PASSWORD="$pg_password" postgres:17-bookworm >/dev/null
docker run -d --name "$s3" --network kind -p 127.0.0.1::9000 -e MINIO_ROOT_USER=parley -e MINIO_ROOT_PASSWORD="$s3_password" \
  cgr.dev/chainguard/minio:latest server /data >/dev/null

i=0
until docker exec "$pg" pg_isready -U postgres -d parley >/dev/null 2>&1; do
  i=$((i + 1)); [ "$i" -gt 60 ] && fail "PostgreSQL did not start"; sleep 1
done
sleep 2
docker exec -i "$pg" psql -U postgres -d parley -q -v owner_password="$owner_password" -v app_password="$app_password" \
  -v queuebox_password="$queuebox_password" < deploy/sql/roles.sql

s3_port=$(docker port "$s3" 9000/tcp | head -1 | sed 's/.*://')
i=0
until curl -fsS --aws-sigv4 "aws:amz:us-east-1:s3" --user "parley:$s3_password" -X PUT "http://127.0.0.1:$s3_port/parley" >/dev/null 2>&1; do
  i=$((i + 1)); [ "$i" -gt 60 ] && fail "MinIO did not start"; sleep 1
done

docker image inspect "$queuebox_image" >/dev/null 2>&1 || docker pull "$queuebox_image" >/dev/null
kind load docker-image --name "$cluster" "$image" "$queuebox_image" >/dev/null

db="$pg:5432/parley?sslmode=disable"
kubectl create secret generic parley \
  --from-literal=PARLEY_DATABASE_URL="postgres://parley_app:$app_password@$db" \
  --from-literal=PARLEY_MASTER_KEY="$master_key" \
  --from-literal=PARLEY_ANCHOR_KEY="$anchor_key" \
  --from-literal=PARLEY_DELIVER_TOKEN="$deliver_token" \
  --from-literal=PARLEY_QUEUEBOX_ADMIN_TOKEN="$qb_admin_token" \
  --from-literal=AWS_ACCESS_KEY_ID=parley \
  --from-literal=AWS_SECRET_ACCESS_KEY="$s3_password" >/dev/null
kubectl create secret generic parley-owner \
  --from-literal=PARLEY_OWNER_DATABASE_URL="postgres://parley_owner:$owner_password@$db" \
  --from-literal=PARLEY_MASTER_KEY="$master_key" >/dev/null
kubectl create secret generic queuebox \
  --from-literal=QUEUEBOX_DATABASE_URL="jdbc:postgresql://$pg:5432/parley?currentSchema=queuebox" \
  --from-literal=QUEUEBOX_DATABASE_USERNAME=queuebox \
  --from-literal=QUEUEBOX_DATABASE_PASSWORD="$queuebox_password" \
  --from-literal=QB_ADMIN_TOKEN="$qb_admin_token" \
  --from-literal=PARLEY_DELIVER_TOKEN="$deliver_token" \
  --from-literal=PARLEY_INGEST_TOKEN="$ingest_token" >/dev/null

# An overlay that sets the image under test and the store, as an operator's overlay does.
base="$(pwd)/deploy/k8s/base"
cat > "$work/kustomization.yaml" <<EOF
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - $(python3 -c 'import os,sys; print(os.path.relpath(sys.argv[1], sys.argv[2]))' "$base" "$work")
images:
  - name: ghcr.io/alternayte/parley
    newName: ${image%:*}
    newTag: ${image##*:}
configMapGenerator:
  - name: parley
    behavior: merge
    literals:
      - PARLEY_PUBLIC_URL=http://localhost:38080
      - PARLEY_STORAGE=s3://parley/uploads
      - PARLEY_S3_ENDPOINT=http://$s3:9000
EOF
cat >> "$work/kustomization.yaml" <<'EOF'
patches:
  - target:
      kind: Deployment
    patch: |-
      - op: add
        path: /spec/template/spec/containers/0/imagePullPolicy
        value: IfNotPresent
  - target:
      kind: Deployment
      name: parley
    patch: |-
      - op: add
        path: /spec/template/spec/initContainers/0/imagePullPolicy
        value: IfNotPresent
  - target:
      kind: Job
    patch: |-
      - op: add
        path: /spec/template/spec/containers/0/imagePullPolicy
        value: IfNotPresent
EOF
kubectl apply -k "$work" >/dev/null

kubectl wait --for=condition=complete job/parley-migrate --timeout=300s >/dev/null || fail "the migrate job did not complete"
kubectl rollout status deploy/queuebox --timeout=300s >/dev/null || fail "QueueBox did not become ready"
kubectl rollout status deploy/parley --timeout=300s >/dev/null || fail "the parley pods did not become ready"
ready=$(kubectl get deploy parley -o jsonpath='{.status.readyReplicas}')
[ "$ready" = "2" ] || fail "parley has $ready ready pods, not 2"
kubectl get pdb parley >/dev/null || fail "the PodDisruptionBudget is missing"

kubectl port-forward svc/parley 38080:8080 >/dev/null 2>&1 &
forward_pid=$!
i=0
until curl -fsS http://localhost:38080/readyz >/dev/null 2>&1; do
  i=$((i + 1)); [ "$i" -gt 30 ] && fail "the port forward to the Service did not answer"; sleep 1
done

if PARLEY_URL=http://localhost:38080 PARLEY_CLI="kubectl exec -i deploy/parley -c parley -- parley" sh deploy/quickstart.sh; then
  echo '{"scn":"SCN-OPS-002","pass":true}' >> "$report"
else
  fail "the quickstart failed"
fi
cat "$report"
