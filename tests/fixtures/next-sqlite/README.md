# Fixture: Next.js with SQLite

A synthetic project for tests, run without Docker: a Next.js application whose page lists the rows of `notes` in `data/app.db`, read with Node's built-in `node:sqlite`. slopack recognizes it by `package.json` and runs it with the `node` recipe: Node.js from `.nvmrc`, npm from `package-lock.json`. `.slopack.yaml` declares the database, so it is copied with SQLite's backup, and the checks that `verify --level application` runs.

## Start by hand

```sh
sqlite3 data/app.db < seed.sql
npm ci
npm run build
npm start
```
