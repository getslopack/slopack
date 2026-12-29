package compose

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
)

func TestRestoreConflicts(t *testing.T) {
	root := project(t, "compose.yaml")
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tcp.Close() }()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = udp.Close() }()
	port := func(proto string, n int) string {
		return fmt.Sprintf(`"services":{"app":{"ports":[{"host_ip":"127.0.0.1","protocol":%q,"published":"%d"}]}}`, proto, n)
	}
	bind := func(path string) string {
		return fmt.Sprintf(`"services":{"app":{"volumes":[{"type":"bind","source":%q}]}}`, path)
	}
	for _, tc := range []struct{ name, config string }{
		{"tcp", port("tcp", tcp.Addr().(*net.TCPAddr).Port)},
		{"udp", port("udp", udp.LocalAddr().(*net.UDPAddr).Port)},
		{"outside", bind(t.TempDir())},
		{"external volume", `"volumes":{"uploads":{"external":true,"name":"shared"}}`},
		{"external network", `"networks":{"default":{"external":true,"name":"shared"}}`},
		{"driver bind", `"volumes":{"data":{"name":"new","driver_opts":{"type":"none","o":"bind","device":"/other"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newCompose(t, Options{ProjectDir: root})
			rec.config = `{"name":"new",` + tc.config + `}`
			code(t, c.PrepareRuntime(t.Context()), "compose.resource_conflict")
			n := len(rec.cmds)
			if err := c.Cleanup(t.Context(), contracts.CleanupInput{}); err != nil || len(rec.cmds) != n {
				t.Fatal("cleanup must not touch a conflicting project")
			}
		})
	}
	c, rec := newCompose(t, Options{ProjectDir: root})
	rec.config = `{"name":"new",` + bind(filepath.Join(root, "data")) + `}`
	if err := c.PrepareRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "data")); err == nil {
		c, rec2 := newCompose(t, Options{ProjectDir: root})
		rec2.config = rec.config
		code(t, c.PrepareRuntime(t.Context()), "compose.resource_conflict")
	}
}
