package policy

import (
	"net/url"
	"strings"
)

// DatabaseEndpoint returns only a family and a candidate service name for
// matching in memory. Never print the host, URL, query or a parser error.
// An unrecognized or ambiguous address still needs a coverage warning.
func DatabaseEndpoint(key, value string) (engine, host string, dependency bool) {
	switch key {
	case "DATABASE_URL", "DB_URL", "MONGODB_URI", "MONGODB_URL", "MONGO_URL", "MONGO_URI",
		"REDIS_URL", "REDIS_URI", "VALKEY_URL", "POSTGRES_URL", "POSTGRESQL_URL",
		"MYSQL_URL", "MARIADB_URL", "CLICKHOUSE_URL", "ELASTICSEARCH_URL", "OPENSEARCH_URL":
	default:
		return "", "", false
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", "", false
	}
	value = strings.TrimPrefix(value, "jdbc:")
	scheme, _, _ := strings.Cut(value, ":")
	base, _, _ := strings.Cut(strings.ToLower(scheme), "+")
	switch base {
	case "sqlite", "sqlite3", "file":
		// Local files are checked by the SQLite adapter.
		if key == "DATABASE_URL" || key == "DB_URL" {
			return "", "", false
		}
	case "postgres", "postgresql":
		engine = "PostgreSQL"
	case "mysql":
		engine = "MySQL"
	case "mariadb":
		engine = "MariaDB"
	case "redis", "rediss":
		engine = "Redis"
	case "valkey", "valkeys":
		engine = "Valkey"
	case "mongodb":
		engine = "MongoDB"
	case "clickhouse":
		engine = "ClickHouse"
	case "http", "https":
		switch key {
		case "CLICKHOUSE_URL":
			engine = "ClickHouse"
		case "ELASTICSEARCH_URL":
			engine = "Elasticsearch"
		case "OPENSEARCH_URL":
			engine = "OpenSearch"
		}
	}
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || strings.Contains(u.Host, ",") || strings.HasSuffix(u.Scheme, "+srv") {
		return engine, "", true
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return engine, "", true
	}
	for k := range query {
		switch strings.ToLower(k) {
		case "host", "hostaddr", "server", "socket", "unix_socket", "service", "addr":
			return engine, "", true
		}
	}
	return engine, u.Hostname(), true
}
