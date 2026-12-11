#!/bin/sh
set -eu

# Use only a disposable database; this test writes and cleans up 10,000 records.
: "${TEST_DATABASE_URL:=postgres://flash_sale:local_development_only@127.0.0.1:15432/flash_sale_test?sslmode=disable}"
export TEST_DATABASE_URL
export FLASH_SALE_STRESS=1
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
cd "$script_dir/../backend"
go test -count=1 -v -run '^TestTenThousandPurchases$' ./internal/purchase
go test -count=1 -v -run '^TestHTTPStress$' ./internal/server
