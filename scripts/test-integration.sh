#!/bin/sh
set -eu

# Only use a disposable database; the tests apply migrations and create fixtures.
: "${TEST_DATABASE_URL:=postgres://flash_sale:local_development_only@127.0.0.1:15432/flash_sale_test?sslmode=disable}"
export TEST_DATABASE_URL
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
cd "$script_dir/../backend"
go test -race -count=1 -v ./...
go vet ./...
node --test "$script_dir/../frontend/tests/app.test.cjs"
