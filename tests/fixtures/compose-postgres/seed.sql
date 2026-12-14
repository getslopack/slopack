create table items (
    id serial primary key,
    name text not null unique,
    created_at timestamptz not null default '2026-01-01T00:00:00Z'
);

-- Non-ASCII names show a broken encoding or collation after restore.
insert into items (name) values ('tea'), ('café'), ('чай');
