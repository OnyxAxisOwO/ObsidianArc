// Package settings is the instance-wide key/value store an administrator can
// change without a restart: whether registration is open, what the site is
// called, which group new accounts join.
//
// The whole table is a handful of rows read on nearly every request, so it is
// cached in memory. Writers refresh their cache on commit, and peer servers
// reload when the shared settings revision changes.
package settings

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/database"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/plugingate"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/secret"
)

// MaxValueBytes is the most one setting value may take, in bytes, whether a
// core setting or a plugin's. The backoffice repeats it as SETTING_MAX_BYTES
// (web/src/views/admin/settingsDraft.ts) to warn before it sends a value the
// server would refuse; testdata/limits.json holds both copies to one number.
const MaxValueBytes = 8 << 10

// Known keys. Anything not listed here is still storable — the admin UI only
// offers these, and a future module can add its own without a migration.
const (
	SiteName                   = "site.name"
	SiteDescription            = "site.description"
	ProfileShowSignupUserAgent = "profile.show_signup_user_agent"
	AvatarProvider             = "profile.avatar_provider"
	// Layout position of the sign-in / registration card on the auth page:
	// "center" by default, or "left" / "right" when docked beside wallpaper.
	SiteAuthCardPosition = "site.auth_card_position"
	// The instance's own look. Each is what a reader who has never chosen
	// gets — or, with ThemeEnforce on, what everybody gets: the account's
	// own appearance settings step aside. Empty accents mean "the built-in
	// one", so an instance that never opens this card looks as it did.
	ThemeMode           = "theme.mode"
	ThemeAccent         = "theme.accent"
	ThemeCustomAccent   = "theme.custom_accent"
	ThemeBackgroundTint = "theme.background_accent"
	ThemeWallpaperDim   = "theme.wallpaper_dim"
	ThemeWallpaperBlur  = "theme.wallpaper_blur"
	ThemeTranslucency   = "theme.surface_translucency"
	ThemePanelBlur      = "theme.panel_blur"
	ThemeEnforce        = "theme.enforce"
	// The drifting characters behind an empty conversation. On by default, and
	// each reader may still switch it off for themselves; off here is off for
	// everyone, and the reader's own switch is not offered.
	ThemeAsciiField = "theme.ascii_field"
	// The About panel's heading and Markdown introduction. Empty is the normal
	// state and means "use the instance name and the built-in introduction",
	// so an operator who never opens this screen still gets a sensible page.
	AboutTitle = "about.title"
	AboutBody  = "about.body"
	// Whether the About drawer reveals version, uptime, and the contributors
	// list to non-admin users. Enabled by default as a way to support and credit
	// the Obsidian Arc project.
	AboutShowSoftwareInfo = "about.show_software_info"
	// Whether the backoffice tells a super administrator that a newer release
	// exists. Off means the server never asks the release feed at all.
	UpdateCheck = "update.check"
	// A standing notice above the chat. Unlike an announcement, which is a
	// dated thing someone reads once, this is a property of the instance: it
	// stays until an operator takes it down. Empty means there is none.
	HomeNotice = "home.notice"
	// Whether a reader may put it away. Off is for a notice that has to keep
	// saying itself — a maintenance window, a policy nobody may miss.
	HomeNoticeDismissible = "home.notice_dismissible"
	// The notice is a strip of one line, and this is what opens from it: the
	// whole text, in Markdown. Empty means the strip has nothing behind it.
	HomeNoticeBody = "home.notice_body"
	// How loudly the strip says it: HomeNoticeTones.
	HomeNoticeTone      = "home.notice_tone"
	TermsTitle          = "legal.terms_title"
	TermsBody           = "legal.terms_body"
	TermsEnabled        = "legal.terms_enabled"
	TermsRequired       = "legal.terms_required"
	PrivacyTitle        = "legal.privacy_title"
	PrivacyBody         = "legal.privacy_body"
	PrivacyEnabled      = "legal.privacy_enabled"
	PrivacyRequired     = "legal.privacy_required"
	RegistrationEnabled = "registration.enabled"
	RegistrationGroup   = "registration.default_group"
	RequireEmail        = "registration.require_email"
	VerifyEmail         = "registration.verify_email"
	EmailDomains        = "registration.email_domains"
	SignupsPerMinute    = "registration.per_minute"
	SignupsPerHour      = "registration.per_hour"
	// Per address, unlike the two above, which are one counter for the whole
	// instance: a flood from one place should not lock out everybody else.
	SignupsPerIP       = "registration.per_ip"
	SignupsIPWindowMin = "registration.per_ip_window_minutes"

	// Invite codes. The backoffice shows these as one "registration mode"
	// select (open / invite / closed), but they are two independent booleans
	// underneath: invite-only is RegistrationEnabled true and InvitesRequired
	// true, and closed is RegistrationEnabled false regardless of this one —
	// see settings.InviteMode, which is the one place that composes them.
	InvitesRequired = "invites.required"
	// Whether an account gets a personal code of its own to hand to friends,
	// separate from whether a code is required to register at all: an
	// instance can require one at the door while never asking its own
	// members to bring anyone.
	InvitesUserEnabled = "invites.user_enabled"
	// Successful invites one personal code may credit before it stops
	// counting toward its owner's reward — the code itself keeps working
	// past this, since registering through it still seats someone in its
	// group; only the reward is capped. 0 = unlimited.
	InvitesUserLimit = "invites.user_limit"
	// Reset cards granted to the inviter per qualifying invitee, and how many
	// days each is good for. 0 cards is the instance-wide off switch for the
	// reward, independent of whether personal codes exist at all.
	InvitesRewardCards    = "invites.reward_cards"
	InvitesRewardCardDays = "invites.reward_card_days"
	// How many qualifying invites earn one payout of InvitesRewardCards: 1
	// pays every time (the original behaviour), 3 pays the 3rd, 6th, 9th and
	// so on. A cadence rather than a second card count, because "how many
	// invites" and "how many cards" are different numbers an operator tunes
	// separately — a partner program wants a big number rarely, a referral
	// scheme wants a small one often.
	InvitesRewardEvery = "invites.reward_every"

	// Cloudflare Turnstile. The site key is public — it is in the page's
	// markup — and the secret is write-only: it is redacted out of every
	// response, the way a provider's API key is.
	TurnstileSiteKey   = "turnstile.site_key"
	TurnstileSecretKey = "turnstile.secret_key"
	TurnstileOnLogin   = "turnstile.on_login"
	TurnstileOnSignup  = "turnstile.on_signup"
	TurnstileOnAPIKey  = "turnstile.on_api_key"
	TurnstileOnRedeem  = "turnstile.on_redeem"
	// Feedback is the one scene an account reaches while already signed in
	// and with nothing to gain, so it is off by default: it earns its
	// challenge only on an instance that has actually been spammed.
	TurnstileOnFeedback = "turnstile.on_feedback"
	// The generation lab: every picture is provider money, so it has its own
	// switches for the Turnstile widget and a proof of work, and the plugin
	// guards ask through the same door (auth.GuardImages).
	TurnstileOnImages = "turnstile.on_images"
	PoWOnImages       = "security.pow_on_images"

	// Registration Captcha mode and self-developed Proof-of-Work settings.
	// Captcha mode controls the challenge required at sign-up: "off",
	// "turnstile", "pow", or "both" — or a mode a plugin added (see
	// AddCaptchaMode), which the plugin's own guard answers for.
	RegistrationCaptchaMode = "registration.captcha_mode"
	CaptchaModeOff          = "off"
	CaptchaModeTurnstile    = "turnstile"
	CaptchaModePoW          = "pow"
	CaptchaModeBoth         = "both"

	PoWBaseMaxNumber     = "security.pow_base_max_number"
	PoWElevatedMaxNumber = "security.pow_elevated_max_number"
	PoWThreshold         = "security.pow_threshold"

	// How many days the administrators' audit trail is kept. The super
	// administrator's alone: a delegated operator who could shorten it could
	// erase their own last week.
	AuditRetentionDays       = "audit.retention_days"
	APIRequestContentEnabled = "api.request_content_enabled"

	// Signing in with an account somebody already holds somewhere else. Each
	// provider is a switch and a pair of credentials from its own console;
	// the secret is write-only, the way the Turnstile one is.
	//
	// The switch is separate from the credentials on purpose: an operator
	// pasting a client id is configuring, not yet opening a second front
	// door, and a button that appeared the moment a key was saved would be a
	// button nobody had finished setting up.
	OAuthGitHubEnabled        = "oauth.github_enabled"
	OAuthGitHubID             = "oauth.github_client_id"
	OAuthGitHubSecret         = "oauth.github_client_secret"
	OAuthGoogleEnabled        = "oauth.google_enabled"
	OAuthGoogleID             = "oauth.google_client_id"
	OAuthGoogleSecret         = "oauth.google_client_secret"
	OAuthOIDCEnabled          = "oauth.oidc_enabled"
	OAuthOIDCClientID         = "oauth.oidc_client_id"
	OAuthOIDCClientSecret     = "oauth.oidc_client_secret"
	OAuthOIDCIssuer           = "oauth.oidc_issuer"
	OAuthOIDCDisplayName      = "oauth.oidc_display_name"
	OAuthOIDCScopes           = "oauth.oidc_scopes"
	OAuthOIDCAuthURL          = "oauth.oidc_auth_url"
	OAuthOIDCTokenURL         = "oauth.oidc_token_url"
	OAuthOIDCUserInfoURL      = "oauth.oidc_userinfo_url"
	OAuthOIDCTrustEmail       = "oauth.oidc_trust_email"
	OAuthThirdPartyOnlySignup = "oauth.third_party_only_signup"
	OAuthOIDCOnlySignup       = "oauth.oidc_only_signup"
	// Whether every account, including ones that predate this switch, must
	// carry a linked OIDC identity before it may keep using the rest of the
	// API. Separate from OAuthThirdPartyOnlySignup, which only closes the door new
	// accounts walk through: an operator moving an existing user base onto a
	// single sign-on provider needs the people already inside to link too,
	// not just the ones who have not registered yet.
	OAuthOIDCRequireForAll = "oauth.oidc_require_for_all"
	// Whether a provider identity nobody here knows may open an account, or
	// only sign in to one that already exists. On, because an instance that
	// has closed registration already refuses it through
	// registration.enabled, and one that has not has just been handed a
	// visitor a provider vouches for.
	OAuthAllowSignup           = "oauth.allow_signup"
	OAuthAllowPassword         = "oauth.allow_password"
	OAuthRequirePassword       = "oauth.require_password"
	OAuthRequireUsername       = "oauth.require_username"
	OAuthOIDCRequireCompletion = "oauth.oidc_require_completion"
	// Whether an address a provider has verified may adopt the account that
	// already holds it, instead of being refused as taken. On: it is what
	// makes "sign in with Google" work for the people who registered with a
	// password months ago, and the address is proven before it is believed.
	OAuthLinkByEmail = "oauth.link_by_email"

	// Whether a reader is told which operator answered their report. On by
	// default: an answer signed by a person reads as one, and the people
	// answering are the same handful whose names are already on the
	// announcements. An instance that would rather its staff not be
	// addressed by name can turn it off, and then the name does not leave
	// the server at all.
	FeedbackShowStaffName = "feedback.show_staff_name"

	// Asking a model whether a sign-up looks like a person. What an operator
	// chooses is whether it runs, which model answers, the mode, what a refusal
	// says, and optionally custom review instructions. Modifying the custom
	// prompt requires two-factor authentication to protect the door.
	SignupReviewOAuth         = "security.signup_review_oauth"
	SignupReview              = "security.signup_review"
	SignupReviewModel         = "security.signup_review_model"
	SignupReviewMode          = "security.signup_review_mode"
	SignupReviewPrompt        = "security.signup_review_prompt"
	SignupReviewRefusal       = "security.signup_review_refusal"
	SignupReviewRestrictHours = "security.signup_review_restrict_hours"
	// Two-step sign-in. Who must switch it on, the name an authenticator
	// app files the entry under, and how many days a browser may skip the
	// code once somebody has typed one on it.
	TwoFactorPolicy       = "security.two_factor_policy"
	TwoFactorIssuer       = "security.two_factor_issuer"
	TwoFactorRememberDays = "security.two_factor_remember_days"
	// Whether installing, disabling or uninstalling plugins requires a two-step code.
	TwoFactorPluginManage = "security.two_factor_plugin_manage"
	// Asking for a code again at the backoffice's door, not just at sign-in:
	// how often (one of the BackofficeVerify modes below), and the minutes
	// that mode counts.
	TwoFactorBackofficeMode    = "security.two_factor_backoffice_mode"
	TwoFactorBackofficeMinutes = "security.two_factor_backoffice_minutes"
	// Whether a visit to the backoffice ends when the requests start coming
	// from another network, or from another browser, than the one that
	// typed the code.
	TwoFactorBackofficeNetwork = "security.two_factor_backoffice_network"
	TwoFactorBackofficeBrowser = "security.two_factor_backoffice_browser"
	// Whether signing in from a device this account has never used before
	// mails the owner a short notice. Off by default for the same reason
	// every other mail-sending switch here is: it does nothing until an
	// operator has both SMTP configured and turned it on.
	NewDeviceEmail          = "security.new_device_email"
	ChatChallengeRequests   = "security.chat_challenge_requests"
	ChatChallengeWindowSecs = "security.chat_challenge_window_seconds"
	ChatChallengeClearMins  = "security.chat_challenge_clear_minutes"
	AdminsBypassQuota       = "quota.admins_bypass"
	UsageDisplay            = "quota.usage_display"
	QuotaMaxConcurrent      = "quota.max_concurrent"
	// The check-in feature: whether it is on, the time zone a "day" is counted
	// in, and its rewards as one JSON document the administrator's page edits
	// through its own endpoint (internal/checkin), not the generic settings one.
	CheckinEnabled       = "checkin.enabled"
	CheckinTimezone      = "checkin.timezone"
	CheckinConfig        = "checkin.config"
	LandingMode          = "landing.mode"
	LandingIntro         = "landing.intro"
	TrialEnabled         = "landing.trial_enabled"
	TrialTurns           = "landing.trial_turns"
	TrialModel           = "landing.trial_model"
	DefaultSystemPrompt  = "chat.default_system_prompt"
	ConversationMaxTurns = "chat.max_turns"
	AllowArchive         = "chat.allow_archive"
	// The per-message web search switch. Off by default: a search sends the
	// reader's question to a third party, so it is a deliberate choice both
	// for the operator and for the person typing.
	WebSearch         = "chat.web_search"
	WebSearchEndpoint = "chat.web_search_endpoint"
	WebSearchResults  = "chat.web_search_results"
	APIEnabled        = "api.enabled"
	// The model square: the public /pricing page and the read-only
	// /api/pricing endpoint behind it. Both default on because the square is
	// a public catalogue by design; pricing.public only decides whether a
	// session is required, while pricing.enabled takes the surface away
	// altogether.
	PricingEnabled   = "pricing.enabled"
	PricingPublic    = "pricing.public"
	AttachmentMaxMB  = "attachments.max_mb"
	AttachmentRetain = "attachments.retain"
	// Whether the generation lab keeps what it makes. Off, a picture is shown
	// once in the answer and never stored: no attachment, no history row.
	ImageHistory         = "images.history"
	AttachmentPurgeDays  = "attachments.purge_after_days"
	AttachmentPurgeDaily = "attachments.purge_daily_at"
	AttachmentOrphanMins = "attachments.orphan_minutes"

	// Liveness. The window is both "how far back counts as evidence" and
	// "how quiet a model has to be before the system asks it directly",
	// because those are the same question asked from two sides.
	HealthProbe        = "health.probe"
	HealthWindowMins   = "health.window_minutes"
	HealthDisableAfter = "health.disable_after"
	HealthRetainDays   = "health.retain_days"
	// A second way to disable: not "it failed three times running" but "it
	// has been failing one turn in four all afternoon". A model can be badly
	// broken without ever failing twice in a row.
	HealthDisableBelow = "health.disable_below"
	// What readers are told. Off by default: an availability figure is an
	// operator's own record of their instance, and publishing it is a choice.
	HealthShowUsers = "health.show_users"
	HealthWarnBelow = "health.warn_below"
	// When uptime was last reset by an administrator. Epoch milliseconds, or
	// zero if never reset. Everything before this moment is excluded from
	// availability figures.
	HealthResetAt = "health.reset_at"
	// Written by the janitor rather than by a form, so that a restart does
	// not lose track of whether today's purge already happened. Readable in
	// the settings response and deliberately absent from the writable set.
	AttachmentPurgeLast = "attachments.purge_last_run"

	// The leaderboard readers may open from the account menu. Off by default
	// for the reason uptime is: it tells every account what the others have
	// been doing, and that is a thing an operator decides to publish rather
	// than a thing an upgrade publishes for them.
	LeaderboardShowUsers = "leaderboard.show_users"
	// How the other people on it are named. See LeaderboardIdentities.
	LeaderboardIdentity = "leaderboard.identity"
	// How many places are shown. The reader's own place is shown whatever it
	// is, so this bounds the list, not who can find themselves on it.
	LeaderboardSize = "leaderboard.size"
	// Whether the busiest-models board is shown beside the accounts one.
	LeaderboardShowModels = "leaderboard.show_models"

	// The browser tab and the PWA install card. Both fall back to the site's
	// own name (and, for the description, site.description) rather than
	// needing a second copy typed in — an operator who never opens this card
	// still gets a tab and an install prompt that say who they are, not
	// "Obsidian Arc" on every instance at once.
	SiteBrowserTitle = "site.browser_title"
	PWAName          = "pwa.name"
	PWAShortName     = "pwa.short_name"
	PWADescription   = "pwa.description"
	// #rrggbb only — see ValidHexColor. Kept as two settings rather than one
	// because a manifest itself distinguishes the browser chrome's tint from
	// the splash screen shown behind the icon while the app loads.
	PWAThemeColor      = "pwa.theme_color"
	PWABackgroundColor = "pwa.background_color"
	// Empty means the built-in mark (the same triangle the favicon already
	// draws). Validated like an avatar — see ValidPWAIconURL — because a
	// root-relative path or a data URI are the only references the image
	// policy (`img-src 'self' data: blob:`) actually allows through.
	PWAIconURL = "pwa.icon_url"
)

// MaxAttachmentCeilingMB bounds what an operator may set. A per-file limit
// larger than this is not a policy, it is a way to run out of memory: an
// upload is read into a buffer before it is stored.
const MaxAttachmentCeilingMB = 64

// How the usage figures are phrased for a user. An operator who has set
// generous limits usually wants a reassuring "80% left"; one running a tight
// instance wants "20% used" or the raw numbers. It changes only the wording —
// what is enforced is the same either way.
const (
	UsageAbsolute  = "absolute"
	UsageRemaining = "remaining"
	UsageUsed      = "used"
)

// What a visitor with no account is shown at the front door.
const (
	// Straight to the sign-in card. What the instance did before there
	// was a choice, and still the default.
	LandingLogin = "login"
	// A page the operator writes, with a way in from it.
	LandingIntroPage = "intro"
	// The chat itself, read-only unless a trial is enabled.
	LandingChat = "chat"
	// The product's own front page — written here rather than by the
	// operator, so an instance gets one without anybody composing HTML.
	// It says what the software is; `intro` is still how an operator says
	// what *their* instance is.
	LandingSite = "site"
)

var LandingModes = []string{LandingLogin, LandingIntroPage, LandingChat, LandingSite}

func ValidLandingMode(value string) bool {
	return slices.Contains(LandingModes, value)
}

// The two ways a notice can ask for attention. Two, and drawn from the
// interface's own tokens, so a warning is the danger tone and never a colour an
// operator picked.
const (
	HomeNoticeToneInfo    = "info"
	HomeNoticeToneWarning = "warning"
)

func ValidHomeNoticeTone(value string) bool {
	return value == HomeNoticeToneInfo || value == HomeNoticeToneWarning
}

// The most a notice may say. The strip is one line and the body a screenful;
// both are served to people who have not signed in, so neither is unbounded.
const (
	MaxHomeNoticeTitleChars = 300
	MaxHomeNoticeBodyChars  = 4000
)

// Where the sign-in / registration card sits on the screen.
const (
	AuthCardPositionCenter     = "center"
	AuthCardPositionLeft       = "left"
	AuthCardPositionRight      = "right"
	AuthCardPositionLeftPanel  = "left-panel"
	AuthCardPositionRightPanel = "right-panel"
)

var AuthCardPositions = []string{AuthCardPositionCenter, AuthCardPositionLeft, AuthCardPositionRight, AuthCardPositionLeftPanel, AuthCardPositionRightPanel}

func ValidAuthCardPosition(value string) bool {
	return slices.Contains(AuthCardPositions, value)
}

// The ceiling on a trial, enforced here rather than trusted from the
// form: every trial turn is spent from the operator's own credit by
// someone who has not identified themselves.
const MaxTrialTurns = 20

// UsageDisplays is the set the admin form offers and the only set the server
// accepts, so a typo cannot leave every user looking at a blank figure.
var UsageDisplays = []string{UsageAbsolute, UsageRemaining, UsageUsed}

func ValidUsageDisplay(value string) bool {
	return slices.Contains(UsageDisplays, value)
}

// How the leaderboard names the accounts on it, other than the reader's own.
const (
	// The name and picture each person chose for themselves, which is what
	// they already show everyone they talk to here.
	LeaderboardNickname = "nickname"
	// Nobody but the reader: everyone else is a place number. For an
	// instance whose users would rather not be seen to spend.
	LeaderboardAnonymous = "anonymous"
	// The nickname with the handle under it, as the backoffice shows them.
	// Nicknames are not unique; handles are.
	LeaderboardHandle = "handle"
)

var LeaderboardIdentities = []string{LeaderboardNickname, LeaderboardAnonymous, LeaderboardHandle}

func ValidLeaderboardIdentity(value string) bool {
	return slices.Contains(LeaderboardIdentities, value)
}

// MaxLeaderboardSize bounds the list. Every place shown costs a lookup for its
// picture, and past a hundred it is a table rather than a leaderboard.
const MaxLeaderboardSize = 100

// Who has to have two-step sign-in switched on. Each level includes the
// one before it: an administrator who must enrol before signing in has
// certainly enrolled before opening the backoffice.
const (
	// Anybody may switch it on; nobody has to.
	TwoFactorOptional = "optional"
	// Administrators may sign in and chat without it, but the backoffice
	// refuses them until they have it — the pages that can change who
	// everybody else is are the ones worth a second lock.
	TwoFactorBackoffice = "backoffice"
	// Administrators must enrol before the product will do anything else.
	TwoFactorAdmins = "admins"
	// Every account must enrol before the product will do anything else.
	TwoFactorEveryone = "everyone"
)

var TwoFactorPolicies = []string{TwoFactorOptional, TwoFactorBackoffice, TwoFactorAdmins, TwoFactorEveryone}

func ValidTwoFactorPolicy(value string) bool {
	return slices.Contains(TwoFactorPolicies, value)
}

// MaxTwoFactorRememberDays bounds "don't ask on this browser". A year is
// already longer than most people keep a browser profile.
const MaxTwoFactorRememberDays = 365

// How often the backoffice asks for a code again, on top of the one signing
// in took. Every mode but off makes the minutes mean something different,
// because "how long" is a different question for each.
const (
	BackofficeVerifyOff = "off"
	// Every visit: leaving the backoffice — back to the chat, a reload, a
	// closed tab — ends it, and so do the minutes without a request, for
	// the tab that was simply left open.
	BackofficeVerifyVisit = "visit"
	// After idling: working in the backoffice keeps it open, coming and
	// going does not close it, and the minutes without a request do.
	BackofficeVerifyIdle = "idle"
	// On a schedule: one code is good for the minutes after it was typed,
	// whatever happens in them, and then another is asked for.
	BackofficeVerifyInterval = "interval"
)

var BackofficeVerifyModes = []string{BackofficeVerifyOff, BackofficeVerifyVisit, BackofficeVerifyIdle, BackofficeVerifyInterval}

func ValidBackofficeVerifyMode(value string) bool {
	return slices.Contains(BackofficeVerifyModes, value)
}

// MaxTwoFactorBackofficeMinutes bounds the minutes: a week, which is already
// "once in a while" rather than a lock anybody would notice.
const MaxTwoFactorBackofficeMinutes = 7 * 24 * 60

// Which plugin brought each extra mode, so a mode whose plugin is switched
// off stops being one.
var pluginCaptchaModes = map[string]string{}

// AddCaptchaMode makes value a valid registration.captcha_mode while plugin is
// enabled. A plugin that stands a challenge in front of sign-up offers it as
// one of the choices in the same select rather than as a switch of its own:
// one setting owns which challenge a sign-up needs, and a second switch for
// the same thing would be a second source of truth. Called from init.
func AddCaptchaMode(plugin, value string) {
	// An unowned mode would be valid whatever plugin is switched off: the gate
	// allows the empty name, so it would be a core mode that nobody added.
	if plugin == "" {
		panic("settings: captcha mode " + value + " has no owner")
	}
	if _, taken := pluginCaptchaModes[value]; taken || coreCaptchaMode(value) {
		panic("settings: captcha mode " + value + " already exists")
	}
	pluginCaptchaModes[value] = plugin
}

func coreCaptchaMode(value string) bool {
	switch value {
	case CaptchaModeOff, CaptchaModeTurnstile, CaptchaModePoW, CaptchaModeBoth:
		return true
	}
	return false
}

// CaptchaModes lists the modes plugins added, by the plugin that owns each.
func CaptchaModes() map[string]string {
	out := make(map[string]string, len(pluginCaptchaModes))
	for mode, plugin := range pluginCaptchaModes {
		out[mode] = plugin
	}
	return out
}

// ValidCaptchaMode reports whether value is a mode this server answers for
// now: a core one, or one whose plugin is enabled.
func (s *Service) ValidCaptchaMode(value string) bool {
	if coreCaptchaMode(value) {
		return true
	}
	plugin, ok := pluginCaptchaModes[value]
	if !ok {
		s.dyn.mu.RLock()
		plugin, ok = s.dyn.modes[value]
		s.dyn.mu.RUnlock()
	}
	return ok && s.gate.Allows(plugin)
}

// RegistrationCaptchaMode is the stored mode, or Turnstile for one this
// server cannot answer for — the fallback a value from a newer build always
// had, and now also a switched-off plugin's: the sign-up keeps a challenge
// rather than silently losing the one the operator chose.
func (s *Service) RegistrationCaptchaMode() string {
	mode := s.Get(RegistrationCaptchaMode)
	if s.ValidCaptchaMode(mode) {
		return mode
	}
	return CaptchaModeTurnstile
}

// SignupTurnstileOn is whether the sign-up form's Turnstile answer is checked.
//
// The operator's switch (TurnstileOnSignup) decides it, as it always has — it
// is off by default even while the stored mode says Turnstile, so a keyless
// instance is not locked out of registering. Two cases the switch must not
// decide. The fallback in RegistrationCaptchaMode: a mode this server cannot
// answer for (a plugin's, once that plugin is off) is replaced by Turnstile
// precisely so the sign-up keeps a challenge, and the switch was never turned
// on by somebody who had chosen another mode. And a Turnstile mode with a site
// key saved: the sign-up page draws the widget from the mode and the key alone,
// so a switch left off showed a widget that nothing checked.
func (s *Service) SignupTurnstileOn() bool {
	if s.Bool(TurnstileOnSignup) {
		return true
	}
	mode := s.Get(RegistrationCaptchaMode)
	if !s.ValidCaptchaMode(mode) {
		return true
	}
	if mode == CaptchaModeTurnstile || mode == CaptchaModeBoth {
		return s.Get(TurnstileSiteKey) != ""
	}
	return false
}

func (s *Service) PoWBaseMaxNumber() int64 {
	val, err := strconv.ParseInt(s.Get(PoWBaseMaxNumber), 10, 64)
	if err != nil || val <= 0 {
		return 50000
	}
	return val
}

func (s *Service) PoWElevatedMaxNumber() int64 {
	val, err := strconv.ParseInt(s.Get(PoWElevatedMaxNumber), 10, 64)
	if err != nil || val <= 0 {
		return 500000
	}
	return val
}

func (s *Service) PoWThreshold() int {
	return s.Int(PoWThreshold, 10)
}

// What the backoffice's one registration-mode select actually means, and
// what GET /api/site tells a visitor before they type anything.
const (
	InviteModeOpen   = "open"
	InviteModeInvite = "invite"
	InviteModeClosed = "closed"
)

// InviteMode composes RegistrationEnabled and InvitesRequired into the one
// value the form and the sign-up page both read, so neither has to reproduce
// the rule that closed wins regardless of whether a code is also required.
func InviteMode(registrationEnabled, invitesRequired bool) string {
	if !registrationEnabled {
		return InviteModeClosed
	}
	if invitesRequired {
		return InviteModeInvite
	}
	return InviteModeOpen
}

// hexColorRE accepts exactly #rrggbb. Three-digit and named CSS colours are
// legal everywhere else, but a manifest generator that has to guess which of
// those an operator meant is a second source of truth for the same value —
// one form removes the guess.
var hexColorRE = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// ValidThemeMode reports whether value is one of the three schemes the
// interface's own picker offers.
func ValidThemeMode(value string) bool {
	return value == "auto" || value == "light" || value == "dark"
}

// accentNameRE is the shape of a preset's name. The list itself lives in the
// browser (theme/color-utils.ts), which ignores a name it does not know; the
// check here only keeps the value a word rather than something to inject.
var accentNameRE = regexp.MustCompile(`^[a-z]{1,24}$`)

// ValidThemeAccent reports whether value is empty (the built-in accent),
// "custom", or a preset's name.
func ValidThemeAccent(value string) bool {
	return value == "" || accentNameRE.MatchString(value)
}

// ValidHexColor reports whether value is a manifest-ready colour. An empty
// string is not valid on its own terms — callers that treat "no override" as
// acceptable check for it themselves, the way updateSettings does.
func ValidHexColor(value string) bool {
	return hexColorRE.MatchString(value)
}

// pwaIconRE mirrors web/src/lib/account.ts's safeAvatar: a data URI is the
// other reference the image policy (`img-src 'self' data: blob:') allows
// besides a path on this server, so the two checks have to agree or one of
// them is lying to an operator about what will actually render.
var pwaIconRE = regexp.MustCompile(`^data:image/(?:png|jpeg|webp|gif|avif|svg\+xml);base64,[A-Za-z0-9+/]+=*$`)

// ValidPWAIconURL reports whether value is empty (the built-in icon), a
// root-relative path, or an inline data URI. An absolute URL to another host
// is refused here rather than left for the browser to silently drop: the
// manifest's own Content-Security-Policy has no reason to trust an arbitrary
// origin with the icon a user is asked to install.
func ValidPWAIconURL(value string) bool {
	if value == "" {
		return true
	}
	// A browser reads a backslash as a slash and drops tabs and newlines, so
	// "/\host" and "/\t/host" arrive at the browser as "//host", the very
	// reference the "//" case refuses.
	if strings.HasPrefix(value, "/") && !strings.HasPrefix(value, "//") &&
		!strings.ContainsFunc(value, func(r rune) bool { return r == '\\' || unicode.IsControl(r) }) {
		return true
	}
	return pwaIconRE.MatchString(value)
}

// ValidOIDCURL reports whether value is an address an OpenID Connect sign-in
// may send a code, a client secret or an access token to: https, or plain http
// to localhost, 127.0.0.1 or [::1]. That is the rule adapter.NormalizeBaseURL
// applies to a provider's key. OIDC accepts an ID token without checking its
// signature because it arrived over TLS, so a plaintext endpoint is not only a
// leak of the secret: it is a sign-in an attacker on the path can write.
// Empty is not valid here; a caller that treats "not set" as acceptable checks
// for it first, as the callers of ValidHexColor do.
func ValidOIDCURL(value string) bool {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		return false
	}
	switch parsed.Scheme {
	case "https":
		return true
	case "http":
		switch strings.ToLower(parsed.Hostname()) {
		case "localhost", "127.0.0.1", "::1":
			return true
		}
	}
	return false
}

// DefaultHealthWindowMins is the look-back the probe sweep, the liveness
// readers and the admin policy view fall back to when the stored window cannot
// be read. The Defaults table stores the same value, so a fresh instance and a
// reader that falls back cannot end up looking at different windows.
const DefaultHealthWindowMins = 30

// Defaults are what a fresh instance behaves like, and what a deleted row
// falls back to. Nothing reads a setting without one.
var Defaults = map[string]string{
	SiteName:                   "Obsidian Arc",
	SiteDescription:            "",
	ProfileShowSignupUserAgent: "true",
	AvatarProvider:             "none",
	SiteAuthCardPosition:       AuthCardPositionCenter,
	ThemeMode:                  "auto",
	ThemeAccent:                "",
	ThemeCustomAccent:          "",
	ThemeBackgroundTint:        "",
	ThemeWallpaperDim:          "0",
	ThemeWallpaperBlur:         "0",
	// Seen through, a little, so a signed-in background an operator uploads
	// shows behind the panels and not only around them. Nothing is painted
	// until there is one, so an instance without it is unchanged.
	ThemeTranslucency:     "20",
	ThemePanelBlur:        "12",
	ThemeEnforce:          "false",
	ThemeAsciiField:       "true",
	AboutTitle:            "",
	AboutBody:             "",
	AboutShowSoftwareInfo: "true",
	// On by default: a fork that never looks at this screen should still learn
	// that it is behind. The request is at most twice a day, and only while a
	// super administrator has the backoffice open.
	UpdateCheck: "true",
	HomeNotice:  "",
	// Dismissible unless an operator says otherwise: a strip that cannot be
	// put away is the exception, and defaults should not be the exception.
	HomeNoticeDismissible: "true",
	HomeNoticeBody:        "",
	HomeNoticeTone:        HomeNoticeToneInfo,
	TermsTitle:            "",
	TermsBody:             "",
	TermsEnabled:          "false",
	TermsRequired:         "false",
	PrivacyTitle:          "",
	PrivacyBody:           "",
	PrivacyEnabled:        "false",
	PrivacyRequired:       "false",
	RegistrationEnabled:   "true",
	RegistrationGroup:     "",
	RequireEmail:          "false",
	// Inert without SMTP, whatever it says: see auth.VerificationRequired.
	VerifyEmail:  "false",
	EmailDomains: "",
	// Zero means unthrottled. An instance that has closed
	// registration needs neither, so neither is on by default.
	SignupsPerMinute: "0",
	SignupsPerHour:   "0",
	// Off until an operator sets it. A limit guessed on their behalf is a
	// limit that locks out a university or an office behind one address.
	SignupsPerIP:       "0",
	SignupsIPWindowMin: "60",
	// Off: an instance that has never configured an invite scheme should
	// register exactly as it always did, not suddenly demand a code nobody
	// has issued.
	InvitesRequired:       "false",
	InvitesUserEnabled:    "false",
	InvitesUserLimit:      "10",
	InvitesRewardCards:    "0",
	InvitesRewardCardDays: "30",
	InvitesRewardEvery:    "1",
	TurnstileSiteKey:      "",
	TurnstileSecretKey:    "",
	// Off, and off even once the keys are filled in: an operator pasting keys
	// is configuring, not yet switching on, and a challenge that appeared the
	// moment a key was saved would lock out the half-finished setup it was
	// saved during.
	TurnstileOnLogin:         "false",
	TurnstileOnSignup:        "false",
	TurnstileOnAPIKey:        "false",
	TurnstileOnRedeem:        "false",
	TurnstileOnFeedback:      "false",
	TurnstileOnImages:        "false",
	PoWOnImages:              "false",
	RegistrationCaptchaMode:  CaptchaModeTurnstile,
	PoWBaseMaxNumber:         "50000",
	PoWElevatedMaxNumber:     "500000",
	PoWThreshold:             "10",
	AuditRetentionDays:       "180",
	APIRequestContentEnabled: "false",
	FeedbackShowStaffName:    "true",
	// Off, and off even once the credentials are filled in, for the reason
	// the challenge switches above are: pasting a key is not the same as
	// opening the door.
	OAuthGitHubEnabled:         "false",
	OAuthGitHubID:              "",
	OAuthGitHubSecret:          "",
	OAuthGoogleEnabled:         "false",
	OAuthGoogleID:              "",
	OAuthGoogleSecret:          "",
	OAuthOIDCEnabled:           "false",
	OAuthOIDCClientID:          "",
	OAuthOIDCClientSecret:      "",
	OAuthOIDCIssuer:            "",
	OAuthOIDCDisplayName:       "",
	OAuthOIDCScopes:            "",
	OAuthOIDCAuthURL:           "",
	OAuthOIDCTokenURL:          "",
	OAuthOIDCUserInfoURL:       "",
	OAuthOIDCTrustEmail:        "false",
	OAuthThirdPartyOnlySignup:  "false",
	OAuthOIDCOnlySignup:        "false",
	OAuthOIDCRequireForAll:     "false",
	OAuthAllowSignup:           "true",
	OAuthAllowPassword:         "true",
	OAuthRequirePassword:       "false",
	OAuthRequireUsername:       "false",
	OAuthOIDCRequireCompletion: "false",
	OAuthLinkByEmail:           "true",
	SignupReview:               "false",
	SignupReviewOAuth:          "false",
	SignupReviewModel:          "",
	// Loose, normal or strict. Normal refuses what reads as generated and
	// allows what reads as chosen; the other two move the line, and strict
	// also refuses when the model cannot answer at all.
	SignupReviewMode: "normal",
	// What a refused person reads. Empty means the sentence built into the
	// client, which says only that the sign-up was not accepted — an operator
	// who wants to offer a way to appeal writes it here.
	SignupReviewRefusal:       "",
	SignupReviewRestrictHours: "24",
	SignupReviewPrompt:        "",
	// Optional: a policy that suddenly asked every account for a code would
	// lock out everybody who has never heard of an authenticator app, the
	// moment the software was upgraded.
	TwoFactorPolicy: TwoFactorOptional,
	// Empty means the site's own name, which is what an operator who never
	// opens this screen would have typed anyway.
	TwoFactorIssuer: "",
	// Off. Remembering a browser trades the second factor for a cookie, and
	// that is a trade an operator should make on purpose.
	TwoFactorRememberDays: "0",
	// Off: plugin management works without asking for a code unless an operator turns it on.
	TwoFactorPluginManage: "false",
	// Off: a code at the backoffice's door is a real cost to the people who
	// use it all day, and one an operator should choose to pay.
	TwoFactorBackofficeMode: BackofficeVerifyOff,
	// Long enough for one sitting's work, short enough that a tab left open
	// over lunch locks itself.
	TwoFactorBackofficeMinutes: "15",
	// Off: phones change address all day, and an operator should choose to
	// be asked again every time they do.
	TwoFactorBackofficeNetwork: "false",
	TwoFactorBackofficeBrowser: "false",
	// Off until an operator turns it on, whatever mail is configured: a
	// switch that mailed everyone the moment SMTP was set up would be a
	// surprise, not a feature anyone asked for.
	NewDeviceEmail: "false",
	// Zero leaves the mid-chat challenge off. Once enabled, the other two
	// defaults describe a short burst and a clearance long enough that a real
	// reader is not challenged again during the same conversation.
	ChatChallengeRequests:   "0",
	ChatChallengeWindowSecs: "60",
	ChatChallengeClearMins:  "30",
	AdminsBypassQuota:       "true",
	UsageDisplay:            UsageAbsolute,
	QuotaMaxConcurrent:      "4",
	CheckinEnabled:          "false",
	CheckinTimezone:         "Asia/Shanghai",
	CheckinConfig:           "",
	LandingMode:             LandingLogin,
	LandingIntro:            "",
	TrialEnabled:            "false",
	TrialTurns:              "3",
	TrialModel:              "",
	DefaultSystemPrompt:     "",
	ConversationMaxTurns:    "40",
	AllowArchive:            "true",
	WebSearch:               "false",
	WebSearchEndpoint:       "https://www.bing.com/search",
	WebSearchResults:        "5",
	// On: asking a model nobody has used costs one token and answers the
	// question the liveness column exists for. Off, a quiet model reads as
	// "no data" forever, which is the state this feature was built to end.
	HealthProbe:      "true",
	HealthWindowMins: strconv.Itoa(DefaultHealthWindowMins),
	// Off. Turning a model off on the system's own judgement is a decision an
	// operator has to make deliberately — the failure mode of guessing is an
	// instance that quietly stops offering the model everyone uses.
	HealthDisableAfter: "0",
	HealthRetainDays:   "14",
	HealthDisableBelow: "0",
	HealthShowUsers:    "false",
	// A model failing one turn in ten is worth warning about before somebody
	// types a long question into it. Off would be the safer default and a
	// worse one: nobody switches on a warning they have not been bitten by.
	HealthWarnBelow: "90",
	HealthResetAt:   "0",
	// Off until an operator says otherwise: it opens a second way to spend
	// the instance's provider credit, one that no longer goes through a
	// browser session.
	APIEnabled: "false",
	// On: a fresh upgrade already offers the model square, which is a
	// public catalogue rather than an instance secret. An operator closes
	// anonymous access or removes the square with the two switches above.
	PricingEnabled:  "true",
	PricingPublic:   "true",
	AttachmentMaxMB: "6",
	// Off, so an image reaches the provider and is then dropped. Turning it
	// on makes this server the durable home of every picture anyone sends,
	// which buys one thing: a model that can still see an image several
	// turns after it was sent.
	AttachmentRetain: "false",
	// On, which is what every instance did before there was a switch.
	ImageHistory: "true",
	// Zero and empty mean "no scheduled cleanup". The default policy already
	// drops an image as soon as its turn is sent, so a fresh instance has
	// nothing for these to do.
	AttachmentPurgeDays:  "0",
	AttachmentPurgeDaily: "",
	// An upload that was never sent. Short, because it is the one window in
	// which this server holds a picture it has no use for.
	AttachmentOrphanMins: "60",
	AttachmentPurgeLast:  "0",

	LeaderboardShowUsers:  "false",
	LeaderboardIdentity:   LeaderboardNickname,
	LeaderboardSize:       "20",
	LeaderboardShowModels: "true",

	SiteBrowserTitle: "",
	PWAName:          "",
	PWAShortName:     "",
	PWADescription:   "",
	// The interface's own default accent (web/src/theme/color-utils.ts:
	// ACCENTS.neutral), so a fresh instance's install prompt and splash
	// screen are already themed instead of showing the browser's white.
	PWAThemeColor:      "#18181b",
	PWABackgroundColor: "#18181b",
	PWAIconURL:         "",
}

// Definition is a setting that arrives with a plugin rather than with the
// core: its default, whether it is a credential, which backoffice grant owns
// it, and what counts as a valid value.
//
// Registered from the plugin's init, before any Service exists, so Defaults
// is complete by the time anything reads it and the maps below need no lock.
type Definition struct {
	Key     string
	Default string
	// The plugin that owns the key. While it is switched off the key is not
	// known to any server: not listed, not writable, not shown.
	Plugin string
	// Write-only: redacted out of every response, the way the provider keys
	// and the Turnstile secret are.
	Secret bool
	// The backoffice grant, comma-separated as the admin module reads it,
	// that may read and write this key. Empty falls back to the key's prefix,
	// the same rule the core settings follow.
	Permission string
	// Refuses a value before it is stored. Nil accepts anything under the
	// length cap every setting has.
	Validate func(string) error
}

var definitions = map[string]Definition{}

// Define adds a plugin's setting. A key that collides with a core one, or
// with another plugin's, panics: two owners of one key is the bug this
// registry exists to make impossible, and init is the moment to find out.
func Define(d Definition) {
	if d.Key == "" {
		panic("settings: Define with an empty key")
	}
	// The gate allows the empty owner, so an unowned setting would be core,
	// always known and always writable, which is what owning one is meant to
	// prevent.
	if d.Plugin == "" {
		panic("settings: " + d.Key + " has no owner")
	}
	if _, taken := Defaults[d.Key]; taken {
		panic("settings: " + d.Key + " is already defined")
	}
	definitions[d.Key] = d
	Defaults[d.Key] = d.Default
}

// DefinitionsOf lists what one plugin defined, whatever its state — the
// plugin manager's view, for the manifest and for purging.
func DefinitionsOf(plugin string) []Definition {
	var out []Definition
	for _, d := range definitions {
		if d.Plugin == plugin {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Lookup is key's plugin definition whatever the plugin's state: which grant
// owns a key, or whether it is a credential, does not change while it is
// switched off.
func Lookup(key string) (Definition, bool) {
	d, ok := definitions[key]
	return d, ok
}

// AllDefinitions is every plugin setting this build defines, whatever state
// its plugin is in.
func AllDefinitions() []Definition {
	out := make([]Definition, 0, len(definitions))
	for _, d := range definitions {
		out = append(out, d)
	}
	return out
}

// Defined reports the plugin definition for key, if an enabled plugin
// brought one.
func (s *Service) Defined(key string) (Definition, bool) {
	d, ok := s.definition(key)
	if !ok || !s.gate.Allows(d.Plugin) {
		return Definition{}, false
	}
	return d, true
}

// Definitions lists every enabled plugin's settings, in no particular order.
func (s *Service) Definitions() []Definition {
	out := make([]Definition, 0, len(definitions))
	for _, d := range s.AllDefinitions() {
		if s.gate.Allows(d.Plugin) {
			out = append(out, d)
		}
	}
	return out
}

// Known reports whether key is a setting this server reads — a core default
// or an enabled plugin's definition. A row left behind by a plugin that is
// not compiled in, or is switched off, is not known, and nothing should show
// it to anybody: it may be that plugin's credential, and the redaction that
// would have masked it is not running.
func (s *Service) Known(key string) bool {
	d, plugin := s.definition(key)
	if plugin {
		return s.gate.Allows(d.Plugin)
	}
	_, core := Defaults[key]
	return core
}

// SetPluginGate is how the server tells this service which plugins are on.
// Set once, before the first request.
func (s *Service) SetPluginGate(g plugingate.Gate) { s.gate = g }

type Service struct {
	box  *secret.Box
	db   *database.DB
	gate plugingate.Gate

	// What plugins installed while the server runs brought; see dynamic.go.
	dyn       dynamicSet
	listeners []func(keys []string)

	mu               sync.RWMutex
	values           map[string]string
	loginBackgrounds map[string]Background
	siteLogoAt       int64
	siteLogoMime     string

	// Orders each save's cache update with the database write it follows. Two
	// writers to one key can commit A then B and update the cache B then A,
	// which leaves the cache holding a value the database no longer has. This
	// is ordering for the cache, not a check-then-write invariant, so a mutex is
	// right here; it is never held while a listener runs, since listeners may
	// write settings themselves. A plugin install or removal commits outside it,
	// because its transaction runs the plugin's own migrations and must not hold
	// saves up, and nothing inside such a transaction may take writeMu (see
	// Lock). Remember and Forget therefore re-read the rows they changed under
	// writeMu: whichever order the two interleave in, the last cache update
	// reads what the database holds.
	writeMu sync.Mutex

	// Tests set this to pause a save between its database write and its cache
	// update, which is the window writeMu exists to close. Nil in production.
	afterWrite func(key string)
}

func New(db *database.DB) *Service {
	return &Service{db: db, values: map[string]string{}, loginBackgrounds: map[string]Background{}, siteLogoAt: 0}
}

// ProtectCredentials configures the instance key before the first database read.
func (s *Service) ProtectCredentials(key []byte) error {
	box, err := secret.New(key, "obsidian-arc/settings")
	s.box = box
	return err
}

// Load publishes a fresh snapshot after startup or a committed change on a peer.
func (s *Service) Load(ctx context.Context) error {
	s.writeMu.Lock()
	prior := s.values
	err := s.load(ctx)
	var changed []string
	if err == nil {
		for key, value := range prior {
			if next, ok := s.values[key]; !ok || next != value {
				changed = append(changed, key)
			}
		}
		for key := range s.values {
			if _, ok := prior[key]; !ok {
				changed = append(changed, key)
			}
		}
	}
	s.writeMu.Unlock()
	if len(changed) > 0 {
		s.changed(changed)
	}
	return err
}

func (s *Service) load(ctx context.Context) error {
	rows, err := s.db.Query(ctx, `SELECT key, value, sealed_value FROM settings`)
	if err != nil {
		return fmt.Errorf("settings: load: %w", err)
	}
	defer rows.Close()

	values := map[string]string{}
	for rows.Next() {
		var key, value, sealed string
		if err := rows.Scan(&key, &value, &sealed); err != nil {
			return fmt.Errorf("settings: scan: %w", err)
		}
		values[key] = s.openValue(key, value, sealed)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("settings: load: %w", err)
	}

	// A failed read here must stop the boot. Swallowing it leaves the login
	// backgrounds and the logo absent for the life of the process, with nothing
	// in the log to say why.
	bgRows, err := s.db.Query(ctx, `SELECT variant, mime, updated_at FROM login_backgrounds`)
	if err != nil {
		return fmt.Errorf("settings: load login backgrounds: %w", err)
	}
	defer bgRows.Close()
	bgs := map[string]Background{}
	for bgRows.Next() {
		var v, mime string
		var at int64
		if err := bgRows.Scan(&v, &mime, &at); err != nil {
			return fmt.Errorf("settings: scan login background: %w", err)
		}
		bgs[v] = Background{UpdatedAt: at, HTML: mime == HTMLBackgroundMime}
	}
	if err := bgRows.Err(); err != nil {
		return fmt.Errorf("settings: load login backgrounds: %w", err)
	}

	// No row is the normal state of a site without a logo, and leaves logoAt 0.
	var logoAt int64
	var logoMime string
	logoErr := s.db.QueryRow(ctx, `SELECT mime, updated_at FROM site_logo WHERE id = 'default'`).Scan(&logoMime, &logoAt)
	if logoErr != nil && !database.IsNotFound(logoErr) {
		return fmt.Errorf("settings: load site logo: %w", logoErr)
	}

	s.mu.Lock()
	s.values = values
	s.loginBackgrounds = bgs
	s.siteLogoAt = logoAt
	s.siteLogoMime = logoMime
	s.mu.Unlock()
	return nil
}

// Values reads a single configuration snapshot. A credential and the endpoint
// that receives it must come from the same committed settings update.
func (s *Service) Values(keys []string) map[string]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	values := make(map[string]string, len(keys))
	for _, key := range keys {
		value, ok := s.values[key]
		if !ok {
			value = s.defaultOf(key)
		}
		values[key] = value
	}
	return values
}

func (s *Service) Get(key string) string {
	s.mu.RLock()
	value, ok := s.values[key]
	s.mu.RUnlock()
	if ok {
		return value
	}
	return s.defaultOf(key)
}

func (s *Service) Bool(key string) bool {
	value, err := strconv.ParseBool(strings.TrimSpace(s.Get(key)))
	if err != nil {
		return false
	}
	return value
}

// UsageDisplay is how the instance words an allowance: the figures, what is
// left, or what has gone. A stored value the server would not accept falls back
// to the figures, so a bad row cannot leave every account looking at a blank.
func (s *Service) UsageDisplay() string {
	if display := s.Get(UsageDisplay); ValidUsageDisplay(display) {
		return display
	}
	return UsageAbsolute
}

func (s *Service) Int(key string, fallback int) int {
	value, err := strconv.Atoi(strings.TrimSpace(s.Get(key)))
	if err != nil {
		return fallback
	}
	return value
}

// BrowserTitle is the effective browser tab title: the operator's own text if
// they set one, the site's own name otherwise. Both the server's own
// index.html and the /api/site response ask here, so the fallback is decided
// once rather than repeated at every place that would otherwise have to know
// site.browser_title exists.
func (s *Service) BrowserTitle() string {
	if title := s.Get(SiteBrowserTitle); title != "" {
		return title
	}
	return s.Get(SiteName)
}

// AuthCardPosition returns the effective layout position of the sign-in card.
// Falls back to "center" when empty or unrecognised.
func (s *Service) AuthCardPosition() string {
	pos := s.Get(SiteAuthCardPosition)
	if ValidAuthCardPosition(pos) {
		return pos
	}
	return AuthCardPositionCenter
}

// All returns every known key with its effective value, so the admin screen
// can render settings that have never been written. Stored rows no key in
// this build claims are left out — see Known.
func (s *Service) All() map[string]string {
	out := make(map[string]string, len(Defaults))
	for key, value := range Defaults {
		if s.Known(key) {
			out[key] = value
		}
	}
	for _, d := range s.Definitions() {
		if _, compiledIn := Defaults[d.Key]; !compiledIn {
			out[d.Key] = d.Default
		}
	}
	s.mu.RLock()
	for key, value := range s.values {
		if s.Known(key) {
			out[key] = value
		}
	}
	s.mu.RUnlock()
	return out
}

func (s *Service) Set(ctx context.Context, key, value string) error {
	values := map[string]string{key: value}
	s.writeMu.Lock()
	err := s.db.Tx(ctx, func(tx *database.Tx) error { return s.WriteMany(ctx, tx, values) })
	if err == nil {
		if s.afterWrite != nil {
			s.afterWrite(key)
		}
		s.putLocked(values)
	}
	s.writeMu.Unlock()
	if err != nil {
		return err
	}
	s.changed([]string{key})
	return nil
}

func (s *Service) SetMany(ctx context.Context, values map[string]string) error {
	return s.setMany(ctx, values, nil)
}

// SetManyChecked is SetMany with a check that runs inside the write's
// transaction, under the instance lock. A check that depends on state the write
// commits over — whether the saver's own second step is still on, say — has to
// read that state there: a snapshot taken when the request began can predate a
// change another request committed in the meantime.
func (s *Service) SetManyChecked(ctx context.Context, values map[string]string, check func(q database.Queryer) error) error {
	return s.setMany(ctx, values, check)
}

// setMany holds writeMu for every save, plain ones too, so each cache update
// lands in the order of the write it follows. Only a check takes the instance
// row lock: a plain SetMany is not an instance-wide check-then-write, and
// taking the row for it would queue every settings save behind registrations
// and demotions at the database. It still waits for a checked save in progress
// in this process, because that one holds writeMu.
func (s *Service) setMany(ctx context.Context, values map[string]string, check func(q database.Queryer) error) error {
	s.writeMu.Lock()
	err := s.db.Tx(ctx, func(tx *database.Tx) error {
		if check != nil {
			if err := Lock(ctx, tx); err != nil {
				return err
			}
			if err := check(tx); err != nil {
				return err
			}
		}
		return s.WriteMany(ctx, tx, values)
	})
	var keys []string
	if err == nil {
		keys = s.putLocked(values)
	}
	s.writeMu.Unlock()
	if err != nil {
		return err
	}
	s.changed(keys)
	return nil
}

// WriteMany stores values through q without touching the cache, for a caller
// whose transaction writes other rows beside them — installing a plugin
// writes its first settings with its state. Remember them once it commits:
// a cache updated before then would serve values a rollback took away.
func (s *Service) WriteMany(ctx context.Context, q database.Queryer, values map[string]string, installing ...Definition) error {
	now := time.Now().UnixMilli()
	for key, value := range values {
		var sealed string
		if s.box != nil && value != "" && s.isSecret(key, installing) {
			var err error
			sealed, err = s.box.SealText(key, value)
			if err != nil {
				return err
			}
			value = ""
		}
		if _, err := q.Exec(ctx,
			`INSERT INTO settings (key, value, updated_at, sealed_value) VALUES (?, ?, ?, ?)
			 ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at, sealed_value = excluded.sealed_value`,
			key, value, now, sealed); err != nil {
			return fmt.Errorf("settings: set %s: %w", key, err)
		}
	}
	if len(values) > 0 {
		return database.AdvanceRevision(ctx, q, "settings")
	}
	return nil
}

// DeleteMany removes keys' rows through q, which puts each back to its
// default. Forget them once the transaction commits.
func (s *Service) DeleteMany(ctx context.Context, q database.Queryer, keys []string) error {
	for _, key := range keys {
		if _, err := q.Exec(ctx, `DELETE FROM settings WHERE key = ?`, key); err != nil {
			return fmt.Errorf("settings: delete %s: %w", key, err)
		}
	}
	if len(keys) > 0 {
		return database.AdvanceRevision(ctx, q, "settings")
	}
	return nil
}

// Remember brings the cache up to date with values a transaction has just
// committed. The cache takes each key's stored row, not the value the caller
// wrote: a plugin install commits outside writeMu, so an administrator's save
// can commit after it and update the cache first, and writing the install's
// value back would leave the cache on the older one.
func (s *Service) Remember(values map[string]string) {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	s.resync(keys, values)
}

// putLocked puts values into the cache and returns their keys. The caller holds
// writeMu, so the cache lands in the same order as the writes it follows.
func (s *Service) putLocked(values map[string]string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(values))
	for key, value := range values {
		s.values[key] = value
		keys = append(keys, key)
	}
	return keys
}

// Forget brings the cache up to date with keys a transaction has just deleted.
// A key that has a row again was written after the deletion, by a save whose
// cache update is already in place, so the cache keeps that row's value.
func (s *Service) Forget(keys []string) {
	s.resync(keys, nil)
}

// resync sets each of keys in the cache to the value the database holds for
// it. A key with no row takes fallback's value if there is one and is dropped
// otherwise. Holding writeMu for the read is what makes the result the newest
// state: every save takes writeMu across its write and its cache update, so
// none is half done while the rows are read.
func (s *Service) resync(keys []string, fallback map[string]string) {
	s.writeMu.Lock()
	stored, err := s.storedLocked(keys)
	if err != nil {
		// The write this follows has already committed and there is no caller
		// to return an error to, so every key falls back as if it had no row.
		// Remember's fallback is the value a plugin install wrote, which an
		// administrator's later save may have superseded, so the cache can show
		// the older value until the next write or a restart. The log is the only
		// trace of that; nothing else reports a failed re-read.
		slog.Error("settings: could not re-read rows a committed write changed; falling back as if they were absent",
			"keys", keys, "error", err)
		stored = nil
	}
	s.mu.Lock()
	for _, key := range keys {
		if value, ok := stored[key]; ok {
			s.values[key] = value
		} else if value, ok := fallback[key]; ok {
			s.values[key] = value
		} else {
			delete(s.values, key)
		}
	}
	s.mu.Unlock()
	s.writeMu.Unlock()
	s.changed(keys)
}

// storedLocked reads the rows of keys that exist, leaving out the rest. The
// caller holds writeMu. A Service without a database, which the tests build
// for the cache alone, has no rows to read.
func (s *Service) storedLocked(keys []string) (map[string]string, error) {
	if s.db == nil {
		return nil, nil
	}
	// The commit has already happened, so a cancelled request must not leave
	// the cache behind the database. There is no deadline either: a read that
	// gave up would take the same fallback as a missing row, and the cache
	// would then disagree with rows that exist. A slow database therefore
	// holds writeMu until it answers, which is the price of that certainty.
	ctx := context.Background()
	out := make(map[string]string, len(keys))
	for _, key := range keys {
		var value, sealed string
		err := s.db.QueryRow(ctx, `SELECT value, sealed_value FROM settings WHERE key = ?`, key).Scan(&value, &sealed)
		if database.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("settings: read %s: %w", key, err)
		}
		out[key] = s.openValue(key, value, sealed)
	}
	return out, nil
}

// Stored reports whether any of keys has a row of its own, as opposed to
// reading its default.
func (s *Service) Stored(keys []string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, key := range keys {
		if _, ok := s.values[key]; ok {
			return true
		}
	}
	return false
}
