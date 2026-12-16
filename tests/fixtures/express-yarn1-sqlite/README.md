# Fixture: Express with SQLite, through Yarn 1

The application and workspace of [express-yarn-sqlite](../express-yarn-sqlite), with Yarn 1, which installs into `node_modules` and has other flags and another cache than later releases. Installing Yarn 1 through mise needs `gpg`, which checks its signature.

## Start by hand

```sh
sqlite3 data/app.db < seed.sql
yarn install --frozen-lockfile
yarn start
```
