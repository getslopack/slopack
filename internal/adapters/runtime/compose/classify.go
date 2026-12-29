package compose

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/getslopack/slopack/internal/domain"
)

const (
	CodeDatabaseVolume     domain.Code = "compose.database_volume"
	CodeNotCaptured        domain.Code = "compose.not_captured"
	CodeUndeclaredDatabase domain.Code = "compose.undeclared_database"
	CodeUnsafe             domain.Code = "compose.unsafe"
	CodeUnsupportedKey     domain.Code = "compose.unsupported_key"
)

// maxUnsupported bounds the keys a blocker or summary names.
const maxUnsupported = 10

// plainKeys are service keys that need no check: they hold nothing outside
// the project and nothing a sandbox has to refuse.
var plainKeys = []string{
	"annotations", "attach", "cap_drop", "command", "container_name", "cpu_shares", "cpus", "depends_on",
	"develop", "dns", "dns_opt", "dns_search", "domainname", "entrypoint", "environment", "expose",
	"extra_hosts", "group_add", "healthcheck", "hostname", "image", "init", "labels", "links", "logging",
	"mem_limit", "mem_reservation", "memswap_limit", "pids_limit", "platform", "ports", "post_start",
	"pre_stop", "profiles", "pull_policy", "read_only", "restart", "scale", "shm_size", "stdin_open",
	"stop_grace_period", "stop_signal", "tmpfs", "tty", "ulimits", "user", "working_dir",
}

// checkedKeys are service keys whose values are checked.
var checkedKeys = []string{
	"build", "cap_add", "cgroup", "configs", "deploy", "device_cgroup_rules", "devices", "env_file",
	"external_links", "gpus", "ipc", "network_mode", "networks", "pid", "privileged", "runtime", "secrets",
	"security_opt", "use_api_socket", "userns_mode", "uts", "volumes", "volumes_from",
}

var deployKeys = []string{
	"endpoint_mode", "labels", "mode", "placement", "replicas", "resources", "restart_policy", "rollback_config", "update_config",
}

var topKeys = []string{"configs", "name", "networks", "secrets", "services", "volumes"}

// findings are what the checks found, as messages without values from the
// environment: service, volume and network names, keys, and paths.
type findings struct {
	databaseCoverage
	unsupported []string
	unsafe      []string
	notCaptured []string
	services    []string
	servers     []DatabaseServer
	wordpress   map[string]wordpressDB
	// volumes are the named volumes whose data slopack can copy, with the
	// services that mount them.
	volumes map[string][]string
	// targets records each named volume mount, including repeated mounts.
	targets map[string][]mount
	// binds are the bind mounts inside the project, by service, and pgdata
	// the PGDATA a service sets.
	binds    map[string][]mount
	pgdata   map[string]string
	images   map[string]string
	mounts   map[string][]string // every target, even mounts we cannot capture
	envFiles []string            // services whose env_file may supply database settings
	// published are the services that publish ports on the host.
	published []string
}

func (f *findings) add(list *[]string, format string, args ...any) {
	if msg := fmt.Sprintf(format, args...); !slices.Contains(*list, msg) {
		*list = append(*list, msg)
	}
}

// external is a top-level volume, network, secret or config.
type external struct {
	Name       string            `json:"name"`
	External   bool              `json:"external"`
	Driver     string            `json:"driver"`
	DriverOpts map[string]string `json:"driver_opts"`
	File       string            `json:"file"`
}

type mount struct {
	Type   string `json:"type"`
	Source string `json:"source"`
	Target string `json:"target"`
}

type serviceConfig struct {
	Image       string             `json:"image"`
	Command     []string           `json:"command"`
	Entrypoint  []string           `json:"entrypoint"`
	Environment map[string]*string `json:"environment"`
	Networks    map[string]network `json:"networks"`
	NetworkMode string             `json:"network_mode"`
	ExtraHosts  json.RawMessage    `json:"extra_hosts"`
	Ports       []json.RawMessage  `json:"ports"`
}

// classify checks the output of docker compose config --no-env-resolution
// --format json for a project in root.
func classify(cfg []byte, root string) (findings, error) {
	f := findings{images: map[string]string{}, mounts: map[string][]string{}}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(cfg, &top); err != nil {
		return f, invalid("cannot read the compose configuration: %v", err)
	}
	for _, k := range slices.Sorted(maps.Keys(top)) {
		if !slices.Contains(topKeys, k) && !strings.HasPrefix(k, "x-") {
			f.add(&f.unsupported, "top-level %s", k)
		}
	}
	var c struct {
		Services map[string]map[string]json.RawMessage `json:"services"`
		Volumes  map[string]external                   `json:"volumes"`
		Networks map[string]external                   `json:"networks"`
		Secrets  map[string]external                   `json:"secrets"`
		Configs  map[string]external                   `json:"configs"`
	}
	if err := json.Unmarshal(cfg, &c); err != nil {
		return f, invalid("cannot read the compose configuration: %v", err)
	}
	for _, kind := range []struct {
		name string
		objs map[string]external
	}{{"secret", c.Secrets}, {"config", c.Configs}} {
		for _, n := range slices.Sorted(maps.Keys(kind.objs)) {
			o := kind.objs[n]
			switch {
			case o.External:
				f.add(&f.notCaptured, "%s %q is external; create it before starting the restored project", kind.name, n)
			case o.File != "" && !inside(root, o.File):
				f.add(&f.notCaptured, "%s %q is the file %s, outside the project; put it back after restore", kind.name, n, o.File)
			}
		}
	}
	f.services = slices.Sorted(maps.Keys(c.Services))
	for _, svc := range f.services {
		keys := c.Services[svc]
		var s serviceConfig
		b, _ := json.Marshal(keys)
		if err := json.Unmarshal(b, &s); err != nil {
			return f, invalid("service %q: %v", svc, err)
		}
		f.images[svc] = s.Image
		if postgresImage(s.Image) && postgresServer(s.Command, s.Entrypoint) {
			f.servers = append(f.servers, DatabaseServer{Service: svc, Adapter: "db.postgresql", Engine: "PostgreSQL"})
		}
		if server, ok := mysqlService(svc, s.Image, s.Command, s.Entrypoint); ok {
			f.servers = append(f.servers, server)
		}
		ref, _, _ := strings.Cut(s.Image, "@")
		image, tag, _ := strings.Cut(path.Base(ref), ":")
		if image == "wordpress" && !strings.Contains(tag, "cli") {
			host := "mysql"
			if v := s.Environment["WORDPRESS_DB_HOST"]; v != nil {
				host, _, _ = strings.Cut(*v, ":")
			}
			if s.Environment["WORDPRESS_DB_HOST_FILE"] != nil {
				host = ""
			}
			if f.wordpress == nil {
				f.wordpress = make(map[string]wordpressDB)
			}
			db := wordpressDB{host: host}
			if v := s.Environment["WORDPRESS_DB_NAME"]; v != nil {
				db.name = *v
			}
			f.wordpress[svc] = db
		}
		if len(s.Ports) > 0 {
			f.published = append(f.published, svc)
		}
		if v := s.Environment["PGDATA"]; v != nil {
			if f.pgdata == nil {
				f.pgdata = map[string]string{}
			}
			f.pgdata[svc] = *v
		}
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			switch {
			case slices.Contains(plainKeys, k), strings.HasPrefix(k, "x-"):
			case slices.Contains(checkedKeys, k):
				if err := checkKey(&f, root, svc, k, keys[k], c.Volumes, c.Networks); err != nil {
					return f, invalid("service %q, %s: %v", svc, k, err)
				}
			default:
				f.add(&f.unsupported, "service %q: %s", svc, k)
			}
		}
		f.observeDatabases(svc, s)
	}
	return f, nil
}

func checkKey(f *findings, root, svc, key string, raw json.RawMessage, volumes, networks map[string]external) error {
	unsafe := func(format string, args ...any) {
		f.add(&f.unsafe, "service %q: "+format, append([]any{svc}, args...)...)
	}
	switch key {
	case "privileged", "use_api_socket":
		var on bool
		if err := json.Unmarshal(raw, &on); err != nil {
			return err
		}
		if on {
			unsafe("%s: true", key)
		}
	case "cap_add", "devices", "device_cgroup_rules", "gpus", "external_links":
		var list []json.RawMessage
		if err := json.Unmarshal(raw, &list); err != nil {
			return err
		}
		if len(list) > 0 {
			unsafe("%s", key)
		}
	case "security_opt":
		var opts []string
		if err := json.Unmarshal(raw, &opts); err != nil {
			return err
		}
		for _, o := range opts {
			if o != "no-new-privileges" && o != "no-new-privileges:true" {
				unsafe("security_opt %s", o)
			}
		}
	case "network_mode", "pid", "ipc", "uts", "cgroup", "userns_mode", "runtime":
		var mode string
		if err := json.Unmarshal(raw, &mode); err != nil {
			return err
		}
		switch {
		case key == "runtime" && mode != "" && mode != "runc":
			unsafe("runtime %s", mode)
		case key != "runtime" && (mode == "host" || strings.HasPrefix(mode, "container:")):
			unsafe("%s: %s", key, mode)
		}
	case "volumes_from":
		var from []string
		if err := json.Unmarshal(raw, &from); err != nil {
			return err
		}
		for _, v := range from {
			if strings.HasPrefix(v, "container:") {
				unsafe("volumes_from %s", v)
			}
		}
	case "deploy":
		var d map[string]json.RawMessage
		if err := json.Unmarshal(raw, &d); err != nil {
			return err
		}
		for _, k := range slices.Sorted(maps.Keys(d)) {
			if !slices.Contains(deployKeys, k) {
				f.add(&f.unsupported, "service %q: deploy.%s", svc, k)
			}
		}
		var r struct {
			Resources struct {
				Reservations struct {
					Devices []json.RawMessage `json:"devices"`
				} `json:"reservations"`
			} `json:"resources"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		if len(r.Resources.Reservations.Devices) > 0 {
			unsafe("deploy.resources.reservations.devices")
		}
	case "networks":
		var nets map[string]json.RawMessage
		if err := json.Unmarshal(raw, &nets); err != nil {
			return err
		}
		for _, n := range slices.Sorted(maps.Keys(nets)) {
			if networks[n].External {
				f.add(&f.notCaptured, "network %q is external; create it before starting the restored project", n)
			}
		}
	case "build":
		var b struct {
			Context string `json:"context"`
		}
		if err := json.Unmarshal(raw, &b); err != nil {
			return err
		}
		if filepath.IsAbs(b.Context) && !inside(root, b.Context) {
			f.add(&f.notCaptured, "service %q builds from %s, outside the project; put it back after restore", svc, b.Context)
		}
	case "env_file":
		var files []struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(raw, &files); err != nil {
			return err
		}
		if len(files) > 0 {
			f.envFiles = append(f.envFiles, svc)
		}
		for _, e := range files {
			if !inside(root, e.Path) {
				f.add(&f.notCaptured, "service %q reads env_file %s, outside the project; put it back after restore", svc, e.Path)
			}
		}
	case "secrets", "configs":
		// Their files are checked at the top level.
	case "volumes":
		var mounts []mount
		if err := json.Unmarshal(raw, &mounts); err != nil {
			return err
		}
		for _, m := range mounts {
			checkMount(f, root, svc, m, volumes)
		}
	}
	return nil
}

func checkMount(f *findings, root, svc string, m mount, volumes map[string]external) {
	f.mounts[svc] = append(f.mounts[svc], m.Target)
	switch m.Type {
	case "bind":
		switch {
		case isSocket(m.Source):
			f.add(&f.unsafe, "service %q: mounts the Docker socket %s", svc, m.Source)
		case !inside(root, m.Source):
			f.add(&f.notCaptured, "service %q mounts %s at %s; it is outside the project, so its contents are not in the snapshot", svc, m.Source, m.Target)
		default:
			if f.binds == nil {
				f.binds = map[string][]mount{}
			}
			f.binds[svc] = append(f.binds[svc], m)
		}
	case "npipe":
		f.add(&f.unsafe, "service %q: mounts the named pipe %s", svc, m.Source)
	case "volume":
		v, ok := volumes[m.Source]
		switch {
		case !ok:
			// Anonymous: Compose creates it empty.
		case v.External:
			f.add(&f.notCaptured, "volume %q is external; create it and restore its data by hand", m.Source)
		case v.Driver != "" && v.Driver != "local" || len(v.DriverOpts) > 0:
			f.add(&f.notCaptured, "volume %q uses driver options or a driver other than local; its data is not in the snapshot", m.Source)
		default:
			if f.volumes == nil {
				f.volumes = map[string][]string{}
				f.targets = map[string][]mount{}
			}
			f.targets[svc] = append(f.targets[svc], m)
			if !slices.Contains(f.volumes[m.Source], svc) {
				f.volumes[m.Source] = append(f.volumes[m.Source], svc)
			}
		}
	case "tmpfs", "image":
	default:
		f.add(&f.unsupported, "service %q: volumes of type %s", svc, m.Type)
	}
}

// An anonymous volume (including a nested one) or tmpfs can hide
// uploads from a captured parent such as /var/www/html.
func (f findings) capturesUploads(svc string) bool {
	const uploads = "/var/www/html/wp-content/uploads"
	var deepest string
	for _, target := range f.mounts[svc] {
		t := path.Clean(target)
		if containsDir(t, uploads) && len(t) > len(deepest) {
			deepest = t
		}
	}
	covered := func(m mount) bool { return deepest != "" && path.Clean(m.Target) == deepest }
	return slices.ContainsFunc(f.targets[svc], covered) || slices.ContainsFunc(f.binds[svc], covered)
}

func isSocket(p string) bool {
	base := filepath.Base(filepath.Clean(p))
	return base == "docker.sock" || base == "podman.sock" || base == "containerd.sock"
}

type wordpressDB struct {
	host, name string
}

// DatabaseServer describes a detected server, without credentials.
type DatabaseServer struct {
	Service, Adapter, Engine, DataDir string
	RequiredSchemas                   []string
	Uncertain                         bool
}

func (f findings) server(svc string) (DatabaseServer, bool) {
	for _, s := range f.servers {
		if s.Service == svc {
			return s, true
		}
	}
	return DatabaseServer{}, false
}

// Client jobs use the same images as servers. Treat a custom wrapper as
// uncertain instead of assuming it runs a server with the default layout.
func mysqlService(svc, image string, cmd, entry []string) (DatabaseServer, bool) {
	ref, _, _ := strings.Cut(image, "@")
	name, _, _ := strings.Cut(path.Base(ref), ":")
	s := DatabaseServer{Service: svc, DataDir: "/var/lib/mysql"}
	switch name {
	case "mysql", "mysql-server":
		s.Adapter, s.Engine = "db.mysql", "MySQL"
	case "mariadb":
		s.Adapter, s.Engine = "db.mariadb", "MariaDB"
	default:
		return DatabaseServer{}, false
	}
	for _, args := range [][]string{entry, cmd} {
		if len(args) == 0 {
			continue
		}
		switch path.Base(args[0]) {
		case "mysql", "mysqladmin", "mysqlcheck", "mysqldump", "mariadb", "mariadb-admin", "mariadb-dump":
			return DatabaseServer{}, false
		case "mysqld", "mariadbd", "docker-entrypoint.sh":
		default:
			if !strings.HasPrefix(args[0], "-") {
				s.Uncertain = true
			}
		}
		for i, arg := range args {
			var dir string
			switch {
			case strings.HasPrefix(arg, "--datadir="):
				dir = strings.TrimPrefix(arg, "--datadir=")
			case arg == "--datadir" && i+1 < len(args):
				dir = args[i+1]
			default:
				continue
			}
			if !path.IsAbs(dir) || path.Clean(dir) == "/" {
				s.Uncertain = true
			} else {
				s.DataDir = path.Clean(dir)
			}
		}
	}
	return s, true
}

// postgresImage reports whether an image reference names the official
// postgres image or postgis/postgis, from any registry and at any tag.
func postgresImage(ref string) bool {
	ref, _, _ = strings.Cut(ref, "@")
	name := ref[strings.LastIndex(ref, "/")+1:]
	name, _, _ = strings.Cut(name, ":")
	return name == "postgres" || name == "postgis"
}

// postgresServer reports whether a container of a PostgreSQL image runs the
// server rather than a client such as psql. The image's entrypoint runs the
// server for no command, for postgres, and for a command of server flags.
func postgresServer(command, entrypoint []string) bool {
	return len(entrypoint) == 0 && (len(command) == 0 || command[0] == "postgres" || strings.HasPrefix(command[0], "-"))
}

// inside reports whether p is root or below it, comparing the paths as
// written and then with symbolic links resolved.
func inside(root, p string) bool {
	in := func(root, p string) bool {
		rel, err := filepath.Rel(root, p)
		return err == nil && (rel == "." || filepath.IsLocal(rel))
	}
	if in(root, p) {
		return true
	}
	r, err1 := filepath.EvalSymlinks(root)
	q, err2 := filepath.EvalSymlinks(p)
	return err1 == nil && err2 == nil && in(r, q)
}

// references checks the files that include and extends name, starting from
// the compose files, recursively. The configuration has them resolved
// already, so it does not list them.
func references(f *findings, root string, files []string) error {
	seen := map[string]bool{}
	queue := slices.Clone(files)
	for len(queue) > 0 {
		file := queue[0]
		queue = queue[1:]
		if seen[file] {
			continue
		}
		seen[file] = true
		b, err := os.ReadFile(file)
		if err != nil {
			return invalid("cannot read %s: %v", file, err)
		}
		var doc struct {
			Include  []yaml.Node `yaml:"include"`
			Services map[string]struct {
				Extends yaml.Node `yaml:"extends"`
			} `yaml:"services"`
		}
		if err := yaml.Unmarshal(b, &doc); err != nil {
			return invalid("cannot read %s: %v", file, err)
		}
		var refs []string
		for _, n := range doc.Include {
			if n.Kind == yaml.ScalarNode {
				refs = append(refs, n.Value)
				continue
			}
			var item struct {
				Path yaml.Node `yaml:"path"`
			}
			if err := n.Decode(&item); err != nil {
				return invalid("%s: include: %v", file, err)
			}
			if item.Path.Kind == yaml.ScalarNode {
				refs = append(refs, item.Path.Value)
			}
			for _, p := range item.Path.Content {
				refs = append(refs, p.Value)
			}
		}
		for _, svc := range slices.Sorted(maps.Keys(doc.Services)) {
			var ext struct {
				File string `yaml:"file"`
			}
			if e := doc.Services[svc].Extends; e.Kind == yaml.MappingNode && e.Decode(&ext) == nil && ext.File != "" {
				refs = append(refs, ext.File)
			}
		}
		for _, ref := range refs {
			p := ref
			if !filepath.IsAbs(p) {
				p = filepath.Join(filepath.Dir(file), p)
			}
			switch {
			case strings.Contains(ref, "$") || strings.Contains(ref, "://"):
				f.add(&f.notCaptured, "%s refers to %s, which slopack cannot check is a file inside the project", file, ref)
			case !inside(root, p):
				f.add(&f.notCaptured, "%s refers to %s, outside the project; put it back after restore", file, p)
			default:
				queue = append(queue, p)
			}
		}
	}
	return nil
}
