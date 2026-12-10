package domain

import "testing"

func TestResourceValidate(t *testing.T) {
	valid := Resource{ID: "database:main", Kind: KindDatabase, AdapterID: "db.postgresql"}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid resource: %v", err)
	}

	tests := map[string]Resource{
		"no separator":   {ID: "main", Kind: KindDatabase, AdapterID: "db.postgresql"},
		"empty name":     {ID: "database:", Kind: KindDatabase, AdapterID: "db.postgresql"},
		"empty kind":     {ID: "database:main", AdapterID: "db.postgresql"},
		"kind mismatch":  {ID: "storage:main", Kind: KindDatabase, AdapterID: "db.postgresql"},
		"no adapter":     {ID: "database:main", Kind: KindDatabase},
		"duplicate deps": {ID: "runtime:app", Kind: KindRuntime, AdapterID: "runtime.compose", DependsOn: []ResourceID{"database:main", "database:main"}},
	}
	for name, r := range tests {
		t.Run(name, func(t *testing.T) {
			wantCode(t, r.Validate(), CodeInvalidResource)
		})
	}
}

func TestCapabilities(t *testing.T) {
	c, err := NewCapabilities([]Phase{PhaseCapture, PhaseImportData}, []Feature{"logical_dump"})
	if err != nil {
		t.Fatal(err)
	}
	if !c.SupportsPhase(PhaseCapture) || c.SupportsPhase(PhaseQuiesce) {
		t.Fatal("phase support is wrong")
	}
	if !c.Has("logical_dump") || c.Has("offline_restore") {
		t.Fatal("feature support is wrong")
	}

	_, err = NewCapabilities([]Phase{"teleport"}, nil)
	wantCode(t, err, CodeInvalidPhase)
}
