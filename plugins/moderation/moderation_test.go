package moderation

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/admin"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/chat"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/database/dbtest"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/plugin"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/plugingate"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

func TestMigrationsPortableAndPurgeable(t *testing.T) {
	m := &Moderation{}
	for label, fsys := range map[string]fs.FS{"migrations": m.Migrations(), "purge": m.Purge()} {
		entries, err := fs.ReadDir(fsys, ".")
		if err != nil || len(entries) == 0 {
			t.Fatalf("%s empty: %v", label, err)
		}
		for _, entry := range entries {
			raw, err := fs.ReadFile(fsys, entry.Name())
			if err != nil {
				t.Fatal(err)
			}
			if problems := database.PortabilityProblems(string(raw)); len(problems) > 0 {
				t.Errorf("%s/%s portability issues: %v", label, entry.Name(), problems)
			}
		}
	}
}

func TestKeywordRegexStrikesAdminProtectionAndGateInertness(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(ctx, dbtest.Either(t, filepath.Join(t.TempDir(), "moderation.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	m := &Moderation{}
	if _, err := db.Migrate(ctx, m.Migrations()); err != nil {
		t.Fatal(err)
	}

	allowed := true
	gate := plugingate.Gate(func(string) bool { return allowed })
	set := settings.New(db)
	set.SetPluginGate(gate)
	if err := set.Load(ctx); err != nil {
		t.Fatal(err)
	}
	groups := group.NewStore(db)
	users := user.NewStore(db)
	chatSvc := chat.NewService(db, nil, nil, nil, set)
	chatSvc.SetPluginGate(gate)

	host := &plugin.Host{
		DB:       db,
		Settings: set,
		Users:    users,
		Chat:     chatSvc,
		Gate:     gate,
	}
	if err := m.Setup(host); err != nil {
		t.Fatal(err)
	}

	g, _ := groups.Create(ctx, nil, group.CreateInput{Name: "Default", IsDefault: true})
	regular, _ := users.Create(ctx, nil, user.CreateInput{
		Username: "bob", PasswordHash: "x", Role: user.RoleUser, Status: user.StatusActive, GroupID: g.ID,
	})
	adminUser, _ := users.Create(ctx, nil, user.CreateInput{
		Username: "root", PasswordHash: "x", Role: user.RoleSuperAdmin, Status: user.StatusActive, GroupID: g.ID,
	})

	if err := set.SetMany(ctx, map[string]string{
		SettingKeywords:        "forbidden_word, contraband",
		SettingRegexRules:      `secret-\d{4}`,
		SettingCheckOutputs:    "true",
		SettingStrikeThreshold: "2",
		SettingStrikeAction:    "suspend",
	}); err != nil {
		t.Fatal(err)
	}

	// Clean prompt passes.
	if err := chatSvc.CheckBeforeTurn(ctx, chat.TurnHookInput{
		User: regular, Model: model.Model{ID: "m1"}, Source: "web", Prompt: "hello world",
	}); err != nil {
		t.Fatalf("clean prompt blocked: %v", err)
	}

	// Strike 1: keyword blocked, user still active.
	if err := chatSvc.CheckBeforeTurn(ctx, chat.TurnHookInput{
		User: regular, Model: model.Model{ID: "m1"}, Source: "web", Prompt: "Contains FORBIDDEN_WORD here",
	}); err == nil {
		t.Fatal("keyword prompt was not blocked")
	}
	u1, _ := users.ByID(ctx, nil, regular.ID)
	if u1.Status != user.StatusActive {
		t.Fatalf("user suspended after 1 strike (threshold 2)")
	}

	// Strike 2: regex blocked -> triggers automatic suspension for regular user!
	if err := chatSvc.CheckBeforeTurn(ctx, chat.TurnHookInput{
		User: regular, Model: model.Model{ID: "m1"}, Source: "api", Prompt: "leaked secret-1234",
	}); err == nil {
		t.Fatal("regex prompt was not blocked")
	}
	u2, _ := users.ByID(ctx, nil, regular.ID)
	if u2.Status != user.StatusDisabled {
		t.Fatalf("user status = %q after 2 strikes, want disabled", u2.Status)
	}

	// Output check blocks contraband output, and admin is NEVER auto-suspended.
	for i := 0; i < 3; i++ {
		if err := chatSvc.CheckAfterTurn(ctx, chat.TurnHookOutput{
			User: adminUser, Model: model.Model{ID: "m1"}, Source: "web", Reply: "here is contraband",
		}); err == nil {
			t.Fatal("output check did not block contraband")
		}
	}
	reloadedAdmin, _ := users.ByID(ctx, nil, adminUser.ID)
	if reloadedAdmin.Status != user.StatusActive {
		t.Fatal("admin account was auto-suspended by moderation strikes")
	}

	// Disabled plugin gate makes the hook completely inert.
	allowed = false
	if err := chatSvc.CheckBeforeTurn(ctx, chat.TurnHookInput{
		User: regular, Model: model.Model{ID: "m1"}, Source: "web", Prompt: "forbidden_word secret-9999",
	}); err != nil {
		t.Fatalf("disabled moderation plugin still blocked prompt: %v", err)
	}

	// Verify purge works cleanly.
	if err := db.Tx(ctx, func(tx *database.Tx) error {
		return database.RunScripts(ctx, tx, m.Purge())
	}); err != nil {
		t.Fatalf("purge failed: %v", err)
	}
}

func TestExternalModerationAPIFailOpenAndFailClosed(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(ctx, dbtest.Either(t, filepath.Join(t.TempDir(), "mod_api.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	m := &Moderation{}
	if _, err := db.Migrate(ctx, m.Migrations()); err != nil {
		t.Fatal(err)
	}
	gate := plugingate.Gate(func(string) bool { return true })
	set := settings.New(db)
	set.SetPluginGate(gate)
	if err := set.Load(ctx); err != nil {
		t.Fatal(err)
	}
	groups := group.NewStore(db)
	users := user.NewStore(db)
	chatSvc := chat.NewService(db, nil, nil, nil, set)
	chatSvc.SetPluginGate(gate)
	if err := m.Setup(&plugin.Host{DB: db, Settings: set, Users: users, Chat: chatSvc, Gate: gate}); err != nil {
		t.Fatal(err)
	}

	var failMode atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer mod-secret" {
			http.Error(w, "missing auth", http.StatusUnauthorized)
			return
		}
		if failMode.Load() {
			http.Error(w, "upstream down", http.StatusInternalServerError)
			return
		}
		var req struct {
			Input string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Input == "bad external content" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{{
					"flagged":    true,
					"categories": map[string]bool{"violence": true},
				}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{{"flagged": false}},
		})
	}))
	defer srv.Close()

	g, _ := groups.Create(ctx, nil, group.CreateInput{Name: "Default", IsDefault: true})
	u, _ := users.Create(ctx, nil, user.CreateInput{
		Username: "carol", PasswordHash: "x", Role: user.RoleUser, Status: user.StatusActive, GroupID: g.ID,
	})

	if err := set.SetMany(ctx, map[string]string{
		SettingEnabled:      "true",
		SettingCheckPrompts: "true",
		SettingAPIURL:       srv.URL,
		SettingAPIKey:       "mod-secret",
		SettingFailClosed:   "false",
	}); err != nil {
		t.Fatal(err)
	}

	if err := chatSvc.CheckBeforeTurn(ctx, chat.TurnHookInput{User: u, Model: model.Model{ID: "m1"}, Source: "api", Prompt: "safe"}); err != nil {
		t.Fatalf("clean prompt blocked: %v", err)
	}
	if err := chatSvc.CheckBeforeTurn(ctx, chat.TurnHookInput{User: u, Model: model.Model{ID: "m1"}, Source: "api", Prompt: "bad external content"}); err == nil {
		t.Fatal("flagged external content was not blocked")
	}

	// Upstream 500 with fail_closed=false fails open.
	failMode.Store(true)
	if err := chatSvc.CheckBeforeTurn(ctx, chat.TurnHookInput{User: u, Model: model.Model{ID: "m1"}, Source: "api", Prompt: "during outage"}); err != nil {
		t.Fatalf("fail_closed=false blocked during outage: %v", err)
	}

	// Upstream 500 with fail_closed=true fails closed.
	if err := set.SetMany(ctx, map[string]string{SettingFailClosed: "true"}); err != nil {
		t.Fatal(err)
	}
	if err := chatSvc.CheckBeforeTurn(ctx, chat.TurnHookInput{User: u, Model: model.Model{ID: "m1"}, Source: "api", Prompt: "during outage"}); err == nil {
		t.Fatal("fail_closed=true allowed prompt during outage")
	}
}

func TestExternalModerationEndpointAndKeyRequireSuperAdmin(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(ctx, dbtest.Either(t, filepath.Join(t.TempDir(), "mod_perms.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	set := settings.New(db)
	set.SetPluginGate(func(string) bool { return true })
	if err := set.Load(ctx); err != nil {
		t.Fatal(err)
	}

	securityAdmin := user.User{ID: "u-sec", Role: user.RoleAdmin, AdminPermissions: []string{"security"}}
	superAdmin := user.User{ID: "u-super", Role: user.RoleSuperAdmin}

	for _, key := range []string{SettingAPIURL, SettingAPIKey} {
		if admin.CanWriteSetting(set, securityAdmin, key) {
			t.Errorf("delegated security admin was allowed to write %s", key)
		}
		if !admin.CanWriteSetting(set, superAdmin, key) {
			t.Errorf("super admin was denied %s", key)
		}
	}
	for _, key := range []string{SettingEnabled, SettingKeywords, SettingRegexRules, SettingFailClosed, SettingStrikeAction} {
		if !admin.CanWriteSetting(set, securityAdmin, key) {
			t.Errorf("delegated security admin was denied %s", key)
		}
	}
}
