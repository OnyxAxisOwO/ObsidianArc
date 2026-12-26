package admin

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/audit"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/auth"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/conversation"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/httpx"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/screening"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/usage"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

// The dashboard and the instance settings.

// dashboardAccount is the only account shape the dashboard sends. The records
// it lists come from the same table the users grant reads, and that grant is
// the one that may see an address, the signup address or a ban reason; the
// dashboard grant is narrower, so the fields are named here rather than taken
// from user.User, whose JSON carries all of them.
type dashboardAccount struct {
	ID        string `json:"id"`
	Username  string `json:"username"`
	Nickname  string `json:"nickname"`
	CreatedAt int64  `json:"created_at"`
}

// dashboard is deliberately short. An operator opening it wants to know
// whether the thing is working and what it is costing — not to read a wall of
// charts that exist because a dashboard is expected to have charts.
func (h *Handlers) dashboard(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	actor := auth.MustUser(ctx)
	// The same budget and slot the usage reads take. A load runs about a dozen
	// aggregates over the ledger, and without them a dashboard grant could drive
	// the ledger as hard as the usage page, with no limit at all.
	if err := h.allowUsageRead(r); err != nil {
		return err
	}
	release, err := httpx.AcquireAggregationSlot(ctx)
	if err != nil {
		return err
	}
	defer release()

	now := time.Now()
	zone, err := zoneFrom(r)
	if err != nil {
		return err
	}

	users, totalUsers, err := h.users.List(ctx, user.ListFilter{Limit: 5})
	if err != nil {
		return httpx.Internal(err)
	}
	_, activeUsers, err := h.users.List(ctx, user.ListFilter{Status: user.StatusActive, Limit: 1})
	if err != nil {
		return httpx.Internal(err)
	}

	providers, err := h.providers.List(ctx)
	if err != nil {
		return httpx.Internal(err)
	}
	models, err := h.models.ListAll(ctx, "")
	if err != nil {
		return httpx.Internal(err)
	}

	enabledModels := 0
	for _, model := range models {
		if model.Enabled {
			enabledModels++
		}
	}
	enabledProviders := 0
	for _, provider := range providers {
		if provider.Enabled {
			enabledProviders++
		}
	}

	// Both edges sit on the hour. The ledger is rolled up by hour and the
	// store compares the start hour-aligned but the end exactly, so an edge
	// inside an hour would count that hour on both sides of the boundary.
	dayStart := now.Add(-24 * time.Hour).Truncate(time.Hour).UnixMilli()
	day := usage.Filter{Since: dayStart}
	// The day before that, so each of the day's figures can say which way it
	// moved. A figure with no direction is a number to memorise; one with an
	// arrow is a thing to act on.
	dayBefore := usage.Filter{Since: now.Add(-48 * time.Hour).Truncate(time.Hour).UnixMilli(), Until: dayStart}
	week := usage.Filter{Since: now.AddDate(0, 0, -7).UnixMilli()}

	metric := r.URL.Query().Get("metric")
	var (
		today, yesterday, thisWeek usage.Totals
		topModels, topUsers        []usage.Breakdown
		series                     []usage.Point
		heatmap                    []usage.Slot
		recent                     []usage.Record
	)
	reads := []func() error{
		func() (err error) { today, err = h.usage.Totals(ctx, day); return },
		func() (err error) { yesterday, err = h.usage.Totals(ctx, dayBefore); return },
		func() (err error) { thisWeek, err = h.usage.Totals(ctx, week); return },
		func() (err error) { topModels, err = h.usage.GroupBy(ctx, "model", metric, week); return },
		func() (err error) { series, err = h.usage.Series(ctx, week, 6*time.Hour, zone); return },
		// When in the week people use it: the shape an operator plans
		// maintenance around, and the one a total over seven days hides.
		func() (err error) { heatmap, err = h.usage.Heatmap(ctx, week, zone); return },
	}
	// Per-account spend and the newest requests name the people who made them,
	// and that is what the usage grant is for. A dashboard grant sees the
	// totals and the newest accounts (dashboardAccount), and nothing that
	// says who spent what.
	canSeeUsage := hasPermission(actor, "usage")
	if canSeeUsage {
		reads = append(reads,
			func() (err error) { topUsers, err = h.usage.GroupBy(ctx, "user", metric, week); return },
			func() (err error) { recent, err = h.usage.Newest(ctx, 8); return },
		)
	}
	if err := together(reads...); err != nil {
		return httpx.Internal(err)
	}
	if topUsers == nil {
		topUsers = []usage.Breakdown{}
	}
	if recent == nil {
		recent = []usage.Record{}
	}

	newest := make([]dashboardAccount, 0, len(users))
	for _, account := range users {
		newest = append(newest, dashboardAccount{
			ID: account.ID, Username: account.Username, Nickname: account.Nickname, CreatedAt: account.CreatedAt,
		})
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"counts": map[string]any{
			"users":             totalUsers,
			"active_users":      activeUsers,
			"providers":         len(providers),
			"enabled_providers": enabledProviders,
			"models":            len(models),
			"enabled_models":    enabledModels,
		},
		"newest_users": newest,
		"last_24h":     today,
		"prev_24h":     yesterday,
		"last_7d":      thisWeek,
		"top_models":   topModels,
		"top_users":    topUsers,
		"series":       series,
		"bucket_ms":    (6 * time.Hour).Milliseconds(),
		"heatmap":      heatmap,
		"recent":       recent,
	})
}

func (h *Handlers) listSettings(w http.ResponseWriter, r *http.Request) error {
	actor := auth.MustUser(r.Context())
	out := map[string]any{"settings": h.visibleSettings(actor)}
	if actor.CanAdmin("security") {
		out["signup_review_prompt_default"] = screening.DefaultPrompt()
		groups, err := h.groups.List(r.Context(), nil)
		if err != nil {
			return httpx.Internal(err)
		}
		// Registration needs a default-group selector, not the groups' policies.
		options := make([]map[string]string, 0, len(groups))
		for _, g := range groups {
			options = append(options, map[string]string{"id": g.ID, "name": g.Name})
		}
		out["groups"] = options
		out["mail_configured"] = h.auth.MailConfigured()
	}
	if actor.CanAdmin("settings") {
		held, bytes, err := h.conversations.Held(r.Context())
		if err != nil {
			return httpx.Internal(err)
		}
		out["attachments"] = map[string]any{"held": held, "bytes": bytes}
		if h.settings != nil {
			out["backgrounds"] = auth.BackgroundURLs(h.settings)
			if h.settings.SiteLogoUpdatedAt() > 0 {
				out["logo_url"] = fmt.Sprintf("/api/site/logo?v=%d", h.settings.SiteLogoUpdatedAt())
			} else {
				out["logo_url"] = ""
			}
		}
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// Only these keys can be written. An open key/value endpoint would let an
// administrator invent settings nothing reads, and would let a typo silently
// replace a real one.
var writableSettings = map[string]bool{
	settings.SiteName:                   true,
	settings.SiteDescription:            true,
	settings.ProfileShowSignupUserAgent: true,
	settings.AvatarProvider:             true,
	settings.SiteAuthCardPosition:       true,
	settings.ThemeMode:                  true,
	settings.ThemeAccent:                true,
	settings.ThemeCustomAccent:          true,
	settings.ThemeBackgroundTint:        true,
	settings.ThemeWallpaperDim:          true,
	settings.ThemeWallpaperBlur:         true,
	settings.ThemeTranslucency:          true,
	settings.ThemePanelBlur:             true,
	settings.ThemeEnforce:               true,
	settings.ThemeAsciiField:            true,
	settings.AboutTitle:                 true,
	settings.AboutBody:                  true,
	settings.TermsTitle:                 true,
	settings.TermsBody:                  true,
	settings.TermsEnabled:               true,
	settings.TermsRequired:              true,
	settings.PrivacyTitle:               true,
	settings.PrivacyBody:                true,
	settings.PrivacyEnabled:             true,
	settings.PrivacyRequired:            true,

	settings.AboutShowSoftwareInfo:      true,
	settings.UpdateCheck:                true,
	settings.AuditRetentionDays:         true,
	settings.HomeNotice:                 true,
	settings.HomeNoticeDismissible:      true,
	settings.HomeNoticeBody:             true,
	settings.HomeNoticeTone:             true,
	settings.RegistrationEnabled:        true,
	settings.RegistrationGroup:          true,
	settings.RequireEmail:               true,
	settings.VerifyEmail:                true,
	settings.EmailDomains:               true,
	settings.SignupsPerMinute:           true,
	settings.SignupsPerHour:             true,
	settings.SignupsPerIP:               true,
	settings.SignupsIPWindowMin:         true,
	settings.InvitesRequired:            true,
	settings.InvitesUserEnabled:         true,
	settings.InvitesUserLimit:           true,
	settings.InvitesRewardCards:         true,
	settings.InvitesRewardCardDays:      true,
	settings.InvitesRewardEvery:         true,
	settings.TurnstileSiteKey:           true,
	settings.TurnstileSecretKey:         true,
	settings.TurnstileOnLogin:           true,
	settings.TurnstileOnSignup:          true,
	settings.TurnstileOnAPIKey:          true,
	settings.TurnstileOnRedeem:          true,
	settings.TurnstileOnFeedback:        true,
	settings.TurnstileOnImages:          true,
	settings.PoWOnImages:                true,
	settings.RegistrationCaptchaMode:    true,
	settings.PoWBaseMaxNumber:           true,
	settings.PoWElevatedMaxNumber:       true,
	settings.PoWThreshold:               true,
	settings.FeedbackShowStaffName:      true,
	settings.OAuthGitHubEnabled:         true,
	settings.OAuthGitHubID:              true,
	settings.OAuthGitHubSecret:          true,
	settings.OAuthGoogleEnabled:         true,
	settings.OAuthGoogleID:              true,
	settings.OAuthGoogleSecret:          true,
	settings.OAuthOIDCEnabled:           true,
	settings.OAuthOIDCClientID:          true,
	settings.OAuthOIDCClientSecret:      true,
	settings.OAuthOIDCIssuer:            true,
	settings.OAuthOIDCDisplayName:       true,
	settings.OAuthOIDCScopes:            true,
	settings.OAuthOIDCAuthURL:           true,
	settings.OAuthOIDCTokenURL:          true,
	settings.OAuthOIDCUserInfoURL:       true,
	settings.OAuthOIDCTrustEmail:        true,
	settings.OAuthThirdPartyOnlySignup:  true,
	settings.OAuthOIDCOnlySignup:        true,
	settings.OAuthOIDCRequireForAll:     true,
	settings.OAuthAllowSignup:           true,
	settings.OAuthAllowPassword:         true,
	settings.OAuthRequirePassword:       true,
	settings.OAuthRequireUsername:       true,
	settings.OAuthOIDCRequireCompletion: true,
	settings.OAuthLinkByEmail:           true,
	settings.SignupReview:               true,
	settings.SignupReviewOAuth:          true,
	settings.SignupReviewModel:          true,
	settings.SignupReviewMode:           true,
	settings.SignupReviewPrompt:         true,
	settings.SignupReviewRefusal:        true,
	settings.SignupReviewRestrictHours:  true,
	settings.TwoFactorPolicy:            true,
	settings.TwoFactorIssuer:            true,
	settings.TwoFactorRememberDays:      true,
	settings.TwoFactorPluginManage:      true,
	settings.TwoFactorBackofficeMode:    true,
	settings.TwoFactorBackofficeMinutes: true,
	settings.TwoFactorBackofficeNetwork: true,
	settings.TwoFactorBackofficeBrowser: true,
	settings.NewDeviceEmail:             true,
	settings.ChatChallengeRequests:      true,
	settings.ChatChallengeWindowSecs:    true,
	settings.ChatChallengeClearMins:     true,
	settings.AdminsBypassQuota:          true,
	settings.QuotaMaxConcurrent:         true,
	settings.HealthProbe:                true,
	settings.HealthWindowMins:           true,
	settings.HealthDisableAfter:         true,
	settings.HealthRetainDays:           true,
	settings.HealthDisableBelow:         true,
	settings.HealthShowUsers:            true,
	settings.HealthWarnBelow:            true,
	settings.HealthResetAt:              true,
	settings.UsageDisplay:               true,
	settings.LandingMode:                true,
	settings.LandingIntro:               true,
	settings.TrialEnabled:               true,
	settings.TrialTurns:                 true,
	settings.TrialModel:                 true,
	settings.DefaultSystemPrompt:        true,
	settings.ConversationMaxTurns:       true,
	settings.AllowArchive:               true,
	settings.WebSearch:                  true,
	settings.WebSearchEndpoint:          true,
	settings.WebSearchResults:           true,
	settings.APIEnabled:                 true,
	settings.PricingEnabled:             true,
	settings.PricingPublic:              true,
	settings.AttachmentMaxMB:            true,
	settings.AttachmentRetain:           true,
	settings.ImageHistory:               true,
	settings.AttachmentPurgeDays:        true,
	settings.AttachmentPurgeDaily:       true,
	settings.AttachmentOrphanMins:       true,
	settings.SiteBrowserTitle:           true,
	settings.PWAName:                    true,
	settings.PWAShortName:               true,
	settings.PWADescription:             true,
	settings.PWAThemeColor:              true,
	settings.PWABackgroundColor:         true,
	settings.PWAIconURL:                 true,
	settings.LeaderboardShowUsers:       true,
	settings.LeaderboardIdentity:        true,
	settings.LeaderboardSize:            true,
	settings.LeaderboardShowModels:      true,
}

// The numeric settings and what they may be, shared by the ordinary save and
// the import below so the two cannot come to disagree about a bound. The
// browser offers the same range, but that is a convenience: this is the check.
var numericBounds = map[string][2]int{
	settings.SignupReviewRestrictHours:  {0, 24 * 365},
	settings.InvitesUserLimit:           {0, 10000},
	settings.InvitesRewardCards:         {0, 100},
	settings.InvitesRewardCardDays:      {1, 3650},
	settings.InvitesRewardEvery:         {1, 1000},
	settings.ChatChallengeRequests:      {0, 1000},
	settings.ChatChallengeWindowSecs:    {5, 3600},
	settings.ChatChallengeClearMins:     {1, 24 * 60},
	settings.TwoFactorRememberDays:      {0, settings.MaxTwoFactorRememberDays},
	settings.TwoFactorBackofficeMinutes: {1, settings.MaxTwoFactorBackofficeMinutes},
	settings.LeaderboardSize:            {1, settings.MaxLeaderboardSize},
	// The ranges the account's own wallpaper sliders have (theme.ts clamps
	// to the same), so a site default can be nothing a reader could not
	// have picked for themselves.
	settings.ThemeWallpaperDim:  {0, 100},
	settings.ThemeWallpaperBlur: {0, 40},
	settings.ThemeTranslucency:  {0, 90},
	settings.ThemePanelBlur:     {0, 40},
	// Checked in one place for both the save and the import. Checked by hand in
	// the save alone, an import used to store a retention the save refuses.
	settings.AttachmentPurgeDays:  {0, 3650},
	settings.AttachmentOrphanMins: {5, 1440},
	// Thresholds and retention the availability checker applies to every model.
	// Above 100 a success-rate threshold disables every model that has samples,
	// and a retention of zero stops pruning, so these are bounded like the rest.
	settings.HealthWindowMins:   {1, 7 * 24 * 60},
	settings.HealthDisableAfter: {0, 1000},
	settings.HealthRetainDays:   {1, 3650},
	settings.HealthDisableBelow: {0, 100},
	settings.HealthWarnBelow:    {0, 100},
	// The signup throttles, the proof-of-work numbers, the concurrency and turn
	// limits and the trial. Where the form gives a range it is used; where it gives
	// only a minimum, the ceiling is the server's own, far above anything a site
	// uses.
	// Unbounded, a value typed as text was read as the default, and a limit of
	// zero or less is not enforced at all, so sign-up throttling went quietly off.
	settings.SignupsPerMinute:     {0, 1000},
	settings.SignupsPerHour:       {0, 10000},
	settings.SignupsPerIP:         {0, 10000},
	settings.SignupsIPWindowMin:   {1, 7 * 24 * 60},
	settings.PoWBaseMaxNumber:     {1, 10000000},
	settings.PoWElevatedMaxNumber: {1, 10000000},
	settings.PoWThreshold:         {1, 1000},
	settings.AuditRetentionDays:   {audit.MinRetentionDays, audit.MaxRetentionDays},
	settings.QuotaMaxConcurrent:   {0, 100},
	settings.ConversationMaxTurns: {2, 200},
	settings.WebSearchResults:     {1, 10},
	settings.TrialTurns:           {1, 20},
	settings.AttachmentMaxMB:      {1, settings.MaxAttachmentCeilingMB},
	// A millisecond timestamp, written by the reset itself. Only its sign and
	// its width are checked, which is all the uptime baseline can use.
	settings.HealthResetAt: {0, math.MaxInt},
}

// valueRule is a check that needs nothing but the key and its value, written
// once for the save, which answers with its error, and the import, which drops
// the key and names it. Each rule used to be written in both functions, and an
// import once stored a value the save refused because only one copy changed.
type valueRule struct {
	keys  []string
	check func(key, value string) error
}

var valueRules = []valueRule{
	{[]string{settings.SignupReviewOAuth, settings.ProfileShowSignupUserAgent, settings.TermsEnabled, settings.TermsRequired, settings.PrivacyEnabled, settings.PrivacyRequired, settings.PricingEnabled, settings.PricingPublic}, func(_, value string) error {
		if value != "true" && value != "false" {
			return httpx.BadRequestCode("setting_boolean_invalid", "Expected true or false.")
		}
		return nil
	}},
	{[]string{settings.AvatarProvider}, func(_, value string) error {
		if !settings.ValidAvatarProvider(value) {
			return httpx.BadRequestCode("avatar_provider_unknown", "Unknown avatar provider.")
		}
		return nil
	}},
	{[]string{settings.LandingMode}, func(_, value string) error {
		if !settings.ValidLandingMode(value) {
			return httpx.BadRequestCode("landing_mode_unknown", "Unknown landing mode %q.", value).
				WithDetails(map[string]any{"value": value})
		}
		return nil
	}},
	{[]string{settings.SiteAuthCardPosition}, func(_, value string) error {
		if !settings.ValidAuthCardPosition(value) {
			return httpx.BadRequestCode("auth_card_position_unknown", "Unknown auth card position %q.", value).
				WithDetails(map[string]any{"value": value})
		}
		return nil
	}},
	// Empty is allowed for both — it means "no override", not "black" — so
	// only a non-empty value that fails the format is refused.
	{[]string{settings.PWAThemeColor, settings.PWABackgroundColor}, func(key, value string) error {
		if value != "" && !settings.ValidHexColor(value) {
			return httpx.BadRequestCode("setting_colour_invalid", "Setting %q must be a #rrggbb colour.", key).
				WithDetails(map[string]any{"setting": key})
		}
		return nil
	}},
	// A manifest icon on another host is silently dropped by the image
	// policy anyway; refusing it here says so instead of leaving an operator
	// to wonder why the install prompt has no icon.
	{[]string{settings.PWAIconURL}, func(_, value string) error {
		if !settings.ValidPWAIconURL(value) {
			return httpx.BadRequestCode("pwa_icon_invalid", "The PWA icon must be a path on this server or a data URI.")
		}
		return nil
	}},
	// An unparseable schedule would read as "off" and quietly never run, so
	// it is refused here rather than discovered by an operator wondering why
	// nothing is being cleaned up.
	{[]string{settings.AttachmentPurgeDaily}, func(_, value string) error {
		if strings.TrimSpace(value) == "" {
			return nil
		}
		if _, _, ok := conversation.ParseDailyTime(value); !ok {
			return httpx.BadRequestCode("cleanup_time_invalid", "The daily cleanup time must be HH:MM, or empty for never.")
		}
		return nil
	}},
	// An unknown display mode would leave every user's allowance rendered as
	// nothing at all, so it is checked here rather than guessed at in the
	// browser.
	{[]string{settings.UsageDisplay}, func(_, value string) error {
		if !settings.ValidUsageDisplay(value) {
			return httpx.BadRequestCode("usage_display_unknown", "Unknown usage display %q.", value).
				WithDetails(map[string]any{"value": value})
		}
		return nil
	}},
	{[]string{settings.HomeNoticeTone}, func(_, value string) error {
		if !settings.ValidHomeNoticeTone(value) {
			return httpx.BadRequestCode("notice_tone_unknown", "Unknown notice tone %q.", value).
				WithDetails(map[string]any{"value": value})
		}
		return nil
	}},
	{[]string{settings.LeaderboardIdentity}, func(_, value string) error {
		if !settings.ValidLeaderboardIdentity(value) {
			return httpx.BadRequestCode("leaderboard_identity_unknown", "Unknown leaderboard identity %q.", value).
				WithDetails(map[string]any{"value": value})
		}
		return nil
	}},
	// Empty means "use the built-in Bing URL", which is also what an operator
	// who never opens the field gets. Anything else has to be fetchable, or
	// every turn with the switch on would fail at the last moment.
	{[]string{settings.WebSearchEndpoint}, func(_, value string) error {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil
		}
		parsed, err := url.Parse(value)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return httpx.BadRequestCode("web_search_endpoint_invalid", "The web search endpoint must be an http or https URL.")
		}
		return nil
	}},
}

// checkValues is the save's side of valueRules: the first refusal in the
// table's order, so the same body is always answered with the same error.
func checkValues(body map[string]string) error {
	for _, rule := range valueRules {
		for _, key := range rule.keys {
			if value, present := body[key]; present {
				if err := rule.check(key, value); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// The settings that name a row. A trial model that does not exist would make
// the front door offer a conversation it cannot hold, a missing sign-up
// reviewer model would point the reviewer at nothing, and a registration group
// that does not exist would send every new account into no group at all, which
// quietly means no models. The save refuses one of these; the import clears it.
var referenceKeys = []string{settings.TrialModel, settings.SignupReviewModel, settings.RegistrationGroup}

// referenceRefused checks a value for one of referenceKeys. refusal is what the
// save answers and what the import clears the key for; err is a lookup that
// failed for some reason other than the row being absent, which says nothing
// about the row and so is reported rather than taken for an answer. Empty
// means "none" and is always allowed.
func (h *Handlers) referenceRefused(ctx context.Context, key, value string) (refusal, err error) {
	if value == "" {
		return nil, nil
	}
	if key == settings.RegistrationGroup {
		if !id.Valid(value) {
			return httpx.BadRequestCode("malformed_group_id", "Malformed group id."), nil
		}
		if _, err := h.groups.ByID(ctx, nil, value); err != nil {
			if errors.Is(err, group.ErrNotFound) {
				return translateGroupError(err), nil
			}
			return nil, err
		}
		return nil, nil
	}
	if !id.Valid(value) {
		return httpx.BadRequestCode("malformed_model_id", "Malformed model id."), nil
	}
	if _, err := h.models.ByID(ctx, value); err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return model.TranslateError(err), nil
		}
		return nil, err
	}
	return nil, nil
}

// The second-step settings, which the import checks one at a time: once
// against the request's account and again against the row the write reads.
var twoFactorKeys = []string{settings.TwoFactorPolicy, settings.TwoFactorIssuer, settings.TwoFactorBackofficeMode}

// overlongNotice lists the home-notice keys holding more characters than they
// may, in the order the save reports them. The notice is served to people who
// have not signed in, so the save and the import both measure it here rather
// than trusting what the form or the file sent.
func overlongNotice(body map[string]string) []string {
	var over []string
	if text, present := body[settings.HomeNotice]; present && utf8.RuneCountInString(text) > settings.MaxHomeNoticeTitleChars {
		over = append(over, settings.HomeNotice)
	}
	if text, present := body[settings.HomeNoticeBody]; present && utf8.RuneCountInString(text) > settings.MaxHomeNoticeBodyChars {
		over = append(over, settings.HomeNoticeBody)
	}
	return over
}

// twoFactorRecheckNeeded reports whether a save changes one of the two second-step
// switches whose check reads the saver's own row. Only those saves take the
// instance lock inside the write; any other save would queue behind every
// registration and demotion for nothing. The issuer is left out because its
// check reads only the request, and the snapshot pass already refuses a bad one.
func twoFactorRecheckNeeded(values map[string]string) bool {
	_, policy := values[settings.TwoFactorPolicy]
	_, backoffice := values[settings.TwoFactorBackofficeMode]
	return policy || backoffice
}

func (h *Handlers) updateSettings(w http.ResponseWriter, r *http.Request) error {
	var body map[string]string
	if err := httpx.DecodeJSON(w, r, &body, 64*1024); err != nil {
		return err
	}

	twoFactorCode := body["two_factor_code"]
	delete(body, "two_factor_code")
	if twoFactorCode == "" {
		twoFactorCode = r.Header.Get("X-Two-Factor-Code")
	}

	for key, value := range body {
		if !hasPermission(auth.MustUser(r.Context()), h.settingPermission(key)) {
			return permissionDenied()
		}
		if !h.writable(key) {
			return httpx.BadRequestCode("setting_unknown", "Unknown setting %q.", key).
				WithDetails(map[string]any{"setting": key})
		}
		if len(value) > settings.MaxValueBytes {
			return httpx.BadRequestCode("setting_too_long", "Setting %q is too long.", key).
				WithDetails(map[string]any{"setting": key})
		}
	}

	// The form was shown a mask, so saving it unchanged sends the mask back.
	// Writing that would replace the secret with a row of dots, and the first
	// challenge after would fail for everybody with nothing on screen to say
	// why. An empty value keeps what is stored, the way a provider's API key
	// field does; clearing one is done by switching the challenge off.
	for _, key := range h.secretKeys() {
		if value, present := body[key]; present && (value == "" || value == secretMask) {
			delete(body, key)
		}
	}

	if err := checkValues(body); err != nil {
		return err
	}
	if err := checkThemeSettings(body); err != nil {
		return err
	}
	if err := h.checkOIDCSettings(body); err != nil {
		return err
	}
	if err := checkTwoFactorSettings(auth.MustUser(r.Context()), body); err != nil {
		return err
	}
	if newPrompt, present := body[settings.SignupReviewPrompt]; present {
		currentPrompt := h.settings.Get(settings.SignupReviewPrompt)
		if strings.TrimSpace(newPrompt) != strings.TrimSpace(currentPrompt) {
			actor := auth.MustUser(r.Context())
			if !actor.TwoFactorEnabled() {
				return httpx.ForbiddenCode("two_factor_required",
					"Modifying the AI review prompt requires two-step verification enabled on your account.")
			}
			if strings.TrimSpace(twoFactorCode) == "" {
				return httpx.BadRequestCode("two_factor_code_required",
					"Enter a code from your authenticator app to modify the AI review prompt.")
			}
			if err := h.auth.VerifyTwoFactorCode(r.Context(), actor, strings.TrimSpace(twoFactorCode), h.clientIP(r)); err != nil {
				return auth.TranslateTwoFactorError(w, err)
			}
		}
	}
	for _, key := range referenceKeys {
		if _, present := body[key]; !present {
			continue
		}
		refusal, err := h.referenceRefused(r.Context(), key, body[key])
		if err != nil {
			return httpx.Internal(err)
		}
		if refusal != nil {
			return refusal
		}
	}
	for key, bounds := range numericBounds {
		if raw, present := body[key]; present {
			value, err := strconv.Atoi(strings.TrimSpace(raw))
			if err != nil || value < bounds[0] || value > bounds[1] {
				return httpx.BadRequestCode("setting_out_of_range", "Setting %q must be between %d and %d.",
					key, bounds[0], bounds[1]).
					WithDetails(map[string]any{"setting": key, "min": bounds[0], "max": bounds[1]})
			}
		}
	}

	// The notice is served to people who have not signed in, so how much of it
	// there can be is decided here and not by whatever the form happened to send.
	if over := overlongNotice(body); len(over) > 0 {
		if over[0] == settings.HomeNotice {
			return httpx.BadRequestCode("notice_title_too_long", "The notice line is at most %d characters; put the rest in the text that opens from it.",
				settings.MaxHomeNoticeTitleChars).
				WithDetails(map[string]any{"max": settings.MaxHomeNoticeTitleChars})
		}
		return httpx.BadRequestCode("notice_body_too_long", "The notice text is at most %d characters.", settings.MaxHomeNoticeBodyChars).
			WithDetails(map[string]any{"max": settings.MaxHomeNoticeBodyChars})
	}

	if err := h.validateDefined(body); err != nil {
		return err
	}

	// The check above reads the saver's account from the request, which can
	// predate a second step switched off by another request in the meantime.
	// The same test runs on the row read inside the write's transaction, under
	// the instance lock that disabling a second step also takes.
	recheck := func(q database.Queryer) error {
		fresh, err := h.users.ByID(r.Context(), q, auth.MustUser(r.Context()).ID)
		if err != nil {
			return translateUserError(err)
		}
		return checkTwoFactorSettings(fresh, body)
	}
	before := h.currentValues(body)
	var save error
	if twoFactorRecheckNeeded(body) {
		save = h.settings.SetManyChecked(r.Context(), body, recheck)
	} else {
		save = h.settings.SetMany(r.Context(), body)
	}
	if save != nil {
		return responseOr(save, internalError)
	}
	h.noteSettings(r.Context(), before, body)
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"settings": h.visibleSettings(auth.MustUser(r.Context()))})
}

// --- settings as a document ---------------------------------------------------

// importSettings applies an exported settings document.
//
// Deliberately more forgiving than the ordinary save above. An export usually
// comes from another instance, where some of the values are row identifiers —
// the default registration group, the trial model, and the model the sign-up
// reviewer asks — that mean nothing here. Rejecting the whole file for those
// would make the feature useless exactly when it is wanted, so they are
// dropped and named in the response; everything else is applied.
//
// Unknown keys are skipped rather than refused for the same reason: a
// document written by a newer release should not be unusable by this one.
// Keys outside this administrator's grants are skipped and named too: a file
// spans several sections, and refusing it whole would drop the ones they may
// change.
func (h *Handlers) importSettings(w http.ResponseWriter, r *http.Request) error {
	var body map[string]string
	if err := httpx.DecodeJSON(w, r, &body, 256*1024); err != nil {
		return err
	}
	if len(body) == 0 {
		return httpx.BadRequestCode("settings_file_empty", "That file contains no settings.")
	}

	twoFactorCode := body["two_factor_code"]
	delete(body, "two_factor_code")
	if twoFactorCode == "" {
		twoFactorCode = r.Header.Get("X-Two-Factor-Code")
	}

	applied, skipped := h.importableSettings(r, body)
	h.dropRefusedImports(r, applied, &skipped, twoFactorCode)
	if err := h.clearDanglingReferences(r.Context(), applied, &skipped); err != nil {
		return err
	}
	for key, value := range applied {
		if d, ok := h.settings.Defined(key); ok && d.Validate != nil && d.Validate(value) != nil {
			delete(applied, key)
			skipped = append(skipped, key)
		}
	}

	// The two-step keys were checked against the request's snapshot above. The
	// same keys are checked again against the saver's row as the write commits,
	// as updateSettings does, and dropped and named there too.
	recheck := func(q database.Queryer) error {
		fresh, err := h.users.ByID(r.Context(), q, auth.MustUser(r.Context()).ID)
		if err != nil {
			return translateUserError(err)
		}
		for _, key := range twoFactorKeys {
			if value, present := applied[key]; present && checkTwoFactorSettings(fresh, map[string]string{key: value}) != nil {
				delete(applied, key)
				skipped = append(skipped, key)
			}
		}
		return nil
	}
	before := h.currentValues(applied)
	var save error
	if twoFactorRecheckNeeded(applied) {
		save = h.settings.SetManyChecked(r.Context(), applied, recheck)
	} else {
		save = h.settings.SetMany(r.Context(), applied)
	}
	if save != nil {
		return responseOr(save, internalError)
	}
	h.noteSettings(r.Context(), before, applied)
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"settings": h.visibleSettings(auth.MustUser(r.Context())),
		"applied":  len(applied),
		"skipped":  skipped,
	})
}

// importableSettings is the part of an imported document this administrator
// may write at all, and the keys left out of it.
func (h *Handlers) importableSettings(r *http.Request, body map[string]string) (map[string]string, []string) {
	applied := map[string]string{}
	skipped := []string{}

	for key, value := range body {
		if !hasPermission(auth.MustUser(r.Context()), h.settingPermission(key)) || !h.writable(key) || len(value) > settings.MaxValueBytes {
			skipped = append(skipped, key)
			continue
		}
		applied[key] = value
	}

	// The same rule the form's save keeps: an export shows a secret as the
	// mask, and importing that file back used to write the row of dots over
	// the real value — every challenge or provider sign-in behind it then
	// failing for everybody, with nothing on screen to say why.
	for _, key := range h.secretKeys() {
		if value, present := applied[key]; present && (value == "" || value == secretMask) {
			delete(applied, key)
		}
	}
	return applied, skipped
}

// dropRefusedImports drops from applied, and names in skipped, each value the
// ordinary save would refuse.
func (h *Handlers) dropRefusedImports(r *http.Request, applied map[string]string, skipped *[]string, twoFactorCode string) {
	drop := func(key string) {
		delete(applied, key)
		*skipped = append(*skipped, key)
	}
	for _, rule := range valueRules {
		for _, key := range rule.keys {
			if value, present := applied[key]; present && rule.check(key, value) != nil {
				drop(key)
			}
		}
	}
	for _, key := range themeChecked {
		if value, present := applied[key]; present && checkThemeSettings(map[string]string{key: value}) != nil {
			drop(key)
		}
	}
	// Dropped and named, like the rest of this document, rather than failing the
	// whole import: a file exported before this check existed can carry one.
	for _, key := range oidcURLKeys {
		if h.oidcURLRefused(key, applied[key]) {
			drop(key)
		}
	}
	// Dropped rather than refused, like everything else here — and for the
	// importer's own sake: a file from an instance that requires the second
	// step must not shut out an operator who has not switched it on yet.
	for _, key := range twoFactorKeys {
		if value, present := applied[key]; present {
			if checkTwoFactorSettings(auth.MustUser(r.Context()), map[string]string{key: value}) != nil {
				drop(key)
			}
		}
	}
	if value, present := applied[settings.SignupReviewPrompt]; present && strings.TrimSpace(value) != strings.TrimSpace(h.settings.Get(settings.SignupReviewPrompt)) {
		actor := auth.MustUser(r.Context())
		if !actor.TwoFactorEnabled() || strings.TrimSpace(twoFactorCode) == "" ||
			h.auth.VerifyTwoFactorCode(r.Context(), actor, strings.TrimSpace(twoFactorCode), h.clientIP(r)) != nil {
			drop(settings.SignupReviewPrompt)
		}
	}
	for key, bounds := range numericBounds {
		if raw, present := applied[key]; present {
			value, err := strconv.Atoi(strings.TrimSpace(raw))
			if err != nil || value < bounds[0] || value > bounds[1] {
				drop(key)
			}
		}
	}

	// The save refuses these lengths; the import drops the key and names it, so a
	// file from elsewhere cannot put a longer notice in front of signed-out visitors.
	for _, key := range overlongNotice(applied) {
		drop(key)
	}
}

// clearDanglingReferences clears, and names in skipped, each imported row
// identifier that names nothing here.
//
// A dangling identifier is cleared rather than carried, so the instance
// ends up in a state it can describe: "no default group" beats "a default
// group that does not exist". A lookup that failed says nothing about the
// row, so it fails the import instead: clearing on it used to wipe a
// working trial model or registration group whenever the database blinked.
func (h *Handlers) clearDanglingReferences(ctx context.Context, applied map[string]string, skipped *[]string) error {
	for _, key := range referenceKeys {
		value, present := applied[key]
		if !present {
			continue
		}
		refusal, err := h.referenceRefused(ctx, key, value)
		if err != nil {
			return httpx.Internal(err)
		}
		if refusal != nil {
			applied[key] = ""
			*skipped = append(*skipped, key)
		}
	}
	return nil
}

// purgeAttachments drops every stored image immediately.
//
// The same operation the daily schedule performs, on demand — because an
// operator who has just changed the policy, or who has been asked to delete
// something now, should not have to wait until three in the morning to find
// out whether it works.
//
// It does not touch uploads nobody has sent yet: those belong to a message
// being written, and taking them would break it mid-compose. The orphan
// window is what governs those.
func (h *Handlers) purgeAttachments(w http.ResponseWriter, r *http.Request) error {
	dropped, err := h.conversations.DiscardBefore(r.Context(), time.Now().UnixMilli())
	if err != nil {
		return httpx.Internal(err)
	}

	// Recorded as this cycle's run, so a manual purge at 02:00 does not leave
	// the scheduled one to repeat the same work an hour later.
	if err := h.settings.Set(r.Context(), settings.AttachmentPurgeLast,
		strconv.FormatInt(time.Now().UnixMilli(), 10)); err != nil {
		return httpx.Internal(err)
	}

	held, bytes, err := h.conversations.Held(r.Context())
	if err != nil {
		return httpx.Internal(err)
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"purged":      dropped,
		"attachments": map[string]any{"held": held, "bytes": bytes},
	})
}

var themeChecked = []string{settings.ThemeMode, settings.ThemeAccent, settings.ThemeBackgroundTint, settings.ThemeCustomAccent}

// checkThemeSettings holds the theme keys to the shapes the browser reads.
// Only the keys present are checked; a missing one is not being changed.
func checkThemeSettings(body map[string]string) error {
	if mode, present := body[settings.ThemeMode]; present && !settings.ValidThemeMode(mode) {
		return httpx.BadRequestCode("theme_mode_unknown", "Unknown theme mode %q.", mode).
			WithDetails(map[string]any{"value": mode})
	}
	for _, key := range []string{settings.ThemeAccent, settings.ThemeBackgroundTint} {
		if value, present := body[key]; present && !settings.ValidThemeAccent(value) {
			return httpx.BadRequestCode("setting_accent_invalid", "Setting %q must be an accent's name.", key).
				WithDetails(map[string]any{"setting": key})
		}
	}
	if value, present := body[settings.ThemeCustomAccent]; present && value != "" && !settings.ValidHexColor(value) {
		return httpx.BadRequestCode("setting_colour_invalid", "Setting %q must be a #rrggbb colour.", settings.ThemeCustomAccent).
			WithDetails(map[string]any{"setting": settings.ThemeCustomAccent})
	}
	return nil
}

// The OpenID Connect addresses a sign-in reaches, and the issuer discovery is
// fetched from. See settings.ValidOIDCURL.
var oidcURLKeys = []string{
	settings.OAuthOIDCIssuer,
	settings.OAuthOIDCAuthURL,
	settings.OAuthOIDCTokenURL,
	settings.OAuthOIDCUserInfoURL,
}

// oidcURLRefused reports whether saving value under key would store an address
// a sign-in may not use. Trimmed the way the sign-in reads the setting, so what
// is checked is what would be used. A value already stored is not refused here:
// keeping it changes nothing, the sign-in refuses it at use, and refusing it on
// every save would block each other change on the page for an address nobody
// typed this time.
func (h *Handlers) oidcURLRefused(key, value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || settings.ValidOIDCURL(value) {
		return false
	}
	return value != strings.TrimSpace(h.settings.Get(key))
}

// checkOIDCSettings refuses a new plaintext OpenID Connect address when it is
// saved. The code lets the screen say which field to change, and the setting
// travels in details because the message beside it is English only. An empty
// value is allowed: it clears the override.
func (h *Handlers) checkOIDCSettings(body map[string]string) error {
	for _, key := range oidcURLKeys {
		if h.oidcURLRefused(key, body[key]) {
			return httpx.BadRequestCode("oidc_url_not_https",
				"Setting %q must be an https address; plain http is allowed only for a loopback address.", key).
				WithDetails(map[string]any{"setting": key})
		}
	}
	return nil
}

func (h *Handlers) putLoginBackground(w http.ResponseWriter, r *http.Request) error {
	variant := settings.NormalizeVariant(r.PathValue("variant"))
	if !settings.ValidLoginBackgroundVariants[variant] {
		return httpx.BadRequestCode("login_background_variant_unknown", "Unknown login background variant.")
	}

	var body struct {
		// Sent by the admin screen but never trusted: the stored type is sniffed
		// from the bytes. It stays declared because the decoder is strict, and
		// rejecting the field the screen sends would fail every upload.
		Mime string `json:"mime"`
		Data string `json:"data"`
		// A page instead of a picture. Present means this is one; the two
		// are not combined.
		HTML *string `json:"html"`
	}
	if err := httpx.DecodeJSON(w, r, &body, settings.MaxLoginBackgroundBytes*4/3+16*1024); err != nil {
		return err
	}

	if body.HTML != nil {
		// A page runs script for every visitor, signed in or not, and the
		// front door frames it with the sign-in form in view. The settings
		// grant covers pictures; a delegated holder must not be able to put
		// a page in front of people that sends what they type somewhere else,
		// so the page itself is reserved for a super administrator.
		if !auth.MustUser(r.Context()).IsSuperAdmin() {
			return permissionDenied()
		}
		at, err := h.settings.SetHTMLBackground(r.Context(), variant, *body.HTML)
		switch {
		case errors.Is(err, settings.ErrLoginBackgroundTooLarge):
			return httpx.BadRequestCode("page_too_large", "That page is too large.")
		case errors.Is(err, settings.ErrLoginBackgroundUnsupported):
			return httpx.BadRequestCode("page_empty", "The page is empty.")
		case err != nil:
			return httpx.Internal(err)
		}
		return httpx.WriteJSON(w, http.StatusOK, map[string]any{
			"url":        fmt.Sprintf("/api/site/login-background/%s?v=%d", variant, at),
			"html":       true,
			"updated_at": at,
		})
	}

	raw := body.Data
	if comma := strings.Index(raw, ","); comma != -1 && strings.Contains(raw[:comma], "base64") {
		raw = raw[comma+1:]
	}
	raw = strings.TrimSpace(raw)
	raw = strings.ReplaceAll(raw, " ", "")
	raw = strings.ReplaceAll(raw, "\n", "")
	raw = strings.ReplaceAll(raw, "\r", "")
	raw = strings.ReplaceAll(raw, "\t", "")
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return httpx.BadRequestCode("image_base64_invalid", "Image data is not valid base64.")
	}

	at, err := h.settings.SetLoginBackground(r.Context(), variant, data)
	if err != nil {
		switch {
		case errors.Is(err, settings.ErrLoginBackgroundUnsupported):
			return httpx.BadRequestCode("login_background_type", "Login backgrounds must be JPEG, PNG, WebP or AVIF.")
		case errors.Is(err, settings.ErrLoginBackgroundTooLarge):
			return httpx.BadRequestCode("image_too_large", "That image is too large.")
		default:
			return httpx.Internal(err)
		}
	}

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"url":        fmt.Sprintf("/api/site/login-background/%s?v=%d", variant, at),
		"updated_at": at,
	})
}

func (h *Handlers) deleteLoginBackground(w http.ResponseWriter, r *http.Request) error {
	variant := settings.NormalizeVariant(r.PathValue("variant"))
	if !settings.ValidLoginBackgroundVariants[variant] {
		return httpx.BadRequestCode("login_background_variant_unknown", "Unknown login background variant.")
	}

	if err := h.settings.DeleteLoginBackground(r.Context(), variant); err != nil {
		return httpx.Internal(err)
	}
	return httpx.NoContent(w)
}

func (h *Handlers) putLogo(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		// Sent by the admin screen but never trusted; see putLoginBackground.
		Mime string `json:"mime"`
		Data string `json:"data"`
	}
	if err := httpx.DecodeJSON(w, r, &body, settings.MaxLogoBytes*4/3+16*1024); err != nil {
		return err
	}

	raw := body.Data
	if comma := strings.Index(raw, ","); comma != -1 && strings.Contains(raw[:comma], "base64") {
		raw = raw[comma+1:]
	}
	raw = strings.TrimSpace(raw)
	raw = strings.ReplaceAll(raw, " ", "")
	raw = strings.ReplaceAll(raw, "\n", "")
	raw = strings.ReplaceAll(raw, "\r", "")
	raw = strings.ReplaceAll(raw, "\t", "")
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return httpx.BadRequestCode("image_base64_invalid", "Image data is not valid base64.")
	}

	at, err := h.settings.SetSiteLogo(r.Context(), data)
	if err != nil {
		switch {
		case errors.Is(err, settings.ErrLogoUnsupported):
			return httpx.BadRequestCode("logo_type", "Logo must be PNG, JPEG, SVG, WebP, AVIF, GIF or ICO.")
		case errors.Is(err, settings.ErrLogoTooLarge):
			return httpx.BadRequestCode("image_too_large", "That image is too large.")
		default:
			return httpx.Internal(err)
		}
	}

	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"url":        fmt.Sprintf("/api/site/logo?v=%d", at),
		"updated_at": at,
	})
}

func (h *Handlers) deleteLogo(w http.ResponseWriter, r *http.Request) error {
	if err := h.settings.DeleteSiteLogo(r.Context()); err != nil {
		return httpx.Internal(err)
	}
	return httpx.NoContent(w)
}

// writable reports whether an administrator may write key: a core key in
// the table above, or one an enabled plugin defined.
func (h *Handlers) writable(key string) bool {
	if writableSettings[key] {
		return true
	}
	_, defined := h.settings.Defined(key)
	return defined
}

// validateDefined runs each plugin setting's own validator. The core keys
// are checked one by one above; a plugin's rules travel with its definition
// so this file never has to learn them.
func (h *Handlers) validateDefined(body map[string]string) error {
	for key, value := range body {
		if d, ok := h.settings.Defined(key); ok && d.Validate != nil {
			if err := d.Validate(value); err != nil {
				return httpx.BadRequest("Setting %q: %s", key, err.Error())
			}
		}
	}
	return nil
}

// secretKeys is every credential this server knows: the compiled-in ones, and
// those of plugins installed while it runs. A switched-off plugin's are included
// too: redacting a key nothing shows costs nothing, and missing one would hand
// its credential out.
//
// It reads this server's settings service rather than the process-wide
// registry, because the registry does not see plugins installed at run time,
// and their credentials are the ones most likely to be missing from it.
func (h *Handlers) secretKeys() []string {
	out := append([]string(nil), secretSettings...)
	for _, d := range h.settings.AllDefinitions() {
		if d.Secret {
			out = append(out, d.Key)
		}
	}
	return out
}

// Settings that are credentials. They are written through this endpoint and
// never read back out of it.
var secretSettings = []string{
	settings.TurnstileSecretKey,
	settings.OAuthGitHubSecret,
	settings.OAuthGoogleSecret,
	settings.OAuthOIDCClientSecret,
}

// Enough to show a field is filled in and nothing an attacker could use. A
// provider's API key carries a four-character hint for the same job; a
// Turnstile secret is short enough that even four characters is more than the
// screen needs.
const secretMask = "••••••••"

// redactedWith copies the settings with each of secrets masked.
//
// A copy, because All() hands back the live map and masking it in place would
// blank the running configuration. This is the endpoint an administrator
// reads, so the mask is not about them — it is about the response existing at
// all: a secret in a JSON body is a secret in a proxy log, a browser cache
// and whatever the operator pasted the response into. The list is the
// server's own (Handlers.secretKeys), never a registry-wide one.
func redactedWith(all map[string]string, secrets []string) map[string]string {
	out := make(map[string]string, len(all))
	for key, value := range all {
		out[key] = value
	}
	for _, key := range secrets {
		if out[key] != "" {
			out[key] = secretMask
		}
	}
	return out
}
