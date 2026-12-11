package registry

import (
	"context"
	"errors"
	"testing"

	"github.com/getslopack/slopack/internal/contracts"
	"github.com/getslopack/slopack/internal/domain"
)

type base struct{ d contracts.AdapterDescriptor }

func (b base) Descriptor() contracts.AdapterDescriptor { return b.d }

type capturing struct{ base }

func (capturing) Capture(context.Context, contracts.CaptureInput, contracts.ArtifactWriter) (contracts.CaptureResult, error) {
	return contracts.CaptureResult{}, nil
}

func desc(t *testing.T, id string, kind domain.Kind, phases []domain.Phase, features ...domain.Feature) contracts.AdapterDescriptor {
	t.Helper()
	c, err := domain.NewCapabilities(phases, features)
	if err != nil {
		t.Fatal(err)
	}
	return contracts.AdapterDescriptor{ID: id, Version: "0.1.0", Kind: kind, PayloadVersion: 1, Capabilities: c}
}

func wantCode(t *testing.T, err error, code domain.Code) {
	t.Helper()
	var de *domain.Error
	if !errors.As(err, &de) || de.Code != code {
		t.Fatalf("error = %v, want code %s", err, code)
	}
}

func TestRegisterChecksPhasesAgainstInterfaces(t *testing.T) {
	capture := []domain.Phase{domain.PhaseCapture}
	tests := map[string]struct {
		adapter contracts.Adapter
		code    domain.Code
	}{
		"declared and implemented": {
			adapter: capturing{base{desc(t, "db.a", domain.KindDatabase, capture)}},
		},
		"declared but not implemented": {
			adapter: base{desc(t, "db.a", domain.KindDatabase, capture)},
			code:    CodeInvalidAdapter,
		},
		"implemented but not declared": {
			adapter: capturing{base{desc(t, "db.a", domain.KindDatabase, nil)}},
			code:    CodeInvalidAdapter,
		},
		"core phase declared": {
			adapter: base{desc(t, "db.a", domain.KindDatabase, []domain.Phase{domain.PhasePack})},
			code:    CodeInvalidAdapter,
		},
		"missing payload version": {
			adapter: base{contracts.AdapterDescriptor{ID: "db.a", Version: "0.1.0", Kind: domain.KindDatabase}},
			code:    CodeInvalidAdapter,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := New().Register(tt.adapter)
			if tt.code == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantCode(t, err, tt.code)
		})
	}
}

func TestRegisterRejectsDuplicateID(t *testing.T) {
	r := New()
	if err := r.Register(base{desc(t, "db.a", domain.KindDatabase, nil)}); err != nil {
		t.Fatal(err)
	}
	wantCode(t, r.Register(base{desc(t, "db.a", domain.KindDatabase, nil)}), CodeDuplicateAdapter)
}

func TestForResource(t *testing.T) {
	r := New()
	if err := r.Register(base{desc(t, "db.a", domain.KindDatabase, nil)}); err != nil {
		t.Fatal(err)
	}
	a, err := r.ForResource(domain.Resource{ID: "database:main", Kind: domain.KindDatabase, AdapterID: "db.a"})
	if err != nil || a.Descriptor().ID != "db.a" {
		t.Fatalf("adapter = %v, err = %v", a, err)
	}
	_, err = r.ForResource(domain.Resource{ID: "database:main", Kind: domain.KindDatabase, AdapterID: "db.missing"})
	wantCode(t, err, CodeAdapterNotFound)
	_, err = r.ForResource(domain.Resource{ID: "storage:main", Kind: domain.KindStorage, AdapterID: "db.a"})
	wantCode(t, err, CodeAdapterKind)
}

func TestSelect(t *testing.T) {
	r := New()
	for _, d := range []contracts.AdapterDescriptor{
		desc(t, "db.a", domain.KindDatabase, nil, "logical_dump"),
		desc(t, "db.b", domain.KindDatabase, nil, "logical_dump", "offline_restore"),
		desc(t, "storage.a", domain.KindStorage, nil),
	} {
		if err := r.Register(base{d}); err != nil {
			t.Fatal(err)
		}
	}

	a, err := r.Select(domain.KindDatabase, "offline_restore")
	if err != nil || a.Descriptor().ID != "db.b" {
		t.Fatalf("adapter = %v, err = %v", a, err)
	}
	_, err = r.Select(domain.KindDatabase, "logical_dump")
	wantCode(t, err, CodeAmbiguousAdapter)
	_, err = r.Select(domain.KindRuntime)
	wantCode(t, err, CodeAdapterNotFound)
}
