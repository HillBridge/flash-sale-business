#!/bin/sh
set -eu
# The test creates and drops a uniquely named disposable database.
: "${TEST_DATABASE_URL:=postgres://flash_sale:local_development_only@127.0.0.1:15432/flash_sale_test?sslmode=disable}"
export TEST_DATABASE_URL
export FLASH_SALE_GLOBAL_STRESS=1
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
cd "$script_dir/../backend"
go test -count=1 -v -run '^TestGlobalAdmissionAcrossProcesses$' ./integration
