#!/bin/sh
# Builds the Parley connection URLs from the passwords in /secrets, then runs parley with the arguments.
set -eu
read_secret() { tr -d '\n' < "/secrets/$1"; }
db_host="${PARLEY_DB_HOST:-postgres}"
export PARLEY_DATABASE_URL="postgres://parley_app:$(read_secret app_password)@${db_host}:5432/parley?sslmode=disable"
export PARLEY_OWNER_DATABASE_URL="postgres://parley_owner:$(read_secret owner_password)@${db_host}:5432/parley?sslmode=disable"
export PARLEY_DELIVER_TOKEN="$(read_secret deliver_token)"
export PARLEY_QUEUEBOX_ADMIN_TOKEN="$(read_secret qb_admin_token)"
exec parley "$@"
