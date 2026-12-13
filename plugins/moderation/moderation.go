// Package moderation is a built-in content compliance and risk-control plugin
// supporting keyword filtering, regular-expression rules, optional external
// moderation API integration, audit logging, and automatic strike enforcement.
package moderation

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/adapter"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/admin"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/chat"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/plugin"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

const Name = "moderation"

const (
	SettingEnabled         = "moderation.enabled"
	SettingCheckPrompts    = "moderation.check_prompts"
	SettingCheckOutputs    = "moderation.check_outputs"
	SettingKeywords        = "moderation.keywords"
	SettingRegexRules      = "moderation.regex_rules"
	SettingAPIURL          = "moderation.api_url"
	SettingAPIKey          = "moderation.api_key"
	SettingAPIModel        = "moderation.api_model"
	SettingFailClosed      = "moderation.fail_closed"
	SettingStrikeThreshold = "moderation.strike_threshold"
	SettingStrikeAction    = "moderation.strike_action"

	maxRegexRules = 64
	maxSnippetLen = 200
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

//go:embed purge/*.sql
var purgeFS embed.FS

func init() {
	defineSettings()
	plugin.Register(&Moderation{})
}

func defineSettings() {
	defs := []settings.Definition{
		{Key: SettingEnabled, Default: "true", Plugin: Name, Permission: "security"},
		{Key: SettingCheckPrompts, Default: "true", Plugin: Name, Permission: "security"},
		{Key: SettingCheckOutputs, Default: "false", Plugin: Name, Permission: "security"},
		{Key: SettingKeywords, Default: "", Plugin: Name, Permission: "security"},
		{Key: SettingRegexRules, Default: "", Plugin: Name, Permission: "security", Validate: validateRegexRules},
		// External moderation API endpoints and bearer credentials are super_admin-only
		// so a delegated security administrator cannot redirect outbound requests carrying
		// the stored API key and user prompts to an untrusted or loopback host.
		{Key: SettingAPIURL, Default: "", Plugin: Name, Permission: "super_admin", Validate: validateOptionalURL},
		{Key: SettingAPIKey, Default: "", Plugin: Name, Secret: true, Permission: "super_admin"},
		{Key: SettingAPIModel, Default: "omni-moderation-latest", Plugin: Name, Permission: "security"},
		{Key: SettingFailClosed, Default: "false", Plugin: Name, Permission: "security"},
		{Key: SettingStrikeThreshold, Default: "0", Plugin: Name, Permission: "security", Validate: validateNonNegativeInt},
		{Key: SettingStrikeAction, Default: "warn", Plugin: Name, Permission: "security", Validate: validateStrikeAction},
	}
	for _, d := range defs {
		settings.Define(d)
	}
}

func validateRegexRules(v string) error {
	count := 0
	for _, line := range strings.Split(v, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		count++
		if count > maxRegexRules {
			return fmt.Errorf("at most %d regex rules are allowed", maxRegexRules)
		}
		if _, err := regexp.Compile(line); err != nil {
			return fmt.Errorf("invalid regex %q: %w", line, err)
		}
	}
	return nil
}

func validateOptionalURL(v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("must be a valid http(s) URL")
	}
	return nil
}

func validateNonNegativeInt(v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 1000 {
		return fmt.Errorf("must be an integer between 0 and 1000")
	}
	return nil
}

func validateStrikeAction(v string) error {
	switch strings.TrimSpace(v) {
	case "", "warn", "restrict_api", "suspend":
		return nil
	default:
		return fmt.Errorf("strike action must be warn, restrict_api or suspend")
	}
}

type Moderation struct{}

func (m *Moderation) Name() string { return Name }

func (m *Moderation) Manifest() plugin.Manifest {
	return plugin.Manifest{
		Version: "1.0.0",
		Title: plugin.Text{
			EN: "Content Moderation",
			ZH: "内容审核与风控",
		},
		Description: plugin.Text{
			EN: "Keyword, regex, and external moderation API filtering for web chat and /v1 API turns, with violation audit logs and strike enforcement.",
			ZH: "为网页对话与 /v1 API 提供敏感词、正则与外部审核接口拦截，支持违规审计日志与累计违规自动处置。",
		},
		Author:  "Obsidian Arc",
		License: "MIT",
	}
}

func (m *Moderation) Migrations() fs.FS {
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		panic(err)
	}
	return sub
}

func (m *Moderation) Purge() fs.FS {
	sub, err := fs.Sub(purgeFS, "purge")
	if err != nil {
		panic(err)
	}
	return sub
}

func (m *Moderation) Setup(host *plugin.Host) error {
	eng := &engine{host: host}
	if host.Chat != nil {
		host.Chat.AddTurnHook(chat.TurnHook{
			Plugin:     Name,
			BeforeTurn: eng.beforeTurn,
			AfterTurn:  eng.afterTurn,
		})
	}
	if host.Admin != nil {
		host.Admin.Mount(admin.Route{Pattern: "GET /api/admin/moderation/events", Permission: "security", Plugin: Name, Handler: eng.adminListEvents})
		host.Admin.Mount(admin.Route{Pattern: "POST /api/admin/moderation/test", Permission: "security", Plugin: Name, Handler: eng.adminTest})
	}
	return nil
}

type Event struct {
	ID        string `json:"id"`
	UserID    string `json:"user_id"`
	Username  string `json:"username"`
	Source    string `json:"source"`
	Stage     string `json:"stage"`
	Action    string `json:"action"`
	Rule      string `json:"rule"`
	Snippet   string `json:"snippet"`
	ModelID   string `json:"model_id"`
	CreatedAt int64  `json:"created_at"`
}

type compiledRule struct {
	raw string
	re  *regexp.Regexp
}

type engine struct {
	host *plugin.Host

	regexMu    sync.RWMutex
	regexSrc   string
	regexRules []compiledRule
}

// moderationHTTPClient is shared across external moderation API calls so
// connections pool cleanly without leaking transports, while refusing cloud
// metadata targets and redirects that could leak the API key.
var moderationHTTPClient = &http.Client{
	Timeout: 8 * time.Second,
	Transport: &http.Transport{
		DialContext: (&net.Dialer{
			Timeout: 5 * time.Second,
			Control: adapter.RefuseDestination,
		}).DialContext,
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  8 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	},
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func (e *engine) compiledRegexRules(raw string) []compiledRule {
	e.regexMu.RLock()
	if e.regexSrc == raw {
		rules := e.regexRules
		e.regexMu.RUnlock()
		return rules
	}
	e.regexMu.RUnlock()

	var compiled []compiledRule
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(compiled) >= maxRegexRules {
			break
		}
		re, err := regexp.Compile(line)
		if err != nil {
			continue
		}
		compiled = append(compiled, compiledRule{raw: line, re: re})
	}
	e.regexMu.Lock()
	e.regexSrc = raw
	e.regexRules = compiled
	e.regexMu.Unlock()
	return compiled
}

type verdict struct {
	blocked bool
	rule    string
}

func (e *engine) checkText(ctx context.Context, text string) verdict {
	if strings.TrimSpace(text) == "" || !e.host.Settings.Bool(SettingEnabled) {
		return verdict{}
	}
	lower := strings.ToLower(text)
	// 1. Keyword check (comma or newline separated).
	rawKeywords := e.host.Settings.Get(SettingKeywords)
	for _, token := range splitKeywords(rawKeywords) {
		if strings.Contains(lower, strings.ToLower(token)) {
			return verdict{blocked: true, rule: "keyword:" + token}
		}
	}
	// 2. Regex rules (one Go RE2 pattern per line, cached per setting snapshot).
	rawRegex := e.host.Settings.Get(SettingRegexRules)
	for _, rule := range e.compiledRegexRules(rawRegex) {
		if rule.re.MatchString(text) {
			return verdict{blocked: true, rule: "regex:" + rule.raw}
		}
	}
	// 3. Optional external moderation API (OpenAI /v1/moderations shape).
	apiURL := strings.TrimSpace(e.host.Settings.Get(SettingAPIURL))
	if apiURL != "" {
		flagged, category, err := e.callExternalAPI(ctx, apiURL, text)
		if err != nil {
			slog.WarnContext(ctx, "moderation external api failed", "error", err)
			if e.host.Settings.Bool(SettingFailClosed) {
				return verdict{blocked: true, rule: "api:error_fail_closed"}
			}
			return verdict{}
		}
		if flagged {
			return verdict{blocked: true, rule: "api:" + category}
		}
	}
	return verdict{}
}

func (e *engine) beforeTurn(ctx context.Context, in chat.TurnHookInput) error {
	if !e.host.Settings.Bool(SettingEnabled) || !e.host.Settings.Bool(SettingCheckPrompts) {
		return nil
	}
	v := e.checkText(ctx, in.Prompt)
	if !v.blocked {
		return nil
	}
	e.recordAndEnforce(ctx, in.User, in.Source, "prompt", v.rule, in.Prompt, in.Model.ID)
	return httpx.BadRequestCode("content_blocked", "This message violates the instance content policy.")
}

func (e *engine) afterTurn(ctx context.Context, out chat.TurnHookOutput) error {
	if !e.host.Settings.Bool(SettingEnabled) || !e.host.Settings.Bool(SettingCheckOutputs) {
		return nil
	}
	v := e.checkText(ctx, out.Reply)
	if !v.blocked {
		return nil
	}
	e.recordAndEnforce(ctx, out.User, out.Source, "output", v.rule, out.Reply, out.Model.ID)
	return httpx.BadRequestCode("content_blocked", "The generated response was blocked by the instance content policy.")
}

func (e *engine) recordAndEnforce(ctx context.Context, actor user.User, source, stage, rule, text, modelID string) {
	now := time.Now().UnixMilli()
	snippet := truncateRunes(strings.TrimSpace(text), maxSnippetLen)
	_, err := e.host.DB.Exec(ctx,
		`INSERT INTO moderation_events (id, user_id, username, source, stage, action, rule, snippet, model_id, created_at)
		 VALUES (?, ?, ?, ?, ?, 'block', ?, ?, ?, ?)`,
		id.New(), actor.ID, actor.Username, source, stage, rule, snippet, modelID, now)
	if err != nil {
		slog.ErrorContext(ctx, "moderation: failed to log event", "user", actor.ID, "error", err)
		return
	}

	// Never automatically suspend or restrict an administrator account.
	if actor.IsAdmin() || e.host.Users == nil {
		return
	}
	threshold := e.host.Settings.Int(SettingStrikeThreshold, 0)
	if threshold <= 0 {
		return
	}
	since := time.Now().Add(-24 * time.Hour).UnixMilli()
	var strikes int
	if err := e.host.DB.QueryRow(ctx,
		`SELECT COUNT(*) FROM moderation_events WHERE user_id = ? AND created_at >= ?`,
		actor.ID, since).Scan(&strikes); err != nil || strikes < threshold {
		return
	}
	action := strings.TrimSpace(e.host.Settings.Get(SettingStrikeAction))
	switch action {
	case "restrict_api":
		until := time.Now().Add(24 * time.Hour).UnixMilli()
		reason := fmt.Sprintf("Automated moderation strike limit (%d in 24h)", strikes)
		if _, err := e.host.Users.UpdateAPIRestriction(ctx, nil, actor.ID, true, until, "moderation"); err != nil {
			slog.ErrorContext(ctx, "moderation: failed to restrict api", "user", actor.ID, "error", err)
		}
		if _, err := e.host.Users.UpdateAPIRestrictionReason(ctx, nil, actor.ID, reason); err != nil {
			slog.ErrorContext(ctx, "moderation: failed to set restriction reason", "user", actor.ID, "error", err)
		}
	case "suspend":
		disabled := user.StatusDisabled
		reason := fmt.Sprintf("Automated suspension after %d content policy violations", strikes)
		if _, err := e.host.Users.UpdateAdminFields(ctx, nil, actor.ID, user.AdminUpdate{
			Status:    &disabled,
			BanReason: &reason,
		}); err != nil {
			slog.ErrorContext(ctx, "moderation: failed to suspend account", "user", actor.ID, "error", err)
		}
	}
}

func (e *engine) callExternalAPI(ctx context.Context, apiURL, text string) (bool, string, error) {
	modelName := strings.TrimSpace(e.host.Settings.Get(SettingAPIModel))
	if modelName == "" {
		modelName = "omni-moderation-latest"
	}
	payload, _ := json.Marshal(map[string]any{
		"model": modelName,
		"input": text,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(payload))
	if err != nil {
		return false, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if key := strings.TrimSpace(e.host.Settings.Get(SettingAPIKey)); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := moderationHTTPClient.Do(req)
	if err != nil {
		return false, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 128*1024))
	if err != nil {
		return false, "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, "", fmt.Errorf("moderation API returned HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Flagged bool `json:"flagged"`
		Results []struct {
			Flagged    bool            `json:"flagged"`
			Categories map[string]bool `json:"categories"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return false, "", err
	}
	if parsed.Flagged {
		return true, "flagged", nil
	}
	for _, res := range parsed.Results {
		if res.Flagged {
			for cat, on := range res.Categories {
				if on {
					return true, cat, nil
				}
			}
			return true, "flagged", nil
		}
	}
	return false, "", nil
}

func (e *engine) adminListEvents(w http.ResponseWriter, r *http.Request) error {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 200 {
			limit = n
		}
	}
	offset := 0
	if raw := r.URL.Query().Get("offset"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			offset = n
		}
	}
	var total int64
	if err := e.host.DB.QueryRow(r.Context(), `SELECT COUNT(*) FROM moderation_events`).Scan(&total); err != nil {
		return httpx.Internal(err)
	}
	rows, err := e.host.DB.Query(r.Context(),
		`SELECT id, user_id, username, source, stage, action, rule, snippet, model_id, created_at
		 FROM moderation_events ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`,
		limit, offset)
	if err != nil {
		return httpx.Internal(err)
	}
	defer rows.Close()
	events := []Event{}
	for rows.Next() {
		var ev Event
		if err := rows.Scan(&ev.ID, &ev.UserID, &ev.Username, &ev.Source, &ev.Stage, &ev.Action, &ev.Rule, &ev.Snippet, &ev.ModelID, &ev.CreatedAt); err != nil {
			return httpx.Internal(err)
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"events": events, "total": total})
}

func (e *engine) adminTest(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Text string `json:"text"`
	}
	if err := httpx.DecodeJSON(w, r, &body, 32*1024); err != nil {
		return err
	}
	v := e.checkText(r.Context(), body.Text)
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"blocked": v.blocked,
		"rule":    v.rule,
	})
}

func splitKeywords(raw string) []string {
	var out []string
	for _, field := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ',' || r == '，'
	}) {
		if trimmed := strings.TrimSpace(field); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func truncateRunes(s string, maxLen int) string {
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen]) + "…"
}
