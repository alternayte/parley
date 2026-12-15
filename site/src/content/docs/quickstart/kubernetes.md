---
title: Kubernetes
description: Run Parley on a Kubernetes cluster with the kustomize base, an external PostgreSQL and an S3 store.
sidebar:
  order: 2
---

The kustomize base in `deploy/k8s/base` runs two Parley pods, QueueBox and a migrate job. PostgreSQL and the object
store are outside the cluster.

You need:

- `kubectl` with access to the cluster, and `git` and `openssl` on your machine.
- A PostgreSQL 17 database that the pods can reach, and an admin connection URL for it.
- An S3 bucket, or an S3-compatible store such as MinIO, and an access key for it.

## Set your values

Set these variables in your shell. Replace each value with your own.

```sh title="Your values"
export PARLEY_VERSION=1.0.0                     # the release to install
export DB_HOST=postgres.example.internal        # host name of PostgreSQL, as the pods see it
export DB_NAME=parley                           # the database
export DB_ADMIN_URL="postgres://postgres:secret@$DB_HOST:5432/$DB_NAME" # a user that can create roles
export S3_BUCKET=parley                         # the bucket for uploads
export S3_ENDPOINT=                             # empty for AWS S3, else the URL of the store
export AWS_REGION=us-east-1
export AWS_ACCESS_KEY_ID=parley
export AWS_SECRET_ACCESS_KEY=secret
export PARLEY_PUBLIC_URL=http://localhost:8080  # the URL that users open
export LOCAL_PORT=8080                          # the local port for the check below
```

## Get the deployment files

```sh
git clone https://github.com/alternayte/parley.git
```

## Make the database roles

The script `deploy/sql/roles.sql` makes the roles `parley_owner`, `parley_app` and `queuebox` with new passwords.
Run it once, as a pod in the cluster:

```sh
OWNER_PASSWORD=$(openssl rand -hex 24)
APP_PASSWORD=$(openssl rand -hex 24)
QUEUEBOX_PASSWORD=$(openssl rand -hex 24)
kubectl run parley-roles --rm -i --quiet --restart=Never --image=postgres:17-bookworm -- \
  psql "$DB_ADMIN_URL" -q -v ON_ERROR_STOP=1 -v owner_password="$OWNER_PASSWORD" -v app_password="$APP_PASSWORD" \
  -v queuebox_password="$QUEUEBOX_PASSWORD" < parley/deploy/sql/roles.sql
```

## Make the Secrets

Parley needs a master key, an anchor key and three tokens. Keep a copy of the master key outside the cluster: without
it, nobody can read the app secrets in the database.

```sh
MASTER_KEY=$(openssl rand -base64 32)
ANCHOR_KEY=$(openssl rand -base64 32)
DELIVER_TOKEN=$(openssl rand -hex 24)
ADMIN_TOKEN=$(openssl rand -hex 24)
INGEST_TOKEN=$(openssl rand -hex 24)
kubectl create secret generic parley \
  --from-literal=PARLEY_DATABASE_URL="postgres://parley_app:$APP_PASSWORD@$DB_HOST:5432/$DB_NAME?sslmode=disable" \
  --from-literal=PARLEY_MASTER_KEY="$MASTER_KEY" \
  --from-literal=PARLEY_ANCHOR_KEY="$ANCHOR_KEY" \
  --from-literal=PARLEY_DELIVER_TOKEN="$DELIVER_TOKEN" \
  --from-literal=PARLEY_QUEUEBOX_ADMIN_TOKEN="$ADMIN_TOKEN" \
  --from-literal=AWS_ACCESS_KEY_ID="$AWS_ACCESS_KEY_ID" \
  --from-literal=AWS_SECRET_ACCESS_KEY="$AWS_SECRET_ACCESS_KEY"
kubectl create secret generic parley-owner \
  --from-literal=PARLEY_OWNER_DATABASE_URL="postgres://parley_owner:$OWNER_PASSWORD@$DB_HOST:5432/$DB_NAME?sslmode=disable" \
  --from-literal=PARLEY_MASTER_KEY="$MASTER_KEY"
kubectl create secret generic queuebox \
  --from-literal=QUEUEBOX_DATABASE_URL="jdbc:postgresql://$DB_HOST:5432/$DB_NAME?currentSchema=queuebox" \
  --from-literal=QUEUEBOX_DATABASE_USERNAME=queuebox \
  --from-literal=QUEUEBOX_DATABASE_PASSWORD="$QUEUEBOX_PASSWORD" \
  --from-literal=QB_ADMIN_TOKEN="$ADMIN_TOKEN" \
  --from-literal=PARLEY_DELIVER_TOKEN="$DELIVER_TOKEN" \
  --from-literal=PARLEY_INGEST_TOKEN="$INGEST_TOKEN"
```

## Apply the base with your overlay

The overlay sets the image version, the public URL and the store.

```sh
mkdir parley-overlay
cat > parley-overlay/kustomization.yaml <<EOF
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - ../parley/deploy/k8s/base
images:
  - name: ghcr.io/alternayte/parley
    newTag: "$PARLEY_VERSION"
configMapGenerator:
  - name: parley
    behavior: merge
    literals:
      - PARLEY_PUBLIC_URL=$PARLEY_PUBLIC_URL
      - PARLEY_STORAGE=s3://$S3_BUCKET/uploads
      - PARLEY_S3_ENDPOINT=$S3_ENDPOINT
      - AWS_REGION=$AWS_REGION
EOF
kubectl apply -k parley-overlay
```

## Wait until Parley is ready

QueueBox makes its schema first. The job `parley-migrate` then applies the Parley migrations. The Parley pods wait in
their init container until the migrations are applied.

```sh
kubectl wait --for=condition=complete job/parley-migrate --timeout=300s
kubectl rollout status deploy/queuebox --timeout=300s
kubectl rollout status deploy/parley --timeout=300s
```

## Send a first message

Forward a local port to the Service and run the check script. It makes an app named `quickstart` with two users,
sends a message as one user and reads it as the other user.

```sh
kubectl port-forward svc/parley "$LOCAL_PORT:8080" >/dev/null &
sleep 3
PARLEY_URL="http://localhost:$LOCAL_PORT" PARLEY_CLI="kubectl exec -i deploy/parley -c parley -- parley" \
  sh parley/deploy/quickstart.sh
kill %1
```

## Next steps

- Expose only port `http` (8080) of the Service `parley` through your ingress. Port `internal` (8081) is for QueueBox.
- Make the first dashboard account: `kubectl exec -i deploy/parley -c parley -- parley admin create-user <email>`
  reads the password from standard input.
- Read [Operate Parley](/guides/operate/) for upgrades, backups and scaling.
