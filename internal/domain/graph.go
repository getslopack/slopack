package domain

import (
	"slices"
	"strings"
)

// Graph is a validated, acyclic resource dependency graph.
type Graph struct {
	byID  map[ResourceID]Resource
	order []ResourceID
}

// NewGraph validates resources and their dependencies and computes a
// deterministic order in which every resource follows its dependencies.
func NewGraph(resources []Resource) (*Graph, error) {
	byID := make(map[ResourceID]Resource, len(resources))
	for _, r := range resources {
		if err := r.Validate(); err != nil {
			return nil, err
		}
		if _, dup := byID[r.ID]; dup {
			return nil, newError(CodeDuplicateResource, r.ID, "resource is declared more than once")
		}
		r.DependsOn = slices.Clone(r.DependsOn)
		slices.Sort(r.DependsOn)
		byID[r.ID] = r
	}

	ids := make([]ResourceID, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	for _, id := range ids {
		for _, dep := range byID[id].DependsOn {
			if _, ok := byID[dep]; !ok {
				return nil, newError(CodeMissingDependency, id, "depends on undeclared resource %q", dep)
			}
		}
	}

	const (
		unvisited = iota
		visiting
		done
	)
	state := make(map[ResourceID]int, len(ids))
	order := make([]ResourceID, 0, len(ids))
	var path []ResourceID

	var visit func(ResourceID) error
	visit = func(id ResourceID) error {
		switch state[id] {
		case done:
			return nil
		case visiting:
			start := slices.Index(path, id)
			cycle := append(slices.Clone(path[start:]), id)
			parts := make([]string, len(cycle))
			for i, c := range cycle {
				parts[i] = string(c)
			}
			return newError(CodeDependencyCycle, id, "dependency cycle %s", strings.Join(parts, " -> "))
		}
		state[id] = visiting
		path = append(path, id)
		for _, dep := range byID[id].DependsOn {
			if err := visit(dep); err != nil {
				return err
			}
		}
		path = path[:len(path)-1]
		state[id] = done
		order = append(order, id)
		return nil
	}

	for _, id := range ids {
		if err := visit(id); err != nil {
			return nil, err
		}
	}
	return &Graph{byID: byID, order: order}, nil
}

// Resource returns the resource with the given id.
func (g *Graph) Resource(id ResourceID) (Resource, bool) {
	r, ok := g.byID[id]
	if !ok {
		return Resource{}, false
	}
	r.DependsOn = slices.Clone(r.DependsOn)
	return r, true
}

// Order returns all resources, each after its dependencies.
func (g *Graph) Order() []Resource {
	out := make([]Resource, len(g.order))
	for i, id := range g.order {
		out[i], _ = g.Resource(id)
	}
	return out
}
