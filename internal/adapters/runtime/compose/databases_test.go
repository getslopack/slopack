package compose

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

func TestUnsupportedDatabases(t *testing.T) {
	dir := project(t, "compose.yaml")
	for image, engine := range map[string]string{
		"registry:5000/library/mongo:7@sha256:0123": "MongoDB",
		"redis:7-alpine": "Redis", "redis/redis-stack-server:latest": "Redis", "valkey/valkey:8": "Valkey",
		"clickhouse/clickhouse-server:latest": "ClickHouse", "docker.elastic.co/elasticsearch/elasticsearch:8": "Elasticsearch",
		"opensearchproject/opensearch": "OpenSearch", "mcr.microsoft.com/mssql/server:2022-latest": "SQL Server",
		"cassandra": "Cassandra", "apache/couchdb": "CouchDB", "neo4j:5": "Neo4j", "cockroachdb/cockroach": "CockroachDB",
		"quay.io/bitnami/mongodb": "MongoDB", "influxdb:2": "InfluxDB", "couchbase/server": "Couchbase",
	} {
		t.Run(image, func(t *testing.T) {
			c, r := newCompose(t, Options{ProjectDir: dir})
			r.config = fmt.Sprintf(`{"services":{"store":{"image":%q}}}`, image)
			d, err := c.Discover(t.Context(), contracts.DiscoveryInput{})
			if err != nil || len(d.NotCaptured) != 1 || !strings.Contains(d.NotCaptured[0].Error(), engine) || len(d.Resources) != 1 {
				t.Fatal(d, err)
			}
			code(t, d.NotCaptured[0], CodeUnsupportedDatabase)
			servers, err := c.DatabaseServers(t.Context())
			if len(servers) != 0 || err != nil {
				t.Fatal(servers, err)
			}
		})
	}
}

func TestUnsupportedDatabaseMounts(t *testing.T) {
	dir := project(t, "compose.yaml")
	for _, target := range []string{"/data/db", "/var/lib/mongodb/", "/bitnami/redis/data", "/var/lib/clickhouse", "/var/opt/mssql/data",
		"/usr/share/elasticsearch/data", "/usr/share/opensearch/data", "/var/lib/cassandra", "/opt/couchdb/data", "/var/lib/neo4j/data", "/var/lib/postgresql/18/docker"} {
		c, r := newCompose(t, Options{ProjectDir: dir, Quiesce: true})
		r.config = fmt.Sprintf(`{"services":{"custom":{"image":"internal/store:1","volumes":[{"type":"volume","source":"state","target":%q}]}},"volumes":{"state":{}}}`, target)
		d, err := c.Discover(t.Context(), contracts.DiscoveryInput{})
		if err != nil || len(d.NotCaptured) != 1 || len(d.Resources) != 2 || d.Resources[1].ID != "storage:state" || !strings.Contains(d.NotCaptured[0].Error(), "storage:state") {
			t.Fatal(target, d, err)
		}
		code(t, d.NotCaptured[0], CodeUnsupportedDatabase)
	}
	c, r := newCompose(t, Options{ProjectDir: dir})
	r.config = `{"services":{"store":{"image":"mongo","volumes":[{"type":"volume","source":"state","target":"/data/db"},{"type":"volume","source":"state","target":"/data/configdb"}]},"app":{"image":"web","environment":{"MONGODB_URI":"mongodb://store:27017/private_db"}}},"volumes":{"state":{}}}`
	d, err := c.Discover(t.Context(), contracts.DiscoveryInput{})
	if err != nil || len(d.NotCaptured) != 1 || strings.Count(d.NotCaptured[0].Error(), "storage:state") != 1 {
		t.Fatal(d, err)
	}
}

func TestDatabaseClientsAndGenericPaths(t *testing.T) {
	c, r := newCompose(t, Options{ProjectDir: project(t, "compose.yaml")})
	r.config = `{"services":{
	"admin":{"image":"mongo-express","volumes":[{"type":"volume","source":"state","target":"/data"}]},
	"web":{"image":"registry/server:17","volumes":[{"type":"volume","source":"state","target":"/data/db-old"}]},
	"metrics":{"image":"redis-exporter"},"tools":{"image":"redis:7","entrypoint":["/usr/bin/redis-cli"]},
	"restore":{"image":"mongo:8","command":["mongorestore"]},
	"tool":{"image":"clickhouse/clickhouse-server","command":["clickhouse","client"]},
	"app":{"image":"custom-redis-web","environment":{"DATABASE_URL":"sqlite:///app.db","MONGODB_URI":"","REDIS_URL":null}}
	},"volumes":{"state":{}}}`
	d, err := c.Discover(t.Context(), contracts.DiscoveryInput{})
	if err != nil || len(d.NotCaptured)+len(d.Warnings) != 0 || len(d.Resources) != 2 {
		t.Fatal(d, err)
	}
}

func TestRebuildableCacheIsScoped(t *testing.T) {
	dir := project(t, "compose.yaml")
	const cfg = `{"services":{"cache":{"image":"redis:7"},"primary":{"image":"redis:7"},"store":{"image":"mongo:7"},"tool":{"image":"redis:7","command":["redis-cli"]},"ambiguous":{"image":"redis:7","volumes":[{"type":"volume","target":"/data/db"}]},"web":{"environment":{"REDIS_URL":"redis://cache:6379/0","DATABASE_URL":"postgres://cache:5432/private_db"}}}}`
	for _, names := range [][]string{{"missing"}, {"cache", "cache"}, {"tool"}, {"store"}, {"ambiguous"}, {"web"}} {
		c, r := newCompose(t, Options{ProjectDir: dir, RebuildableCaches: names})
		r.config = cfg
		_, err := c.Discover(t.Context(), contracts.DiscoveryInput{})
		code(t, err, CodeInvalidArgument)
	}
	c, r := newCompose(t, Options{ProjectDir: dir, RebuildableCaches: []string{"cache"}})
	r.config = cfg
	d, err := c.Discover(t.Context(), contracts.DiscoveryInput{})
	if err != nil || len(d.Warnings) != 1 || len(d.NotCaptured) != 5 {
		t.Fatal(d, err)
	}
	code(t, d.Warnings[0], CodeRebuildableCache)
	code(t, d.NotCaptured[4], CodeExternalDatabase)
	if !strings.Contains(d.NotCaptured[4].Error(), "DATABASE_URL") {
		t.Fatal(d)
	}
}

func TestDatabaseConnectionResolution(t *testing.T) {
	dir := project(t, "compose.yaml", "app.env")
	for _, test := range []struct {
		name, address, alias string
		external             bool
	}{
		{"service", "postgresql://db:5432/private_db", "", false},
		{"alias", "postgresql+psycopg://private_user:private_password@pg/private_db", "", false},
		{"alias conflict", "postgres://pg/private_db", "pg", true},
		{"wrong network", "postgres://hidden/private_db", "", true},
		{"wrong engine", "mysql://db/private_db", "", true},
		{"external", "postgresql://private_host.example/private_db?password=private_value", "", true},
		{"host override", "postgresql://db/private_db?host=private_host", "", true},
		{"bad URL", "postgres://private_user:private_password@private_host:badport/private_db", "", true},
		{"other services", "postgres://other/private_db", "", true},
		{"SRV", "mongodb+srv://private_host.example", "", true},
		{"many hosts", "postgresql://db:5432,private_host:5432/private_db", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, r := newCompose(t, Options{ProjectDir: dir, Databases: []string{"db", "hidden"}})
			cfg := fmt.Sprintf(`{"services":{"db":{"image":"postgres:17","networks":{"internal":{"aliases":["pg"]}}},"other":{"image":"busybox","networks":{"internal":{"aliases":[%q]}}},"hidden":{"image":"postgres:17"},"app":{"networks":{"internal":{}},ENV}}}`, test.alias)
			r.config = strings.Replace(cfg, "ENV", fmt.Sprintf(`"env_file":[{"path":%q}]`, dir+"/app.env"), 1)
			r.resolved = strings.Replace(cfg, "ENV", fmt.Sprintf(`"environment":{"DATABASE_URL":%q}`, test.address), 1)
			d, err := c.Discover(t.Context(), contracts.DiscoveryInput{})
			if err != nil || (len(d.NotCaptured) == 1) != test.external || len(d.NotCaptured) > 1 || strings.Contains(fmt.Sprint(d), "private_") {
				t.Fatal(d, err)
			}
			if test.external {
				code(t, d.NotCaptured[0], CodeExternalDatabase)
			}
		})
	}
}

func TestComposeConfigFailureRedacted(t *testing.T) {
	err := configCommandError(&domain.Error{Code: platform.CodeCommandFailed, Message: "echoed env_file: REDIS_URL=private_address?token=private_token"})
	code(t, err, platform.CodeCommandFailed)
	if strings.Contains(err.Error(), "private_") || !errors.Is(configCommandError(context.Canceled), context.Canceled) {
		t.Fatal(err)
	}
}

func TestRecognizedDataDirectoryTakesPrecedence(t *testing.T) {
	dir := project(t, "compose.yaml", "pg.env")
	c, r := newCompose(t, Options{ProjectDir: dir, Databases: []string{"db", "pg"}})
	r.config = fmt.Sprintf(`{"services":{
	"pg":{"image":"postgres:17","env_file":[{"path":%q}],"volumes":[{"type":"volume","source":"a","target":"/data/db"}]},
	"db":{"image":"mariadb:10.11","command":["--datadir=/data/db"],"volumes":[{"type":"volume","source":"b","target":"/data/db"}]},
	"web":{"environment":{"DATABASE_URL":"mysql://user:password@db/blog","POSTGRES_URL":"postgres://pg/app"}}},
	"volumes":{"a":{},"b":{}}}`, dir+"/pg.env")
	r.resolved = strings.Replace(r.config, `"image":"postgres:17"`, `"image":"postgres:17","environment":{"PGDATA":"/data/db"}`, 1)
	d, err := c.Discover(t.Context(), contracts.DiscoveryInput{})
	if err != nil || len(d.NotCaptured) != 0 || len(d.Resources) != 1 {
		t.Fatal(d, err)
	}
}

func TestUnsupportedDatabaseBindDoesNotHideFiles(t *testing.T) {
	dir := project(t, "compose.yaml")
	c, r := newCompose(t, Options{ProjectDir: dir})
	r.config = fmt.Sprintf(`{"services":{"store":{"image":"internal/store","volumes":[{"type":"bind","source":%q,"target":"/data/db"}]}}}`, dir+"/files")
	d, err := c.Discover(t.Context(), contracts.DiscoveryInput{})
	if err != nil || len(d.NotCaptured) != 1 {
		t.Fatal(d, err)
	}
	code(t, d.NotCaptured[0], CodeUnsupportedDatabase)
	if paths, err := c.DataMounts(t.Context()); err != nil || len(paths) != 0 {
		t.Fatal(paths, err)
	}
}

func TestDatabaseHostOverride(t *testing.T) {
	dir := project(t, "compose.yaml")
	for extra, want := range map[string]int{
		`["DB:192.0.2.1"]`: 1, `["db=192.0.2.2"]`: 1, `{"db":"192.0.2.3"}`: 1, `["host.docker.internal:host-gateway"]`: 0,
	} {
		c, r := newCompose(t, Options{ProjectDir: dir, Databases: []string{"db"}})
		r.config = fmt.Sprintf(`{"services":{"db":{"image":"postgres:17"},"app":{"extra_hosts":%s,"environment":{"DATABASE_URL":"postgres://db/app"}}}}`, extra)
		d, err := c.Discover(t.Context(), contracts.DiscoveryInput{})
		if err != nil || len(d.NotCaptured) != want {
			t.Fatal(d, err)
		}
		if want != 0 {
			code(t, d.NotCaptured[0], CodeExternalDatabase)
		}
	}
}

func TestServiceChangedDuringResolution(t *testing.T) {
	dir := project(t, "compose.yaml", "app.env")
	c, r := newCompose(t, Options{ProjectDir: dir})
	r.config = fmt.Sprintf(`{"services":{"db":{"image":"redis:7","env_file":[{"path":%q}]}}}`, dir+"/app.env")
	r.resolved = `{"services":{"db":{"image":"busybox"}}}`
	_, err := c.Discover(t.Context(), contracts.DiscoveryInput{})
	code(t, err, CodeInvalidArgument)
}
