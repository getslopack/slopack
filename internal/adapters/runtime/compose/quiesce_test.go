package compose

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
)

func TestQuiesce(t *testing.T) {
	dir := project(t, "compose.yaml")
	c, rec := newCompose(t, Options{ProjectDir: dir, Databases: []string{"db", "cache"}})
	rec.config = `{"name":"p","services":{"db":{"image":"postgres:17","ports":[{"target":5432,"published":"5432"}]},` +
		`"cache":{"image":"postgres:17"},"web":{"image":"nginx","ports":[{"target":80}]},"worker":{"image":"nginx"},"idle":{"image":"nginx"}}}`
	// idle is not running, so it is left alone.
	rec.existing = map[string]string{"compose": "worker\ndb\nweb\ncache\n"}
	res, err := c.Quiesce(context.Background(), contracts.QuiesceInput{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Method != quiesceMethod || !slices.Equal(res.Stopped, []string{"web", "worker"}) || !slices.Equal(res.Running, []string{"cache", "db"}) ||
		len(res.UnknownWriters) != 1 || !strings.Contains(res.UnknownWriters[0], `"db"`) {
		t.Fatalf("quiesced = %+v", res)
	}
	last := func() string { return strings.Join(rec.cmds[len(rec.cmds)-1].Args, " ") }
	if !strings.HasSuffix(last(), " stop web worker") {
		t.Errorf("last command %q", last())
	}
	if err := c.Resume(context.Background(), slices.Clone(res.Token)); err != nil || !strings.HasSuffix(last(), " start web worker") {
		t.Errorf("resume: %v, last command %q", err, last())
	}
	for _, bad := range []string{`{"stopped":["-d"]}`, `not json`} {
		if err := c.Resume(context.Background(), contracts.ResumeToken(bad)); err == nil {
			t.Errorf("resumed with %s", bad)
		}
	}

	// Nothing running: nothing to stop or start.
	rec.existing = nil
	n := len(rec.cmds)
	res, err = c.Quiesce(context.Background(), contracts.QuiesceInput{})
	if err != nil || len(res.Stopped) != 0 || c.Resume(context.Background(), res.Token) != nil || len(rec.cmds) != n+2 {
		t.Errorf("quiesced %+v, %v; commands %d", res, err, len(rec.cmds)-n)
	}
}

// TestQuiesceKeep checks that the services of quiesce.keep keep running and
// are reported as possible writers, and that keep names only services.
func TestQuiesceKeep(t *testing.T) {
	dir := project(t, "compose.yaml")
	c, rec := newCompose(t, Options{ProjectDir: dir, Databases: []string{"db"}, Keep: []string{"proxy", "db"}})
	rec.config = `{"name":"p","services":{"db":{"image":"postgres:17"},"proxy":{"image":"nginx"},"web":{"image":"nginx"}}}`
	rec.existing = map[string]string{"compose": "db\nproxy\nweb\n"}
	res, err := c.Quiesce(context.Background(), contracts.QuiesceInput{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Stopped, []string{"web"}) || !slices.Equal(res.Running, []string{"db", "proxy"}) ||
		len(res.UnknownWriters) != 1 || !strings.Contains(res.UnknownWriters[0], `"proxy" is in quiesce.keep`) {
		t.Fatalf("quiesced = %+v", res)
	}

	c, rec = newCompose(t, Options{ProjectDir: dir, Keep: []string{"nginx"}})
	rec.config = `{"name":"p","services":{"web":{"image":"nginx"}}}`
	rec.existing = map[string]string{"compose": "web\n"}
	n := len(rec.cmds)
	if _, err := c.Quiesce(context.Background(), contracts.QuiesceInput{}); err == nil || !strings.Contains(err.Error(), `"nginx"`) {
		t.Errorf("quiesce with an unknown service in keep: %v", err)
	}
	for _, cmd := range rec.cmds[n:] {
		if slices.Contains(cmd.Args, "stop") {
			t.Errorf("stopped services: %v", cmd.Args)
		}
	}
}
