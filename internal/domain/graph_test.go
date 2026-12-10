package domain

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func res(id string, deps ...string) Resource {
	kind, _, _ := strings.Cut(id, ":")
	r := Resource{ID: ResourceID(id), Kind: Kind(kind), AdapterID: "test." + kind, Required: true}
	for _, d := range deps {
		r.DependsOn = append(r.DependsOn, ResourceID(d))
	}
	return r
}

func ids(rs []Resource) []ResourceID {
	out := make([]ResourceID, len(rs))
	for i, r := range rs {
		out[i] = r.ID
	}
	return out
}

func wantCode(t *testing.T, err error, code Code) {
	t.Helper()
	var de *Error
	if !errors.As(err, &de) {
		t.Fatalf("error = %v, want *Error with code %s", err, code)
	}
	if de.Code != code {
		t.Fatalf("code = %s, want %s (%v)", de.Code, code, err)
	}
}

func TestGraphOrdersDependenciesFirst(t *testing.T) {
	g, err := NewGraph([]Resource{
		res("runtime:app", "database:main", "storage:uploads", "source:worktree"),
		res("storage:uploads"),
		res("database:main"),
		res("source:worktree"),
	})
	if err != nil {
		t.Fatal(err)
	}
	got := ids(g.Order())
	want := []ResourceID{"database:main", "source:worktree", "storage:uploads", "runtime:app"}
	if !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func TestGraphOrderIsDeterministic(t *testing.T) {
	in := []Resource{res("runtime:app", "database:b", "database:a"), res("database:a"), res("database:b")}
	first, err := NewGraph(in)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(in)
	second, err := NewGraph(in)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids(first.Order()), ids(second.Order())) {
		t.Fatalf("order depends on input order: %v vs %v", ids(first.Order()), ids(second.Order()))
	}
}

func TestGraphAllowsSeveralResourcesOfOneKindWithDifferentAdapters(t *testing.T) {
	pg := res("database:main")
	pg.AdapterID = "db.postgresql"
	lite := res("database:cache")
	lite.AdapterID = "db.sqlite"
	g, err := NewGraph([]Resource{pg, lite, res("runtime:app", "database:main", "database:cache")})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := g.Resource("database:cache"); got.AdapterID != "db.sqlite" {
		t.Fatalf("adapter = %q, want db.sqlite", got.AdapterID)
	}
}

func TestGraphRejectsDuplicateResource(t *testing.T) {
	_, err := NewGraph([]Resource{res("database:main"), res("database:main")})
	wantCode(t, err, CodeDuplicateResource)
}

func TestGraphRejectsMissingDependency(t *testing.T) {
	_, err := NewGraph([]Resource{res("runtime:app", "database:main")})
	wantCode(t, err, CodeMissingDependency)
	var de *Error
	if errors.As(err, &de); de.Resource != "runtime:app" {
		t.Fatalf("resource = %q, want runtime:app", de.Resource)
	}
}

func TestGraphRejectsCycles(t *testing.T) {
	tests := map[string]struct {
		in   []Resource
		path string
	}{
		"self": {
			in:   []Resource{res("database:main", "database:main")},
			path: "database:main -> database:main",
		},
		"three": {
			in:   []Resource{res("runtime:a", "storage:b"), res("storage:b", "source:c"), res("source:c", "runtime:a")},
			path: "runtime:a -> storage:b -> source:c -> runtime:a",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := NewGraph(tt.in)
			wantCode(t, err, CodeDependencyCycle)
			if !strings.Contains(err.Error(), tt.path) {
				t.Fatalf("error %q does not contain cycle %q", err, tt.path)
			}
		})
	}
}

func TestGraphDoesNotAliasInput(t *testing.T) {
	in := []Resource{res("runtime:app", "database:main"), res("database:main")}
	g, err := NewGraph(in)
	if err != nil {
		t.Fatal(err)
	}
	in[0].DependsOn[0] = "database:other"
	got, _ := g.Resource("runtime:app")
	got.DependsOn[0] = "database:mutated"
	again, _ := g.Resource("runtime:app")
	if again.DependsOn[0] != "database:main" {
		t.Fatalf("graph was mutated through a returned or input slice: %v", again.DependsOn)
	}
}
