package compose

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/getslopack/slopack/internal/platform"
)

const healthyDB = `{"Service":"db","State":"running","Health":"healthy"}`
const healthyApp = `{"Service":"app","State":"running","Health":"healthy"}`

func TestHealthServices(t *testing.T) {
	const check = `"healthcheck":{"test":["CMD","check"]}`
	for _, extra := range []string{
		`"scale":2`, `"deploy":{"replicas":2}`, `"profiles":["debug"]`, `"links":["db"]`,
		`"depends_on":{"db":{"condition":"service_completed_successfully"}}`,
		`"depends_on":{"db":{"condition":"service_healthy","required":false}}`,
	} {
		cfg := `{"services":{"db":{` + check + `},"app":{` + check + `,` + extra + `}}}`
		if healthServices([]byte(cfg)) != nil {
			t.Errorf("expected native wait for %s", extra)
		}
	}
	for _, svc := range []string{`{}`, `{"healthcheck":{"disable":true}}`, `{"healthcheck":{"test":["NONE"]}}`} {
		if healthServices([]byte(`{"services":{"db":`+svc+`}}`)) != nil {
			t.Errorf("expected native wait for %s", svc)
		}
	}
}

func TestHealthyRequiresEveryService(t *testing.T) {
	want := []string{"db", "app"}
	for _, data := range []string{healthyDB + "\n" + healthyApp, "[" + healthyApp + "," + healthyDB + "]"} {
		if ready, err := healthy([]byte(data), want); err != nil || !ready {
			t.Errorf("healthy: %t, %v", ready, err)
		}
	}
	for _, data := range []string{"", "bad", healthyDB, healthyDB + "\n" + healthyDB,
		healthyDB + "\n" + strings.Replace(healthyApp, "app", "other", 1),
		healthyDB + "\n" + strings.Replace(healthyApp, "running", "exited", 1),
		healthyDB + "\n" + strings.Replace(healthyApp, "healthy", "unhealthy", 1),
		healthyDB + "\n" + strings.Replace(healthyApp, "healthy", "", 1)} {
		if ready, err := healthy([]byte(data), want); ready || err == nil {
			t.Errorf("accepted incomplete or failed status: %s", data)
		}
	}
}

func TestStartWaitsForDockerHealth(t *testing.T) {
	c, rec := newCompose(t, Options{ProjectDir: project(t, "compose.yaml")})
	rec.config = `{"name":"test","services":{
		"db":{"healthcheck":{"test":["CMD","check"]}},
		"app":{"healthcheck":{"test":["CMD-SHELL","check"]},"depends_on":{"db":{"condition":"service_healthy"}}}
	}}`
	if err := c.PrepareRuntime(t.Context()); err != nil {
		t.Fatal(err)
	}
	rec.cmds = nil
	rec.existing = map[string]string{"compose": healthyDB}
	if err := c.StartServices(t.Context(), "db"); err != nil {
		t.Fatal(err)
	}
	rec.existing["compose"] += "\n" + healthyApp
	if err := c.StartServices(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.StartServices(t.Context(), "app"); err != nil {
		t.Fatal(err)
	}
	want := []string{"up --detach --no-build --pull never db", "ps --all --format json db",
		"up --detach --no-build --pull never", "ps --all --format json app db",
		"up --detach --wait --no-build --pull never app"}
	if len(rec.cmds) != len(want) {
		t.Fatalf("unexpected commands: %v", rec.cmds)
	}
	for i, cmd := range rec.cmds {
		if !strings.HasSuffix(strings.Join(cmd.Args, " "), want[i]) {
			t.Errorf("got %v, want %s", cmd.Args, want[i])
		}
	}
}

type cancelHealthPoll struct{ cancel context.CancelFunc }

func (r cancelHealthPoll) Run(_ context.Context, cmd platform.Command) error {
	if slices.Contains(cmd.Args, "ps") {
		r.cancel()
		_, err := cmd.Stdout.Write([]byte(strings.Replace(healthyDB, "healthy", "starting", 1)))
		return err
	}
	return nil
}

func TestHealthWaitCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, err := New(Options{ProjectDir: project(t, "compose.yaml"), Runner: cancelHealthPoll{cancel}})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.waitHealthy(ctx, []string{"db"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want cancellation", err)
	}
}
