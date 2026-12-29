package policy

import "testing"

func TestDatabaseEndpoint(t *testing.T) {
	for _, test := range []struct {
		key, value, engine, host string
		dep                      bool
	}{
		{"DATABASE_URL", "jdbc:postgresql://db:5432/blog", "PostgreSQL", "db", true},
		{"DB_URL", "mysql+pymysql://private:p%40ss@db:3306/app", "MySQL", "db", true},
		{"DATABASE_URL", "mariadb://db:3306/app", "MariaDB", "db", true},
		{"MONGODB_URI", "mongodb+srv://cluster/private", "MongoDB", "", true},
		{"MONGO_URL", "mongodb://mongo/test", "MongoDB", "mongo", true},
		{"REDIS_URL", "rediss://:s%40cret@cache:6379/0?ssl_cert_reqs=required", "Redis", "cache", true},
		{"REDIS_URL", "redis://cache?host=private_host", "Redis", "", true},
		{"VALKEY_URL", "valkey://cache", "Valkey", "cache", true},
		{"ELASTICSEARCH_URL", "https://search:9200", "Elasticsearch", "search", true},
		{"DATABASE_URL", "postgres://[::1]:5432/db", "PostgreSQL", "::1", true},
		{"DATABASE_URL", "postgresql://a:111,b:222/db", "PostgreSQL", "", true},
		{"DATABASE_URL", "host=private_host user=private_user", "", "", true},
		{"DATABASE_URL", "$UNRESOLVED", "", "", true},
		{"DATABASE_URL", "sqlite+aiosqlite:///foo.db", "", "", false},
		{"DATABASE_URL", "file:./dev.db", "", "", false},
		{"DATABASE_URL", "   ", "", "", false},
		{"PUBLIC_URL", "https://foo", "", "", false},
		{"REDIS_PASSWORD", "redis://localhost", "", "", false},
	} {
		engine, host, dep := DatabaseEndpoint(test.key, test.value)
		if engine != test.engine || host != test.host || dep != test.dep {
			t.Errorf("%s %q: got %q %q %t", test.key, test.value, engine, host, dep)
		}
	}
}
