package mysql

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Only portable, database-scoped grants are represented. Do not copy
// mysql.* or save SHOW GRANTS output: MariaDB can include password hashes.
type account struct {
	User     string  `yaml:"user"`
	Host     string  `yaml:"host"`
	Password string  `yaml:"password_env"`
	Grants   []grant `yaml:"grants,omitempty"`
}

type grant struct {
	Privileges string `yaml:"privileges"`
	Database   string `yaml:"database"`
	Table      string `yaml:"table"`
	WithGrant  bool   `yaml:"with_grant,omitempty"`
}

var (
	userName     = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,80}$`)
	grantPattern = regexp.MustCompile("^GRANT ([A-Z ,]+) ON \x60([A-Za-z0-9_$-]+)\x60\\.(\\*|\x60[A-Za-z0-9_$-]+\x60) TO ")
)

var privileges = []string{"ALL PRIVILEGES", "SELECT", "INSERT", "UPDATE", "DELETE", "CREATE", "DROP", "REFERENCES", "INDEX", "ALTER", "CREATE TEMPORARY TABLES", "LOCK TABLES", "EXECUTE", "CREATE VIEW", "SHOW VIEW", "CREATE ROUTINE", "ALTER ROUTINE", "EVENT", "TRIGGER", "DELETE HISTORY", "SHOW CREATE ROUTINE"}

func (g grant) valid(dbs map[string]bool) bool {
	if !dbs[g.Database] || (g.Table != "*" && !identifier.MatchString(g.Table)) {
		return false
	}
	for privilege := range strings.SplitSeq(g.Privileges, ", ") {
		if !slices.Contains(privileges, privilege) {
			return false
		}
	}
	return true
}

func (u account) key() string     { return u.User + "@" + u.Host }
func (u account) sqlName() string { return "'" + u.User + "'@'" + u.Host + "'" }
func (u account) valid(engine string, dbs map[string]bool) bool {
	if !userName.MatchString(u.User) || (u.Host != "%" && u.Host != "localhost") || !variable.MatchString(u.Password) || systemUser(engine, u.User, u.Host) {
		return false
	}
	for _, g := range u.Grants {
		if !g.valid(dbs) {
			return false
		}
	}
	return true
}

func systemUser(engine, user, host string) bool {
	switch user {
	case "root":
		return host == "localhost" || host == "%"
	case "mysql.sys", "mysql.session", "mysql.infoschema":
		return engine == ID && host == "localhost"
	case "mariadb.sys":
		return engine == MariaID && host == "localhost"
	case "healthcheck":
		return engine == MariaID && (host == "localhost" || host == "127.0.0.1" || host == "::1")
	}
	return false
}

func (s session) variable(ctx context.Context, key string) (string, error) {
	var b bytes.Buffer
	const get = `v=$(printenv "$1" || true)
if [ -z "$v" ]; then
 f=$(printenv "$1_FILE" || true)
 if [ -n "$f" ]; then v=$(cat "$f"); fi
fi
printf %s "$v"`
	if err := s.run(ctx, []string{"sh", "-ec", get, "slopack", key}, nil, &b); err != nil {
		return "", err
	}
	return b.String(), nil
}

func (s session) password(ctx context.Context, key string) (string, error) {
	v, err := s.variable(ctx, key)
	if err != nil || v == "" || strings.ContainsAny(v, "\x00\r\n") || !utf8.ValidString(v) {
		return "", problem(s.id, CodeCredential, "the password variable %s or its _FILE is missing or invalid in service %q", key, s.Service)
	}
	return v, nil
}

func parseGrants(rows string, u account, dbs map[string]bool) ([]grant, bool) {
	var out []grant
	name := quoteName(u.User) + "@" + quoteName(u.Host)
	for line := range strings.SplitSeq(rows, "\n") {
		usage := "GRANT USAGE ON *.* TO " + name
		if line == usage {
			continue
		}
		// MariaDB includes this authentication clause even for simple users.
		if suffix, ok := strings.CutPrefix(line, usage+" IDENTIFIED BY PASSWORD '"); ok && strings.HasSuffix(suffix, "'") && strings.Count(suffix, "'") == 1 {
			continue
		}
		parts := grantPattern.FindStringSubmatch(line)
		if len(parts) != 4 {
			return nil, false
		}
		suffix := strings.TrimPrefix(line, parts[0])
		if suffix != name && suffix != name+" WITH GRANT OPTION" {
			return nil, false
		}
		g := grant{Privileges: parts[1], Database: parts[2], Table: strings.Trim(parts[3], "\x60"), WithGrant: suffix != name}
		if !g.valid(dbs) {
			return nil, false
		}
		out = append(out, g)
	}
	return out, true
}

func (s session) grants(ctx context.Context, u account, dbs map[string]bool) ([]grant, bool, error) {
	rows, err := s.query(ctx, "SHOW GRANTS FOR "+u.sqlName()+";")
	if err != nil {
		return nil, false, err
	}
	g, ok := parseGrants(rows, u, dbs)
	return g, ok, nil
}

func (s session) accounts(ctx context.Context, schemas []schema) ([]account, []error, error) {
	query := "SELECT User, Host, plugin, ssl_type, max_questions, max_updates, max_connections, max_user_connections, password_expired"
	if s.engine == ID {
		query += ", account_locked"
	} else {
		query += `, IF(is_role='Y' OR EXISTS (
 SELECT 1 FROM mysql.global_priv g WHERE g.User=u.User AND g.Host=u.Host
 AND JSON_VALUE(g.Priv,'$.account_locked')=1),'Y','N')`
	}
	rows, err := s.query(ctx, query+" FROM mysql.user AS u ORDER BY User, Host;")
	if err != nil {
		return nil, nil, err
	}
	dbs := map[string]bool{}
	for _, d := range schemas {
		dbs[d.Name] = true
	}
	var users []account
	var warnings []error
	prefix := "MYSQL"
	if s.engine == MariaID {
		prefix = "MARIADB"
	}
	app, err := s.variable(ctx, prefix+"_USER")
	if err != nil {
		return nil, nil, err
	}
	if app == "" && s.engine == MariaID {
		prefix = "MYSQL"
		app, err = s.variable(ctx, "MYSQL_USER")
		if err != nil {
			return nil, nil, err
		}
	}
	appFound := false
	for line := range strings.SplitSeq(rows, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 10 {
			return nil, nil, problem(s.id, CodeIncompatible, "unrecognized server account catalog")
		}
		if systemUser(s.engine, f[0], f[1]) {
			continue
		}
		u := account{User: f[0], Host: f[1], Password: s.Passwords[f[0]]}
		if u.User == app {
			appFound = true
			if u.Password == "" {
				u.Password = prefix + "_PASSWORD"
			}
		}
		ok := u.valid(s.engine, dbs) && slices.Equal(f[3:], []string{"", "0", "0", "0", "0", "N", "N"}) &&
			(f[2] == "caching_sha2_password" && s.engine == ID || f[2] == "mysql_native_password" && s.engine == MariaID)
		if ok {
			u.Grants, ok, err = s.grants(ctx, u, dbs)
			if err != nil {
				return nil, nil, err
			}
		}
		if !ok {
			warnings = append(warnings, problem(s.id, CodeAccounts, "account %q is omitted. Map its password variable or restore unsupported authentication and grants manually", u.key()))
			continue
		}
		if err := s.checkLogin(ctx, u); err != nil {
			return nil, nil, err
		}
		users = append(users, u)
	}
	// An image would recreate this user with fresh grants on restore.
	if app != "" && !appFound {
		return nil, nil, problem(s.id, CodeCredential, "the account configured by %s_USER is missing on the server", prefix)
	}
	return users, warnings, nil
}

// The image's initialization variables can be stale on a reused volume.
// Test the actual login and ensure a more specific host did not shadow it.
func (s session) checkLogin(ctx context.Context, u account) error {
	if _, err := s.password(ctx, u.Password); err != nil {
		return err
	}
	const login = `v=$(printenv "$1" || true)
if [ -z "$v" ]; then v=$(cat "$(printenv "$1_FILE")"); fi
export MYSQL_PWD="$v"
shift
exec "$@"`
	var out bytes.Buffer
	args := []string{"sh", "-ec", login, "slopack", u.Password, strings.TrimPrefix(s.engine, "db."), "--no-defaults", "--protocol=socket", "--batch", "--skip-column-names", "--user=" + u.User}
	err := s.run(ctx, args, strings.NewReader("SELECT CURRENT_USER();\n"), &out)
	if err != nil || strings.TrimSpace(out.String()) != u.key() {
		return problem(s.id, CodeCredential, "could not confirm the login of %q with %s", u.key(), u.Password)
	}
	return nil
}

func (s session) verifyAccounts(ctx context.Context, accounts []account, schemas []schema) error {
	dbs := map[string]bool{}
	for _, d := range schemas {
		dbs[d.Name] = true
	}
	for _, u := range accounts {
		if err := s.checkLogin(ctx, u); err != nil {
			return err
		}
		got, ok, err := s.grants(ctx, u, dbs)
		if err != nil {
			return err
		}
		if !ok || len(got) != len(u.Grants) || slices.ContainsFunc(got, func(g grant) bool { return !slices.Contains(u.Grants, g) }) {
			return problem(s.id, CodeChanged, "database grants for %q differ from the captured grants", u.key())
		}
	}
	return nil
}

// Generate SQL only from validated fields. An image may have bootstrapped
// its application user. Never replace an unrelated user or widen existing
// privileges beyond the grants that were actually captured.
func (s session) accountScripts(ctx context.Context, accounts []account) (string, string, error) {
	existing, err := s.query(ctx, "SELECT User, Host FROM mysql.user;")
	if err != nil {
		return "", "", err
	}
	names := strings.Split(existing, "\n")
	for _, row := range names {
		user, host, ok := strings.Cut(row, "\t")
		if !ok || (!systemUser(s.engine, user, host) && !slices.ContainsFunc(accounts, func(u account) bool { return u.User == user && u.Host == host })) {
			return "", "", problem(s.id, CodeNotEmpty, "unexpected account on the target. Check the image initialization settings")
		}
	}
	if len(accounts) == 0 {
		return "", "", nil
	}
	var users, grants strings.Builder
	users.WriteString("SET SESSION sql_mode='NO_BACKSLASH_ESCAPES';\n")
	for _, u := range accounts {
		secret, err := s.password(ctx, u.Password)
		if err != nil {
			return "", "", err
		}
		var have []grant
		if slices.Contains(names, u.User+"\t"+u.Host) {
			dbs := map[string]bool{}
			for _, g := range u.Grants {
				dbs[g.Database] = true
			}
			got, ok, err := s.grants(ctx, u, dbs)
			if err != nil {
				return "", "", err
			}
			if !ok || slices.ContainsFunc(got, func(g grant) bool { return !slices.Contains(u.Grants, g) }) {
				return "", "", problem(s.id, CodeNotEmpty, "existing account %q has conflicting privileges", u.key())
			}
			if err := s.checkLogin(ctx, u); err != nil {
				return "", "", err
			}
			have = got
		} else {
			fmt.Fprintf(&users, "CREATE USER %s IDENTIFIED BY '%s';\n", u.sqlName(), strings.ReplaceAll(secret, "'", "''"))
		}
		for _, g := range u.Grants {
			if slices.Contains(have, g) {
				continue
			}
			table := g.Table
			if table != "*" {
				table = quoteName(table)
			}
			opt := ""
			if g.WithGrant {
				opt = " WITH GRANT OPTION"
			}
			fmt.Fprintf(&grants, "GRANT %s ON %s.%s TO %s%s;\n", g.Privileges, quoteName(g.Database), table, u.sqlName(), opt)
		}
	}
	return users.String(), grants.String(), nil
}
