#!/bin/sh
set -eu
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
project_dir=$(CDPATH= cd -- "$script_dir/.." && pwd)
cd "$project_dir/backend"
: "${DATABASE_URL:=postgres://flash_sale:local_development_only@127.0.0.1:15432/flash_sale?sslmode=disable}"
: "${LISTEN_ADDR:=127.0.0.1:18081}"
export DATABASE_URL LISTEN_ADDR
export ENABLE_LOCAL_AUTH=true
export FRONTEND_DIR="$project_dir/frontend"
go run ./cmd/migrate
go run ./cmd/demo
printf '本地演示：http://%s\n' "$LISTEN_ADDR"
exec go run ./cmd/server
