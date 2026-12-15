# Fixture: Compose + PostgreSQL

A synthetic project for end-to-end tests: a PostgreSQL 17 service `db` with one database `app`, and a service `app` that stands in for an application. `app` is healthy only while it can read the seeded table from `db`, and answers HTTP on port 8080 with 200 if it can, 503 if not. `.slopack.yaml` declares application checks for `verify --level application`. Nothing is built; both services use `postgres:17-alpine`.

The password comes from `.env`, which slopack captures as a secret. `.env` is not committed; `.env.example` holds the synthetic value.

## Start by hand

```sh
docker pull postgres:17-alpine
cp .env.example .env
docker compose up --detach --wait db
scripts/seed.sh
docker compose up --detach --wait
```

Seed data is loaded by a script, not by `docker-entrypoint-initdb.d`: on a restored project the database must start empty so that slopack can restore into it.

Stop and remove everything, including the data volume:

```sh
docker compose down --volumes
```
