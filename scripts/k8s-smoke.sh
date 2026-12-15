#!/usr/bin/env bash
# Layer S (SCN-OPS-002, SCN-UX-008): runs the Kubernetes quickstart page word for word (scripts/run-doc.sh) on a kind
# cluster, with PostgreSQL and MinIO outside the cluster, then checks the replicas and the disruption budget.
# It needs kind, kubectl, Docker and the image ghcr.io/alternayte/parley:latest (just image).
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
root="$PWD"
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

cleanup() {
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
pg_password=$(secret) s3_password=$(secret)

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
s3_port=$(docker port "$s3" 9000/tcp | head -1 | sed 's/.*://')
i=0
until curl -fsS --aws-sigv4 "aws:amz:us-east-1:s3" --user "parley:$s3_password" -X PUT "http://127.0.0.1:$s3_port/parley" >/dev/null 2>&1; do
  i=$((i + 1)); [ "$i" -gt 60 ] && fail "MinIO did not start"; sleep 1
done

# The page installs ghcr.io/alternayte/parley:$PARLEY_VERSION; kind gets the image under test with that tag.
docker tag "$image" ghcr.io/alternayte/parley:smoke
for img in ghcr.io/alternayte/parley:smoke "$queuebox_image" postgres:17-bookworm; do
  docker image inspect "$img" >/dev/null 2>&1 || docker pull -q "$img" >/dev/null
done
kind load docker-image --name "$cluster" ghcr.io/alternayte/parley:smoke "$queuebox_image" postgres:17-bookworm >/dev/null

# The values that a reader sets in the block "Your values".
export PARLEY_VERSION=smoke DB_HOST="$pg" DB_NAME=parley DB_ADMIN_URL="postgres://postgres:$pg_password@$pg:5432/parley"
export S3_BUCKET=parley S3_ENDPOINT="http://$s3:9000" AWS_REGION=us-east-1 AWS_ACCESS_KEY_ID=parley
export AWS_SECRET_ACCESS_KEY="$s3_password" PARLEY_PUBLIC_URL=http://localhost:38080 LOCAL_PORT=38080
(cd "$work" && "$root/scripts/run-doc.sh" "$root/site/src/content/docs/quickstart/kubernetes.md") ||
  fail "the Kubernetes quickstart page failed"

ready=$(kubectl get deploy parley -o jsonpath='{.status.readyReplicas}')
[ "$ready" = "2" ] || fail "parley has $ready ready pods, not 2"
kubectl get pdb parley >/dev/null || fail "the PodDisruptionBudget is missing"

echo '{"scn":"SCN-OPS-002","pass":true}' >> "$report"
echo '{"scn":"SCN-UX-008","quickstart":"kubernetes","pass":true}' >> "$report"
cat "$report"
