package domain

import "testing"

func TestCheckValidate(t *testing.T) {
	http := Check{Type: CheckHTTP, Service: "web", Port: 8080, Path: "/health?full=1", ExpectedStatus: 200}
	exec := Check{Type: CheckExec, Service: "app", Command: []string{"bin/check", "--quick"}}
	sql := Check{Type: CheckSQL, Resource: "database:main", Query: "select count(*) from items", Expected: "3"}
	for _, c := range []Check{http, exec, sql, {Type: CheckSQL, Resource: "database:main", Query: "select 1"}} {
		if err := c.Validate(); err != nil {
			t.Errorf("%s: %v", c, err)
		}
	}
	with := func(c Check, f func(*Check)) Check { f(&c); return c }
	for name, c := range map[string]Check{
		"type":            {Type: "shell"},
		"http service":    with(http, func(c *Check) { c.Service = "-web" }),
		"http port":       with(http, func(c *Check) { c.Port = 70000 }),
		"http path":       with(http, func(c *Check) { c.Path = "health" }),
		"http path space": with(http, func(c *Check) { c.Path = "/a b" }),
		"http status":     with(http, func(c *Check) { c.ExpectedStatus = 0 }),
		"http command":    with(http, func(c *Check) { c.Command = []string{"x"} }),
		"exec command":    with(exec, func(c *Check) { c.Command = nil }),
		"exec program":    with(exec, func(c *Check) { c.Command = []string{""} }),
		"exec nul":        with(exec, func(c *Check) { c.Command = []string{"a\x00"} }),
		"exec port":       with(exec, func(c *Check) { c.Port = 80 }),
		"sql resource":    with(sql, func(c *Check) { c.Resource = "runtime:main" }),
		"sql query":       with(sql, func(c *Check) { c.Query = " " }),
		"sql service":     with(sql, func(c *Check) { c.Service = "db" }),
	} {
		if err := c.Validate(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestCheckString(t *testing.T) {
	for c, want := range map[*Check]string{
		{Type: CheckHTTP, Service: "web", Port: 80, Path: "/health"}:               "http GET web:80/health",
		{Type: CheckExec, Service: "app", Command: []string{"sh", "-c", "exit 0"}}: `exec app: sh -c "exit 0"`,
		{Type: CheckSQL, Resource: "database:main", Query: "select\n  count(*)\n"}: "sql database:main: select count(*)",
	} {
		if got := c.String(); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
