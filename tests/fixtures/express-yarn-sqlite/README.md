# Fixture: Express with SQLite, through Yarn 4

A synthetic project for tests, run without Docker: an Express application that returns the rows of `notes` in `data/app.db`, read with Node.js's own `node:sqlite`. It is a workspace: Express is a dependency of the package `packages/web`, which the application requires, so that an offline snapshot has to fetch what the manifests of the workspace name. slopack runs it with the `node` recipe: Node.js at the version of `.nvmrc`, Yarn at the version of `packageManager`, the dependencies of `yarn.lock`. Yarn installs them with Plug'n'Play, so the application reads them from Yarn's cache as long as it runs. `.slopack.yaml` declares the database and the checks that `verify --level application` runs.

## Start by hand

```sh
sqlite3 data/app.db < seed.sql
yarn install --immutable
yarn start
```
