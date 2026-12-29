package compose

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/policy"
)

const (
	CodeUnsupportedDatabase domain.Code = "compose.unsupported_database"
	CodeExternalDatabase    domain.Code = "compose.external_database"
	CodeRebuildableCache    domain.Code = "compose.rebuildable_cache"
)

// Match exact image basenames. A UI, exporter or client with "mongo" in
// its name is not evidence that a database lives in the service.
var databaseImages = map[string]string{
	"mongo": "MongoDB", "mongodb": "MongoDB", "mongodb-community-server": "MongoDB", "percona-server-mongodb": "MongoDB",
	"redis": "Redis", "redis-stack": "Redis", "redis-stack-server": "Redis", "redis-cluster": "Redis",
	"valkey": "Valkey", "valkey-cluster": "Valkey", "keydb": "KeyDB", "dragonfly": "Dragonfly",
	"clickhouse-server": "ClickHouse", "clickhouse": "ClickHouse",
	"elasticsearch": "Elasticsearch", "elasticsearch-oss": "Elasticsearch", "opensearch": "OpenSearch",
	"mssql-server": "SQL Server", "mssql-server-linux": "SQL Server", "azure-sql-edge": "SQL Server",
	"cassandra": "Cassandra", "scylla": "ScyllaDB", "couchdb": "CouchDB", "couchbase": "Couchbase",
	"neo4j": "Neo4j", "cockroach": "CockroachDB", "influxdb": "InfluxDB", "influxdb2": "InfluxDB",
	"oracle-xe": "Oracle Database", "oracle-free": "Oracle Database", "qdrant": "Qdrant",
	"arangodb": "ArangoDB", "timescaledb": "TimescaleDB", "percona": "Percona Server",
	"percona-server": "Percona Server", "postgresql": "PostgreSQL", "postgresql-repmgr": "PostgreSQL",
}

// Generic paths such as /data and /var/lib are not database signatures.
var databaseDirectories = map[string]string{
	"/data/db": "MongoDB", "/data/configdb": "MongoDB", "/var/lib/mongodb": "MongoDB", "/var/lib/mongo": "MongoDB", "/bitnami/mongodb": "MongoDB",
	"/var/lib/redis": "Redis", "/bitnami/redis": "Redis", "/var/lib/valkey": "Valkey", "/bitnami/valkey": "Valkey",
	"/var/lib/clickhouse": "ClickHouse", "/usr/share/elasticsearch/data": "Elasticsearch", "/var/lib/elasticsearch": "Elasticsearch",
	"/usr/share/opensearch/data": "OpenSearch", "/var/lib/opensearch": "OpenSearch",
	"/var/opt/mssql": "SQL Server", "/var/lib/cassandra": "Cassandra", "/var/lib/scylla": "ScyllaDB",
	"/opt/couchdb/data": "CouchDB", "/opt/couchbase/var": "Couchbase", "/var/lib/neo4j/data": "Neo4j",
	"/cockroach/cockroach-data": "CockroachDB", "/var/lib/influxdb": "InfluxDB", "/var/lib/influxdb2": "InfluxDB",
	"/opt/oracle/oradata": "Oracle Database", "/qdrant/storage": "Qdrant", "/var/lib/arangodb3": "ArangoDB",
	"/var/lib/postgresql": "PostgreSQL", "/bitnami/postgresql": "PostgreSQL", "/bitnami/mysql": "MySQL", "/bitnami/mariadb": "MariaDB",
}

type network struct {
	Aliases []string `json:"aliases"`
}

type connection struct {
	service, key, engine, host string
}

type databaseCoverage struct {
	// Keep unsupported services separate from DatabaseServers. They must
	// never acquire a logical resource, lose a raw mount or stay running
	// during a quiesced backup merely because of detection.
	unmanaged   map[string][]string
	networks    map[string]map[string]network
	connections []connection
}

// Some registries use the generic basename "server". Match the
// repository segment as well, never an arbitrary image named server.
func databaseImage(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	image, _, _ := strings.Cut(path.Base(ref), ":")
	if image == "server" {
		switch path.Base(path.Dir(ref)) {
		case "mssql":
			return "SQL Server"
		case "couchbase":
			return "Couchbase"
		}
	}
	return databaseImages[image]
}

func (f *findings) observeDatabases(svc string, s serviceConfig) {
	nets := s.Networks
	if f.unmanaged == nil {
		f.unmanaged = make(map[string][]string)
		f.networks = make(map[string]map[string]network)
	}
	if len(nets) == 0 && s.NetworkMode == "" {
		nets = map[string]network{"default": {}}
	}
	f.networks[svc] = nets
	for _, key := range slices.Sorted(maps.Keys(s.Environment)) {
		if v := s.Environment[key]; v != nil {
			if engine, host, ok := policy.DatabaseEndpoint(key, *v); ok {
				if overridesHost(s.ExtraHosts, host) {
					host = ""
				}
				f.connections = append(f.connections, connection{svc, key, engine, host})
			}
		}
	}
	if engine := databaseImage(s.Image); engine != "" && !databaseClient(s.Command, s.Entrypoint) {
		f.unmanaged[svc] = append(f.unmanaged[svc], engine)
	}
	_, recognized := f.server(svc)
	for _, target := range f.mounts[svc] {
		dir := path.Clean(target)
		// An explicit datadir can look like another engine's default.
		if recognized && f.dataDir(svc) == dir {
			continue
		}
		for dir != "." && dir != "/" {
			if engine := databaseDirectories[dir]; engine != "" {
				if !slices.Contains(f.unmanaged[svc], engine) {
					f.unmanaged[svc] = append(f.unmanaged[svc], engine)
				}
				break
			}
			dir = path.Dir(dir)
		}
	}
}

// An explicit hosts entry can override Compose DNS even when a service
// with that name exists. Both Compose forms can appear in the config.
func overridesHost(raw json.RawMessage, host string) bool {
	if host == "" || len(raw) == 0 {
		return false
	}
	var entries []string
	if json.Unmarshal(raw, &entries) != nil {
		var byName map[string]json.RawMessage
		if json.Unmarshal(raw, &byName) != nil {
			return true
		}
		for name := range byName {
			if strings.EqualFold(name, host) {
				return true
			}
		}
		return false
	}
	for _, entry := range entries {
		if i := strings.IndexAny(entry, ":="); i >= 0 && strings.EqualFold(entry[:i], host) {
			return true
		}
	}
	return false
}

func databaseClient(cmd, entry []string) bool {
	args := entry
	if len(args) == 0 || path.Base(args[0]) == "docker-entrypoint.sh" || path.Base(args[0]) == "entrypoint.sh" {
		args = cmd
	}
	if len(args) == 0 {
		return false
	}
	switch path.Base(args[0]) {
	case "redis-cli", "redis-benchmark", "valkey-cli", "mongo", "mongosh", "mongodump", "mongorestore", "mongoimport", "mongoexport",
		"clickhouse-client", "sqlcmd", "cqlsh", "cypher-shell", "psql", "pg_dump":
		return true
	case "clickhouse":
		return len(args) > 1 && args[1] == "client"
	}
	return false
}

// Only treat a unique, reachable service of the right family as local.
// A matching unsupported service already has its own coverage decision.
func (f findings) localDatabase(c connection) bool {
	if c.host == "" || c.engine == "" {
		return false
	}
	found := ""
	for _, svc := range f.services {
		for net := range f.networks[c.service] {
			n, ok := f.networks[svc][net]
			if !ok || (!strings.EqualFold(svc, c.host) && !slices.ContainsFunc(n.Aliases, func(a string) bool { return strings.EqualFold(a, c.host) })) {
				continue
			}
			if found != "" && found != svc {
				return false
			}
			found = svc
		}
	}
	if db, ok := f.server(found); ok {
		return c.engine == db.Engine || c.engine == "MySQL" && db.Engine == "MariaDB"
	}
	return slices.Contains(f.unmanaged[found], c.engine)
}

func (c *Compose) databaseCoverage(f findings, res *contracts.DiscoveryResult) error {
	for i, svc := range c.opt.RebuildableCaches {
		if databaseImage(f.images[svc]) != "Redis" || !slices.Equal(f.unmanaged[svc], []string{"Redis"}) || slices.Contains(c.opt.RebuildableCaches[:i], svc) {
			return invalid("rebuildable_caches requires distinct Redis server services. Check entry %d", i+1)
		}
	}
	for _, svc := range f.services {
		for _, engine := range f.unmanaged[svc] {
			if engine == "PostgreSQL" {
				// The standard directory is also present on supported servers
				// and explicitly configured custom PostgreSQL images.
				if server, ok := f.server(svc); ok && server.Engine == engine || !ok && slices.Contains(c.opt.Databases, svc) {
					continue
				}
			}
			if slices.Contains(c.opt.RebuildableCaches, svc) {
				res.Warnings = append(res.Warnings, &domain.Error{Code: CodeRebuildableCache, Resource: resourceID,
					Message: fmt.Sprintf("Redis service %q is marked as a rebuildable cache. Its data may need to be regenerated after restore", svc)})
				continue
			}
			var volumes []string
			for _, m := range f.targets[svc] {
				volumes = append(volumes, "storage:"+m.Source)
			}
			msg := fmt.Sprintf("service %q appears to store %s data. Slopack has no logical dump planned for this service.", svc, engine)
			if len(volumes) > 0 {
				slices.Sort(volumes)
				msg += " Mounted volumes include " + strings.Join(slices.Compact(volumes), ", ") + "."
			}
			msg += " A raw file copy cannot establish database consistency. Back up and verify this database separately."
			res.NotCaptured = append(res.NotCaptured, &domain.Error{Code: CodeUnsupportedDatabase, Resource: resourceID, Message: msg})
		}
	}
	for _, conn := range f.connections {
		if !f.localDatabase(conn) {
			res.NotCaptured = append(res.NotCaptured, &domain.Error{Code: CodeExternalDatabase, Resource: resourceID,
				Message: fmt.Sprintf("service %q sets %s without a matching database service. Check the connection and back up any external database separately", conn.service, conn.key)})
		}
	}
	return nil
}
