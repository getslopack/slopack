package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/platform"
)

const quiesceMethod = "docker compose stop"

type resumeToken struct {
	Stopped []string `json:"stopped"`
}

// Quiesce stops every running service except the declared databases, which
// the database resources dump through, and the services of Keep. Services
// already stopped stay so.
func (c *Compose) Quiesce(ctx context.Context, _ contracts.QuiesceInput) (contracts.Quiesced, error) {
	f, err := c.classify(ctx)
	if err != nil {
		return contracts.Quiesced{}, err
	}
	var out bytes.Buffer
	if err := c.run(ctx, platform.Command{Stdout: &out}, "ps", "--status", "running", "--services"); err != nil {
		return contracts.Quiesced{}, err
	}
	for _, k := range c.opt.Keep {
		if !slices.Contains(f.services, k) {
			return contracts.Quiesced{}, invalid("quiesce.keep names %q, which is not a service of the project", k)
		}
	}
	res := contracts.Quiesced{Method: quiesceMethod}
	for _, svc := range strings.Fields(out.String()) {
		if slices.Contains(c.opt.Databases, svc) || slices.Contains(c.opt.Keep, svc) {
			res.Running = append(res.Running, svc)
		} else {
			res.Stopped = append(res.Stopped, svc)
		}
	}
	slices.Sort(res.Running)
	slices.Sort(res.Stopped)
	if err := checkServices(slices.Concat(res.Running, res.Stopped)...); err != nil {
		return contracts.Quiesced{}, err
	}
	for _, svc := range res.Running {
		if slices.Contains(c.opt.Keep, svc) && !slices.Contains(c.opt.Databases, svc) {
			res.UnknownWriters = append(res.UnknownWriters, fmt.Sprintf(
				"service %q is in quiesce.keep, so it keeps running; slopack cannot tell that it writes nothing", svc))
		} else if slices.Contains(f.published, svc) {
			res.UnknownWriters = append(res.UnknownWriters, fmt.Sprintf(
				"service %q keeps running for its dump and publishes ports, so clients outside the project can write to it", svc))
		}
	}
	if res.Token, err = json.Marshal(resumeToken{Stopped: res.Stopped}); err != nil {
		return contracts.Quiesced{}, err
	}
	if len(res.Stopped) > 0 {
		if err := c.StopServices(ctx, res.Stopped...); err != nil {
			// Some may have stopped: start them again before giving up.
			_ = c.Resume(context.WithoutCancel(ctx), res.Token)
			return contracts.Quiesced{}, err
		}
	}
	return res, nil
}

// Resume starts the services Quiesce stopped. It starts their containers as
// they are, without creating them again.
func (c *Compose) Resume(ctx context.Context, token contracts.ResumeToken) error {
	var t resumeToken
	if err := json.Unmarshal(token, &t); err != nil {
		return invalid("resume token: %v", err)
	}
	if err := checkServices(t.Stopped...); err != nil {
		return err
	}
	if len(t.Stopped) == 0 {
		return ctx.Err()
	}
	return c.run(ctx, platform.Command{}, append([]string{"start"}, t.Stopped...)...)
}
