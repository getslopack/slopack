#!/bin/sh
# Loads seed.sql into the running db service.
set -eu
cd "$(dirname "$0")/.."
docker compose exec -T db psql -X -q -v ON_ERROR_STOP=1 -U app -d app -f - < seed.sql
