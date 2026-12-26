package compat

import (
	"net/http"
	"testing"
)

// /api/models gained group_names for the picker's group filter; the
// OpenAI-compatible listing is a separate contract and must keep its shape.
func TestModelListingShapeIsUnchanged(t *testing.T) {
	f := newFixture(t)

	w := f.do(t, http.MethodGet, "/v1/models", f.token, "")
	if w.Code != http.StatusOK {
		t.Fatalf("list models: status = %d: %s", w.Code, w.Body.String())
	}
	body := decodeJSON(t, w)
	if body["object"] != "list" {
		t.Errorf("object = %v, want list", body["object"])
	}
	data, _ := body["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("listed %d models, want 1", len(data))
	}
	entry, _ := data[0].(map[string]any)
	if _, ok := entry["group_names"]; ok {
		t.Errorf("the OpenAI-compatible model listing carries group_names: %v", entry)
	}
	for _, key := range []string{"id", "object", "created", "owned_by", "display_name"} {
		if _, ok := entry[key]; !ok {
			t.Errorf("model entry is missing %q: %v", key, entry)
		}
	}
	// description is the one deliberately additive field; anything else is a
	// contract change this package did not ask for.
	allowed := map[string]bool{
		"id": true, "object": true, "created": true, "owned_by": true,
		"display_name": true, "description": true,
	}
	for key := range entry {
		if !allowed[key] {
			t.Errorf("model entry carries unexpected field %q: %v", key, entry)
		}
	}
	if entry["object"] != "model" {
		t.Errorf("entry object = %v, want model", entry["object"])
	}
	if entry["owned_by"] != "obsidian-arc" {
		t.Errorf("entry owned_by = %v, want obsidian-arc", entry["owned_by"])
	}
}
