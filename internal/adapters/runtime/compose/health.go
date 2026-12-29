package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/getslopack/slopack/internal/domain"
	"github.com/getslopack/slopack/internal/platform"
)

// Only replace --wait when every service has one container and an explicit
// health check. A true value means the service can also start on its own.
func healthServices(data []byte) map[string]bool {
	var cfg struct {
		Services map[string]struct {
			Healthcheck struct {
				Test    []string
				Disable bool
			}
			Scale, Deploy, Profiles, Links json.RawMessage
			VolumesFrom                    json.RawMessage `json:"volumes_from"`
			NetworkMode                    string          `json:"network_mode"`
			DependsOn                      map[string]struct {
				Condition string
				Required  *bool
			} `json:"depends_on"`
		}
	}
	if json.Unmarshal(data, &cfg) != nil {
		return nil
	}
	services := make(map[string]bool)
	for name, svc := range cfg.Services {
		h := svc.Healthcheck
		if !serviceName.MatchString(name) || h.Disable || len(h.Test) < 2 || (h.Test[0] != "CMD" && h.Test[0] != "CMD-SHELL") ||
			svc.Scale != nil || svc.Deploy != nil || svc.Profiles != nil || svc.Links != nil || svc.VolumesFrom != nil || svc.NetworkMode != "" {
			return nil
		}
		for key, dep := range svc.DependsOn {
			if _, ok := cfg.Services[key]; !ok || dep.Condition != "service_healthy" || dep.Required != nil && !*dep.Required {
				return nil
			}
		}
		services[name] = len(svc.DependsOn) == 0
	}
	return services
}

// Compose still starts dependencies. Read Docker's health results, never run
// the checks ourselves. Back off to the normal cadence for slower services.
func (c *Compose) waitHealthy(ctx context.Context, services []string) error {
	start := time.Now()
	args := append([]string{"ps", "--all", "--format", "json"}, services...)
	for {
		var out bytes.Buffer
		if err := c.run(ctx, platform.Command{Stdout: &out}, args...); err != nil {
			return err
		}
		ready, err := healthy(out.Bytes(), services)
		if err != nil || ready {
			return err
		}
		delay := 100 * time.Millisecond
		if time.Since(start) > 2*time.Second {
			delay = 500 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func healthy(data []byte, services []string) (bool, error) {
	type status struct{ Service, State, Health string }
	var rows []status
	data = bytes.TrimSpace(data)
	fail := func(msg string) (bool, error) {
		return false, &domain.Error{Code: platform.CodeCommandFailed, Resource: resourceID, Message: msg}
	}
	// Compose emits either an array or one JSON object per container.
	if len(data) > 0 && data[0] == '[' {
		if json.Unmarshal(data, &rows) != nil {
			return fail("cannot read docker compose ps output")
		}
	} else {
		for line := range bytes.Lines(data) {
			var row status
			if json.Unmarshal(line, &row) != nil {
				return fail("cannot read docker compose ps output")
			}
			rows = append(rows, row)
		}
	}
	if len(rows) != len(services) {
		return fail("docker compose ps did not return one container per requested service")
	}
	seen := make(map[string]bool)
	ready := true
	for _, row := range rows {
		if !slices.Contains(services, row.Service) || seen[row.Service] {
			return fail("docker compose ps returned an unexpected or duplicate service")
		}
		seen[row.Service] = true
		if row.State != "running" || row.Health != "healthy" && row.Health != "starting" {
			return fail("service " + row.Service + " exited or failed its health check")
		}
		ready = ready && row.Health == "healthy"
	}
	return ready, nil
}
