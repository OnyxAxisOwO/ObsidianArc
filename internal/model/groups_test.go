package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/provider"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

type listedModel struct {
	ID          string   `json:"id"`
	APIName     string   `json:"api_name"`
	DisplayName string   `json:"display_name"`
	Usable      bool     `json:"usable"`
	GroupNames  []string `json:"group_names"`
}

type listedResponse struct {
	Models []listedModel `json:"models"`
}

type groupFixture struct {
	f        *fixture
	reader   group.Group
	open     group.Group
	slow     group.Group
	mimo     group.Group
	fallback group.Group
	provider provider.Provider
	models   map[string]Model
	raw      map[string]string
	byID     map[string]listedModel
}

// groupsForPicker builds five groups out of sort order to prove the listing's
// group_names follow the group listing's order (sort_order, then name), and
// gives the requesting account a group of its own at the end.
func groupsForPicker(t *testing.T) *groupFixture {
	t.Helper()
	f := newFixture(t)
	ctx := context.Background()

	open, err := f.groups.Create(ctx, nil, group.CreateInput{Name: "open", AllowAllModels: true, SortOrder: 0})
	if err != nil {
		t.Fatal(err)
	}
	// Same sort order as "slow"; alphabetical order puts "mimo" first.
	slow, err := f.groups.Create(ctx, nil, group.CreateInput{Name: "slow", SortOrder: 1})
	if err != nil {
		t.Fatal(err)
	}
	mimo, err := f.groups.Create(ctx, nil, group.CreateInput{Name: "mimo", SortOrder: 1})
	if err != nil {
		t.Fatal(err)
	}
	fallback, err := f.groups.Create(ctx, nil, group.CreateInput{Name: "default", SortOrder: 2})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := f.groups.Create(ctx, nil, group.CreateInput{Name: "zz-reader", SortOrder: 5})
	if err != nil {
		t.Fatal(err)
	}

	upstream, err := f.providers.Create(ctx, provider.CreateInput{
		Name:    "Secret Provider",
		Kind:    adapter.KindOpenAI,
		BaseURL: "https://secret-upstream.example/v1",
		APIKey:  "sk-test-key-1234",
		Enabled: true,
	}, true)
	if err != nil {
		t.Fatal(err)
	}

	makeModel := func(modelID, apiName, displayName string, hidden, enabled bool, grants []ModelGroupGrant) Model {
		t.Helper()
		g := grants
		record, err := f.models.Create(ctx, CreateInput{
			ProviderID:   upstream.ID,
			ModelID:      modelID,
			APIName:      apiName,
			DisplayName:  displayName,
			Enabled:      enabled,
			Hidden:       hidden,
			GroupGrants:  &g,
			Capabilities: Capabilities{SupportsStreaming: true, SupportsSystemPrompt: true},
			Weights:      Weights{InputToken: 1, OutputToken: 1, ReasoningToken: 1},
		})
		if err != nil {
			t.Fatalf("create model %s: %v", modelID, err)
		}
		return record
	}

	use := makeModel("upstream-use-secret", "public-use", "Use Model", false, true, []ModelGroupGrant{
		{GroupID: slow.ID, Access: AccessUse},
		{GroupID: mimo.ID, Access: AccessView},
		{GroupID: reader.ID, Access: AccessUse},
	})
	view := makeModel("upstream-view-secret", "public-view", "View Model", false, true, []ModelGroupGrant{
		{GroupID: fallback.ID, Access: AccessView},
		{GroupID: reader.ID, Access: AccessView},
	})
	all := makeModel("upstream-all-secret", "public-all", "All Model", false, true, []ModelGroupGrant{
		{GroupID: fallback.ID, Access: AccessUse},
		{GroupID: reader.ID, Access: AccessUse},
	})
	// Explicit grants for a group that also allows all models must not tag
	// the same group twice.
	both := makeModel("upstream-both-secret", "public-both", "Both Model", false, true, []ModelGroupGrant{
		{GroupID: open.ID, Access: AccessUse},
		{GroupID: slow.ID, Access: AccessView},
		{GroupID: reader.ID, Access: AccessUse},
	})
	// Enabled and visible to an administrator, but granted to no group except
	// the allow-all one.
	openOnly := makeModel("upstream-open-secret", "public-open", "Open Model", false, true, []ModelGroupGrant{})
	hidden := makeModel("upstream-hidden-secret", "public-hidden", "Hidden Model", true, true, []ModelGroupGrant{
		{GroupID: fallback.ID, Access: AccessUse},
		{GroupID: reader.ID, Access: AccessUse},
	})
	disabled := makeModel("upstream-disabled-secret", "public-disabled", "Disabled Model", false, false, []ModelGroupGrant{
		{GroupID: fallback.ID, Access: AccessUse},
		{GroupID: reader.ID, Access: AccessUse},
	})

	return &groupFixture{
		f: f, reader: reader, open: open, slow: slow, mimo: mimo, fallback: fallback, provider: upstream,
		models: map[string]Model{
			"use": use, "view": view, "all": all, "both": both,
			"openOnly": openOnly, "hidden": hidden, "disabled": disabled,
		},
		raw:  map[string]string{},
		byID: map[string]listedModel{},
	}
}

func (g *groupFixture) list(t *testing.T, account user.User) listedResponse {
	t.Helper()
	mux := http.NewServeMux()
	NewHandlers(g.f.models).Routes(mux)
	req := httptest.NewRequest(http.MethodGet, "/api/models", nil)
	req = req.WithContext(auth.WithUser(req.Context(), account))
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("list: %d %s", res.Code, res.Body.String())
	}
	var body listedResponse
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v: %s", err, res.Body.String())
	}
	g.raw[string(account.Role)] = res.Body.String()
	g.byID = make(map[string]listedModel, len(body.Models))
	for _, item := range body.Models {
		g.byID[item.ID] = item
	}
	return body
}

func TestPublicModelListingCarriesGroupNames(t *testing.T) {
	g := groupsForPicker(t)
	g.list(t, user.User{GroupID: g.reader.ID, Role: user.RoleUser})

	wantNames := map[string][]string{
		"use":  {"open", "mimo", "slow", "zz-reader"},
		"view": {"open", "default", "zz-reader"},
		"all":  {"open", "default", "zz-reader"},
		"both": {"open", "slow", "zz-reader"},
	}
	for key, want := range wantNames {
		record := g.models[key]
		got, ok := g.byID[record.ID]
		if !ok {
			t.Errorf("model %s missing from the picker listing", key)
			continue
		}
		if !slices.Equal(got.GroupNames, want) {
			t.Errorf("model %s group_names = %v, want %v", key, got.GroupNames, want)
		}
	}
	// A 'view' grant still tags the group; 'use' makes the model callable.
	if g.byID[g.models["view"].ID].Usable {
		t.Error("view-only model became usable")
	}
	for _, key := range []string{"use", "all", "both"} {
		if !g.byID[g.models[key].ID].Usable {
			t.Errorf("model %s should be usable for the reader", key)
		}
	}
	if len(g.byID) != len(wantNames) {
		t.Errorf("listed %d models, want %d (hidden and disabled must be absent): %+v", len(g.byID), len(wantNames), g.byID)
	}
	for _, key := range []string{"hidden", "disabled", "openOnly"} {
		if _, ok := g.byID[g.models[key].ID]; ok {
			t.Errorf("model %s appeared in the reader's picker listing", key)
		}
	}

	raw := g.raw[string(user.RoleUser)]
	for _, secret := range []string{
		"Secret Provider", g.provider.ID, "secret-upstream.example",
		"upstream-use-secret", "upstream-view-secret", "upstream-all-secret",
		"upstream-both-secret", "upstream-open-secret", "upstream-hidden-secret", "upstream-disabled-secret",
	} {
		if strings.Contains(raw, secret) {
			t.Errorf("the picker listing carries %q: %s", secret, raw)
		}
	}
	for _, field := range []string{`"model_id"`, `"provider_id"`, `"provider_name"`, `"base_url"`} {
		if strings.Contains(raw, field) {
			t.Errorf("the picker listing carries field %s: %s", field, raw)
		}
	}
}

func TestPublicModelListingTagsGroupsForAdministrators(t *testing.T) {
	g := groupsForPicker(t)
	body := g.list(t, user.User{GroupID: g.reader.ID, Role: user.RoleSuperAdmin})

	want := map[string][]string{
		"use":      {"open", "mimo", "slow", "zz-reader"},
		"view":     {"open", "default", "zz-reader"},
		"all":      {"open", "default", "zz-reader"},
		"both":     {"open", "slow", "zz-reader"},
		"openOnly": {"open"},
	}
	if len(body.Models) != len(want) {
		t.Fatalf("admin listing returned %d models, want %d: %+v", len(body.Models), len(want), body.Models)
	}
	for key, groups := range want {
		got, ok := g.byID[g.models[key].ID]
		if !ok {
			t.Errorf("model %s missing from the admin picker listing", key)
			continue
		}
		if !slices.Equal(got.GroupNames, groups) {
			t.Errorf("admin model %s group_names = %v, want %v", key, got.GroupNames, groups)
		}
		if !got.Usable {
			t.Errorf("admin model %s should be usable", key)
		}
	}
	for _, key := range []string{"hidden", "disabled"} {
		if _, ok := g.byID[g.models[key].ID]; ok {
			t.Errorf("model %s appeared in the admin picker listing", key)
		}
	}
}
