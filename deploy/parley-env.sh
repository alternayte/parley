#!/bin/sh
# Builds the Parley connection URLs from the passwords in /secrets, then runs parley with the arguments.
set -eu
read_secret() { tr -d '\n' < "/secrets/$1"; }
db_host="${PARLEY_DB_HOST:-postgres}"
# PARLEY_DB_NAME selects another database of the same server, for example to check a backup with parley restore.
db_name="${PARLEY_DB_NAME:-parley}"
export PARLEY_DATABASE_URL="postgres://parley_app:$(read_secret app_password)@${db_host}:5432/${db_name}?sslmode=disable"
export PARLEY_OWNER_DATABASE_URL="postgres://parley_owner:$(read_secret owner_password)@${db_host}:5432/${db_name}?sslmode=disable"
export PARLEY_DELIVER_TOKEN="$(read_secret deliver_token)"
export PARLEY_QUEUEBOX_ADMIN_TOKEN="$(read_secret qb_admin_token)"
# Backup and restore read every row, which needs the database admin (forced row-level security, §17).
case "${1:-}" in
  backup | restore) export PARLEY_ADMIN_DATABASE_URL="postgres://postgres:$(read_secret postgres_password)@${db_host}:5432/${db_name}?sslmode=disable" ;;
esac
exec parley "$@"
