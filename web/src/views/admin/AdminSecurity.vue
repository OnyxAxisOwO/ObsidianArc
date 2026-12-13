<script setup lang="ts">
// Everything between the front door and an account.
//
// Split out of the settings screen because these are one subject and it was
// not: whether registration is open, what a new account must supply, how fast
// addresses may open them, whether a browser has to prove itself, whether a
// model is asked to look at the result, how people sign in from elsewhere and
// with a second step, and the log of what all of that decided. An operator
// dealing with a wave of junk accounts opens one page, not seven sections of
// another.
//
// The settings form and its one Save stay here, because a save sends only the
// keys that changed across every card at once. The cards that commit through
// their own endpoints — mail, address screening, applications, the log — are
// components of their own beside this file.

import { computed, nextTick, onMounted, ref } from 'vue';
import { useRoute } from 'vue-router';
import { adminApi, type AdminModel, type Group, type TwoFactorAdoption } from '@/admin/api';
import { fetchSite, type SiteInfo } from '@/api/auth';
import { ApiError } from '@/api/client';
import OaIconButton from '@/components/OaIconButton.vue';
import OaOverlay from '@/components/OaOverlay.vue';
import OaBadge from '@/components/OaBadge.vue';
import OaBadgeRow from '@/components/OaBadgeRow.vue';
import AdminControlCard from './AdminControlCard.vue';
import AdminWorkbench from './AdminWorkbench.vue';
import type { WorkbenchGroup } from './workbench';
import { SETTING_MAX_BYTES, overlongSetting, useSettingsDraft } from './settingsDraft';
import { IconUsers, IconLock, IconSpark, IconFile, IconSliders, IconKey, IconGithub, IconGoogle, IconShield, IconClose } from '@/icons';
import OaNumberField from '@/components/OaNumberField.vue';
import OaSelectField from '@/components/OaSelectField.vue';
import OaSwitchField from '@/components/OaSwitchField.vue';
import OaTextArea from '@/components/OaTextArea.vue';
import OaTextField from '@/components/OaTextField.vue';
import { t } from '@/composables/useI18n';
import { BACKOFFICE_PANEL_PARAM } from '@/composables/usePanelExit';
import { settingsRefusalText } from '@/lib/refusal';
import { currentUser, isSuperAdmin, site } from '@/stores/session';
import { maskUser } from '@/admin/safeMode';
import AdminFailure from './AdminFailure.vue';
import { minutesLabel, failureText } from './shared';
import PluginSettingsCard from './PluginSettingsCard.vue';
import { usePluginSettings } from './pluginSettings';
import OaAccountFields from '@/components/OaAccountFields.vue';
import { allFields, fieldValues } from '@/lib/account-fields';
import { plugins } from '@/plugins/registry';
import { useAdminView } from './adminView';
import SecurityApplicationsCard from './SecurityApplicationsCard.vue';
import SecurityLogCard from './SecurityLogCard.vue';
import SecurityMailCard from './SecurityMailCard.vue';
import SecurityUserCheckCard from './SecurityUserCheckCard.vue';
import { formatEventReason, reviewDecision } from './security-text';
import { FEEDBACK_FLASH_MS } from '@/lib/flash';

const view = useAdminView();
view.setTitle(() => t('navSecurity'), () => t('securitySubtitle'));

// The settings screen's security tab, drawn beside this page rather than in the
// chat: the page's own address, with the panel named in it (usePanelExit).
const route = useRoute();
const securityPanel = computed(() => ({
  path: route.path,
  query: { ...route.query, [BACKOFFICE_PANEL_PARAM]: 'settings/security' },
  hash: route.hash,
}));

const error = ref('');
const loaded = ref(false);
// The keys the server showed this account. Where an issuer sends people and
// what it is trusted to vouch for are a super administrator's alone, and the
// server leaves them out for anybody else; sending their empty fields back
// would have the whole save refused.
const shownKeys = ref<Set<string>>(new Set());
const defaultReviewPrompt = ref('');
// Whether mail can be sent, which decides if the switches that need it are
// live. The settings answer says so first; a save on the mail card updates it.
const mailConfigured = ref(false);
const groups = ref<Pick<Group, 'id' | 'name'>[]>([]);
const models = ref<Pick<AdminModel, 'id' | 'display_name' | 'model_id' | 'enabled' | 'provider_name'>[]>([]);
const flash = ref('');
const saveLabel = ref('');
const busy = ref(false);

const legal = ref([
  { id: 'terms', title: '', body: '', enabled: false, required: false },
  { id: 'privacy', title: '', body: '', enabled: false, required: false },
]);

const form = ref({
  registration: false,
  defaultGroup: '',
  requireEmail: false,
  verifyEmail: false,
  emailDomains: '',
  perMinute: 0 as number | null,
  perHour: 0 as number | null,
  perIP: 0 as number | null,
  ipWindow: 60 as number | null,
  turnstileSiteKey: '',
  turnstileSecret: '',
  turnstileSecretHint: '',
  turnstileOnLogin: false,
  turnstileOnAPIKey: false,
  turnstileOnRedeem: false,
  turnstileOnFeedback: false,
  turnstileOnImages: false,
  powOnImages: false,
  // 'off' | 'turnstile' | 'pow' | 'both', or a mode a plugin added.
  captchaMode: 'turnstile' as string,
  powBaseMaxNumber: 50000 as number | null,
  powElevatedMaxNumber: 500000 as number | null,
  powThreshold: 10 as number | null,
  chatChallengeRequests: 0 as number | null,
  chatChallengeWindowSecs: 60 as number | null,
  chatChallengeClearMins: 30 as number | null,
  reviewEnabled: false,
  reviewOAuth: false,
  reviewModel: '',
  reviewMode: 'normal',
  reviewRestrictHours: 24 as number | null,
  reviewPrompt: '',
  reviewRefusal: '',
  githubEnabled: false,
  githubClientID: '',
  githubSecret: '',
  githubSecretHint: '',
  googleEnabled: false,
  googleClientID: '',
  googleSecret: '',
  googleSecretHint: '',
  oidcEnabled: false,
  oidcDisplayName: '',
  oidcIssuer: '',
  oidcClientID: '',
  oidcSecret: '',
  oidcSecretHint: '',
  oidcScopes: '',
  oidcAuthURL: '',
  oidcTokenURL: '',
  oidcUserInfoURL: '',
  oidcTrustEmail: false,
  thirdPartyOnlySignup: false,
  oidcRequireForAll: false,
  oauthOIDCRequireCompletion: false,
  oauthAllowPassword: true,
  oauthRequirePassword: false,
  oauthRequireUsername: false,
  oauthAllowSignup: true,
  oauthLinkByEmail: true,
  twoFactorPolicy: 'optional',
  twoFactorIssuer: '',
  twoFactorRememberDays: 0 as number | null,
  backofficeMode: 'off',
  backofficeMinutes: 15 as number | null,
  backofficeNetwork: false,
  backofficeBrowser: false,
  newDeviceEmail: false,
  twoFactorPluginManage: false,
});

// --- two-step verification ------------------------------------------------------
//
// The policy is a field like the others and saves with them. The adoption
// figures beside it are read-only, and are what an operator looks at before
// making the policy stricter: how many people it would stop at the door.

const adoption = ref<TwoFactorAdoption | null>(null);

async function loadAdoption(): Promise<void> {
  try {
    const result = await adminApi.twoFactorAdoption();
    // An older server answers with less; the list is what the card iterates.
    adoption.value = { ...result, admins_without: result.admins_without ?? [] };
  } catch {
    // The figures are context for the policy, not the policy; a failure here
    // should not take the settings form down with it.
  }
}

/** Anything above optional is refused for an operator without a second
 *  step of their own, so the form says so before they try. */
const selfWithout = computed(() => !(currentUser.value?.two_factor_at ?? 0));

const policyHint = computed(() => {
  switch (form.value.twoFactorPolicy) {
    case 'backoffice': return t('twoFactorPolicyBackofficeHint');
    case 'admins': return t('twoFactorPolicyAdminsHint');
    case 'everyone': return t('twoFactorPolicyEveryoneHint');
    default: return t('twoFactorPolicyOptionalHint');
  }
});

/** What the chosen mode does, and what the minutes mean in it — the same
 *  number is an idle limit in two modes and a period in the third. */
const backofficeHint = computed(() => {
  switch (form.value.backofficeMode) {
    case 'visit': return t('backofficeVerifyVisitHint');
    case 'idle': return t('backofficeVerifyIdleHint');
    case 'interval': return t('backofficeVerifyIntervalHint');
    default: return t('backofficeVerifyOffHint');
  }
});
/** The minutes restated as hours or days, where they come out even — 1440
 *  is easier to trust as "1 day" — and nothing where they would only repeat. */
const backofficeMinutesHint = computed(() => {
  const minutes = form.value.backofficeMinutes ?? 15;
  const label = minutesLabel(minutes);
  return label === t('durationMinutes', { count: minutes }) ? undefined : t('backofficeMinutesEquals', { duration: label });
});
const backofficeMinutesLabel = computed(() => {
  switch (form.value.backofficeMode) {
    case 'idle': return t('backofficeMinutesIdle');
    case 'interval': return t('backofficeMinutesInterval');
    default: return t('backofficeMinutesVisit');
  }
});

function share(part: number, whole: number): string {
  return whole > 0 ? `${Math.round((part / whole) * 100)}%` : '—';
}

// Where the server says this instance lives, handed up by the applications
// card that reads it; the sign-in providers' callback hints are built from it.
const issuer = ref('');
const exampleIssuer = 'https://auth.example.com';

/**
 * What to paste into the provider's own console.
 *
 * Built from the server's own idea of this instance's address, not from the
 * address bar. The two can differ — a proxy chain that loses the original
 * scheme leaves the server believing it is http where the browser knows it is
 * https — and when they differ it is the server's value that the provider is
 * shown at the exchange. A callback that differs from the registered one by a
 * scheme is refused with an error that names neither, so the screen has to
 * show the one that will actually be sent.
 *
 * The address bar is the fallback for the moment before the applications
 * list has answered.
 */
function callbackURL(provider: string): string {
  return `${issuer.value || window.location.origin}/api/auth/oauth/callback/${provider}`;
}

// Trying the reviewer on an account that is not being created.
const trial = ref({
  username: '', email: '', fields: {} as Record<string, string>, fromThisAddress: 0, answer: '', running: false,
});
// Every field a plugin added, so a trial can be the whole of what a sign-up
// form would have sent.
const trialFields = computed(() => allFields(site.value ?? ({ fields: {} } as unknown as SiteInfo)));

const enabledModels = computed(() => models.value.filter((entry) => entry.enabled));

// The selects' choices, computed so a render does not hand each select a new
// array, and so the labels follow a change of language.
const defaultGroupChoices = computed(() => [
  { value: '', label: t('theDefaultGroup') },
  ...groups.value.map((group) => ({ value: group.id, label: group.name })),
]);
const reviewModelChoices = computed(() => [
  { value: '', label: t('signupReviewNoModel') },
  ...enabledModels.value.map((entry) => ({ value: entry.id, label: entry.display_name })),
]);
const reviewModeChoices = computed(() => [
  { value: 'loose', label: t('reviewModeLoose') },
  { value: 'normal', label: t('reviewModeNormal') },
  { value: 'strict', label: t('reviewModeStrict') },
]);
const twoFactorPolicyChoices = computed(() => [
  { value: 'optional', label: t('twoFactorPolicyOptional') },
  { value: 'backoffice', label: t('twoFactorPolicyBackoffice') },
  { value: 'admins', label: t('twoFactorPolicyAdmins') },
  { value: 'everyone', label: t('twoFactorPolicyEveryone') },
]);
const backofficeModeChoices = computed(() => [
  { value: 'off', label: t('backofficeVerifyOff') },
  { value: 'visit', label: t('backofficeVerifyVisit') },
  { value: 'idle', label: t('backofficeVerifyIdle') },
  { value: 'interval', label: t('backofficeVerifyInterval') },
]);
const reviewPromptIsDefault = computed(() =>
  form.value.reviewPrompt.trim() === defaultReviewPrompt.value.trim());

function restoreReviewPrompt(): void {
  form.value.reviewPrompt = defaultReviewPrompt.value;
}

// A plugin's cards on this page, loaded and saved with the page's own keys.
const pluginSettings = usePluginSettings('security');

/**
 * Only this page's keys. A save sends the ones that changed (see
 * useSettingsDraft), so a field this page only displays is never written back
 * and two screens cannot revert each other's edits to it.
 */
function collect(): Record<string, string> {
  return {
    ...Object.fromEntries(legal.value.flatMap((document) => [
      [`legal.${document.id}_title`, document.title],
      [`legal.${document.id}_body`, document.body],
      [`legal.${document.id}_enabled`, String(document.enabled)],
      [`legal.${document.id}_required`, String(document.required)],
    ])),
    'registration.enabled': String(form.value.registration),
    'registration.default_group': form.value.defaultGroup,
    'registration.require_email': String(form.value.requireEmail),
    'registration.verify_email': String(form.value.verifyEmail),
    'registration.email_domains': form.value.emailDomains.trim(),
    'registration.per_minute': String(form.value.perMinute ?? 0),
    'registration.per_hour': String(form.value.perHour ?? 0),
    'registration.per_ip': String(form.value.perIP ?? 0),
    'registration.per_ip_window_minutes': String(form.value.ipWindow ?? 60),
    'turnstile.site_key': form.value.turnstileSiteKey.trim(),
    // Empty keeps what is stored: the field was never shown the secret, so
    // sending its emptiness back would erase it.
    'turnstile.secret_key': form.value.turnstileSecret.trim(),
    'turnstile.on_login': String(form.value.turnstileOnLogin),
    'turnstile.on_signup': String(form.value.captchaMode === 'turnstile' || form.value.captchaMode === 'both'),
    'turnstile.on_api_key': String(form.value.turnstileOnAPIKey),
    'turnstile.on_redeem': String(form.value.turnstileOnRedeem),
    'turnstile.on_feedback': String(form.value.turnstileOnFeedback),
    'turnstile.on_images': String(form.value.turnstileOnImages),
    'security.pow_on_images': String(form.value.powOnImages),
    'registration.captcha_mode': form.value.captchaMode,
    'security.pow_base_max_number': String(form.value.powBaseMaxNumber ?? 50000),
    'security.pow_elevated_max_number': String(form.value.powElevatedMaxNumber ?? 500000),
    'security.pow_threshold': String(form.value.powThreshold ?? 10),
    'security.chat_challenge_requests': String(form.value.chatChallengeRequests ?? 0),
    'security.chat_challenge_window_seconds': String(form.value.chatChallengeWindowSecs ?? 60),
    'security.chat_challenge_clear_minutes': String(form.value.chatChallengeClearMins ?? 30),
    'security.signup_review': String(form.value.reviewEnabled),
    'security.signup_review_oauth': String(form.value.reviewOAuth),
    'security.signup_review_model': form.value.reviewModel,
    'security.signup_review_mode': form.value.reviewMode,
    'security.signup_review_restrict_hours': String(form.value.reviewRestrictHours ?? 24),
    'security.signup_review_refusal': form.value.reviewRefusal.trim(),
    'security.signup_review_prompt': (defaultReviewPrompt.value && form.value.reviewPrompt.trim() === defaultReviewPrompt.value.trim())
      ? ''
      : form.value.reviewPrompt.trim(),
    'oauth.github_enabled': String(form.value.githubEnabled),
    ...(isSuperAdmin.value ? {
      'oauth.github_client_id': form.value.githubClientID.trim(),
      'oauth.github_client_secret': form.value.githubSecret.trim(),
    } : {}),
    'oauth.google_enabled': String(form.value.googleEnabled),
    ...(isSuperAdmin.value ? {
      'oauth.google_client_id': form.value.googleClientID.trim(),
      'oauth.google_client_secret': form.value.googleSecret.trim(),
    } : {}),
    'oauth.oidc_enabled': String(form.value.oidcEnabled),
    'oauth.oidc_display_name': form.value.oidcDisplayName.trim(),
    ...(isSuperAdmin.value ? {
      'oauth.oidc_issuer': form.value.oidcIssuer.trim(),
      'oauth.oidc_client_id': form.value.oidcClientID.trim(),
      'oauth.oidc_client_secret': form.value.oidcSecret.trim(),
    } : {}),
    'oauth.oidc_scopes': form.value.oidcScopes.trim(),
    'oauth.oidc_auth_url': form.value.oidcAuthURL.trim(),
    'oauth.oidc_token_url': form.value.oidcTokenURL.trim(),
    'oauth.oidc_userinfo_url': form.value.oidcUserInfoURL.trim(),
    'oauth.oidc_trust_email': String(form.value.oidcTrustEmail),
    // Both names of one switch: the server lets either one restrict sign-up,
    // so writing only the newer would leave an older true one holding the
    // restriction on after the operator turned it off.
    'oauth.third_party_only_signup': String(form.value.thirdPartyOnlySignup),
    'oauth.oidc_only_signup': String(form.value.thirdPartyOnlySignup),
    'oauth.oidc_require_for_all': String(form.value.oidcRequireForAll),
    'oauth.oidc_require_completion': String(form.value.oauthOIDCRequireCompletion),
    'oauth.allow_password': String(form.value.oauthAllowPassword),
    'oauth.require_password': String(form.value.oauthRequirePassword),
    'oauth.require_username': String(form.value.oauthRequireUsername),
    'oauth.allow_signup': String(form.value.oauthAllowSignup),
    'oauth.link_by_email': String(form.value.oauthLinkByEmail),
    'security.two_factor_policy': form.value.twoFactorPolicy,
    'security.two_factor_issuer': form.value.twoFactorIssuer.trim(),
    'security.two_factor_remember_days': String(form.value.twoFactorRememberDays ?? 0),
    'security.two_factor_backoffice_mode': form.value.backofficeMode,
    'security.two_factor_backoffice_minutes': String(form.value.backofficeMinutes ?? 15),
    'security.two_factor_backoffice_network': String(form.value.backofficeNetwork),
    'security.two_factor_backoffice_browser': String(form.value.backofficeBrowser),
    'security.new_device_email': String(form.value.newDeviceEmail),
    'security.two_factor_plugin_manage': String(form.value.twoFactorPluginManage),
    ...pluginSettings.collect(),
  };
}

const { dirty, changes, accept } = useSettingsDraft(collect);

const initialReviewPrompt = ref('');
const showTwoFactorModal = ref(false);
const twoFactorCode = ref('');
const twoFactorBusy = ref(false);
const twoFactorError = ref('');
const twoFactorField = ref<HTMLInputElement | null>(null);

function cancelTwoFactor(): void {
  showTwoFactorModal.value = false;
  twoFactorCode.value = '';
  twoFactorError.value = '';
}

function onTwoFactorInput(event: Event): void {
  twoFactorCode.value = (event.target as HTMLInputElement).value;
  if (/^\s*\d{3}\s?\d{3}\s*$/.test(twoFactorCode.value)) void submitTwoFactor();
}

async function submitTwoFactor(): Promise<void> {
  const code = twoFactorCode.value.trim();
  if (twoFactorBusy.value || !code) return;
  twoFactorBusy.value = true;
  twoFactorError.value = '';
  try {
    await performSave(code);
    showTwoFactorModal.value = false;
    twoFactorCode.value = '';
  } catch (failure) {
    twoFactorError.value = failure instanceof ApiError ? settingsRefusalText(failure) : failureText(failure);
    twoFactorCode.value = '';
    await nextTick();
    twoFactorField.value?.focus();
  } finally {
    twoFactorBusy.value = false;
  }
}

async function save(): Promise<void> {
  if (!loaded.value || error.value || busy.value) return;
  const values = collect();
  if (Object.keys(changes(values)).length === 0) return;
  // Refused here, before the code prompt opens: the server would refuse the
  // save after the operator had typed a code for it.
  if (overlongSetting(changes(values))) {
    flash.value = t('settingTooLong');
    return;
  }
  const promptChanged = values['security.signup_review_prompt'] !== initialReviewPrompt.value;
  if (promptChanged) {
    if (selfWithout.value) {
      flash.value = t('signupReviewPromptNeeds2FA');
      return;
    }
    showTwoFactorModal.value = true;
    twoFactorCode.value = '';
    twoFactorError.value = '';
    await nextTick();
    twoFactorField.value?.focus();
    return;
  }
  try {
    await performSave();
  } catch {
    // Handled in performSave
  }
}

async function performSave(codeParam?: string): Promise<void> {
  const values = collect();
  // Only the keys this page changed. Two administrators, or two tabs, can edit
  // the same settings: a whole-page save would revert the other's sign-up,
  // captcha or two-step changes with values loaded before they were made.
  const changed = changes(values);
  const payload: Record<string, string> = Object.fromEntries(
    Object.entries(changed).filter(([key]) => shownKeys.value.has(key)),
  );
  if (codeParam) {
    payload['two_factor_code'] = codeParam;
  }
  busy.value = true;
  saveLabel.value = t('saving');
  flash.value = '';
  try {
    await adminApi.saveSettings(payload);
    accept(changed);
    initialReviewPrompt.value = values['security.signup_review_prompt'] ?? '';
    try {
      site.value = await fetchSite();
    } catch {
      // The setting is already saved. A failed public-settings refresh should
      // not report that write as failed; the next page load will fetch it.
    }
    saveLabel.value = t('saved');
    window.setTimeout(() => { saveLabel.value = ''; }, FEEDBACK_FLASH_MS);
    void loadAdoption();
  } catch (failure) {
    if (failure instanceof ApiError && failure.code === 'two_factor_code_required') {
      // Cancelling the prompt does not save, so the label must not keep saying so.
      saveLabel.value = '';
      showTwoFactorModal.value = true;
      twoFactorCode.value = '';
      twoFactorError.value = '';
      await nextTick();
      twoFactorField.value?.focus();
      return;
    }
    if (failure instanceof ApiError && failure.code === 'two_factor_self') {
      flash.value = t('twoFactorPolicySelfRefused');
    } else if (failure instanceof ApiError && failure.code === 'two_factor_required') {
      flash.value = t('signupReviewPromptNeeds2FA');
    } else {
      flash.value = failure instanceof ApiError ? settingsRefusalText(failure) : failureText(failure);
    }
    saveLabel.value = '';
    throw failure;
  } finally {
    busy.value = false;
  }
}

/**
 * It exists because "the review is not working" and "the review is working
 * and being generous" look identical from outside: both are a registration
 * that went through. Type the account that got past it and read what the
 * model actually said — including that it could not be reached, which is the
 * state in which everything is allowed.
 */
function runTrial(): void {
  trial.value.running = true;
  trial.value.answer = t('reviewTrying');
  void adminApi.tryReview({
    username: trial.value.username.trim(),
    email: trial.value.email.trim(),
    fields: fieldValues(trial.value.fields, trialFields.value),
    from_this_address: trial.value.fromThisAddress || 0,
    // What a browser would have sent, so the answer is about the details and
    // not about a missing user agent.
    user_agent: navigator.userAgent,
  })
    .then((result) => {
      const reason = formatEventReason(result.reason);
      trial.value.answer = !result.ran
        ? t('reviewTryBroken', { decision: reviewDecision(result.decision), reason })
        : t(result.decision === 'allow'
          ? 'reviewTryAllowed'
          : result.decision === 'restrict' ? 'reviewTryRestricted' : 'reviewTryRefused',
        { reason });
    })
    .catch((failure: unknown) => {
      trial.value.answer = failureText(failure);
    })
    .finally(() => { trial.value.running = false; });
}

async function load(): Promise<void> {
  // Same as AdminSettings: only a retry after a failed load lacks a baseline,
  // and Save must stay off until one is back, or every field would read as
  // edited against an empty baseline.
  if (error.value) loaded.value = false;
  error.value = '';
  try {
    // The models come along because one of these settings is which model
    // reviews a sign-up, and a select needs its options. The groups arrive
    // with the settings already. Nothing else is waited for: the adoption
    // figures, the mail and screening cards, the applications and the log each
    // draw their own loading state, and a slow one of them must not hold the
    // form back.
    void loadAdoption();
    const [data, modelsResult] = await Promise.all([adminApi.settings(), adminApi.modelOptions()]);
    const values = data.settings;
    shownKeys.value = new Set(Object.keys(values));
    defaultReviewPrompt.value = data.signup_review_prompt_default ?? '';
    mailConfigured.value = data.mail_configured ?? false;
    groups.value = data.groups ?? [];
    models.value = modelsResult.models;


    for (const document of legal.value) {
      document.title = values[`legal.${document.id}_title`] ?? '';
      document.body = values[`legal.${document.id}_body`] ?? '';
      document.enabled = values[`legal.${document.id}_enabled`] === 'true';
      document.required = values[`legal.${document.id}_required`] === 'true';
    }
    form.value = {
      registration: values['registration.enabled'] === 'true',
      defaultGroup: values['registration.default_group'] ?? '',
      requireEmail: values['registration.require_email'] === 'true',
      verifyEmail: values['registration.verify_email'] === 'true',
      emailDomains: values['registration.email_domains'] ?? '',
      perMinute: Number(values['registration.per_minute'] ?? 0),
      perHour: Number(values['registration.per_hour'] ?? 0),
      perIP: Number(values['registration.per_ip'] ?? 0),
      ipWindow: Number(values['registration.per_ip_window_minutes'] ?? 60),
      turnstileSiteKey: values['turnstile.site_key'] ?? '',
      turnstileSecret: '',
      turnstileSecretHint: values['turnstile.secret_key'] ?? '',
      turnstileOnLogin: values['turnstile.on_login'] === 'true',
      turnstileOnAPIKey: values['turnstile.on_api_key'] === 'true',
      turnstileOnRedeem: values['turnstile.on_redeem'] === 'true',
      turnstileOnFeedback: values['turnstile.on_feedback'] === 'true',
      turnstileOnImages: values['turnstile.on_images'] === 'true',
      powOnImages: values['security.pow_on_images'] === 'true',
      // An empty mode is no mode the server knows, and the server falls back to
      // Turnstile for it (settings.RegistrationCaptchaMode) whatever the switch
      // says, so the select shows what sign-up actually asks for.
      captchaMode: values['registration.captcha_mode'] || 'turnstile',
      powBaseMaxNumber: Number(values['security.pow_base_max_number'] || 50000),
      powElevatedMaxNumber: Number(values['security.pow_elevated_max_number'] || 500000),
      powThreshold: Number(values['security.pow_threshold'] || 10),
      chatChallengeRequests: Number(values['security.chat_challenge_requests'] ?? 0),
      chatChallengeWindowSecs: Number(values['security.chat_challenge_window_seconds'] ?? 60),
      chatChallengeClearMins: Number(values['security.chat_challenge_clear_minutes'] ?? 30),
      reviewEnabled: values['security.signup_review'] === 'true',
      reviewOAuth: values['security.signup_review_oauth'] === 'true',
      reviewModel: values['security.signup_review_model'] ?? '',
      reviewMode: values['security.signup_review_mode'] ?? 'normal',
      reviewRestrictHours: Number(values['security.signup_review_restrict_hours'] ?? 24),
      reviewRefusal: values['security.signup_review_refusal'] ?? '',
      reviewPrompt: values['security.signup_review_prompt'] ?? '',
      githubEnabled: values['oauth.github_enabled'] === 'true',
      githubClientID: values['oauth.github_client_id'] ?? '',
      githubSecret: '',
      githubSecretHint: values['oauth.github_client_secret'] ?? '',
      googleEnabled: values['oauth.google_enabled'] === 'true',
      googleClientID: values['oauth.google_client_id'] ?? '',
      googleSecret: '',
      googleSecretHint: values['oauth.google_client_secret'] ?? '',
      oidcEnabled: values['oauth.oidc_enabled'] === 'true',
      oidcDisplayName: values['oauth.oidc_display_name'] ?? '',
      oidcIssuer: values['oauth.oidc_issuer'] ?? '',
      oidcClientID: values['oauth.oidc_client_id'] ?? '',
      oidcSecret: '',
      oidcSecretHint: values['oauth.oidc_client_secret'] ?? '',
      oidcScopes: values['oauth.oidc_scopes'] ?? '',
      oidcAuthURL: values['oauth.oidc_auth_url'] ?? '',
      oidcTokenURL: values['oauth.oidc_token_url'] ?? '',
      oidcUserInfoURL: values['oauth.oidc_userinfo_url'] ?? '',
      oidcTrustEmail: values['oauth.oidc_trust_email'] === 'true',
      thirdPartyOnlySignup: values['oauth.third_party_only_signup'] === 'true' || values['oauth.oidc_only_signup'] === 'true',
      oidcRequireForAll: values['oauth.oidc_require_for_all'] === 'true',
      oauthOIDCRequireCompletion: values['oauth.oidc_require_completion'] === 'true',
      oauthAllowPassword: (values['oauth.allow_password'] ?? 'true') === 'true',
      oauthRequirePassword: values['oauth.require_password'] === 'true',
      oauthRequireUsername: values['oauth.require_username'] === 'true',
      oauthAllowSignup: (values['oauth.allow_signup'] ?? 'true') === 'true',
      oauthLinkByEmail: (values['oauth.link_by_email'] ?? 'true') === 'true',
      twoFactorPolicy: values['security.two_factor_policy'] ?? 'optional',
      twoFactorIssuer: values['security.two_factor_issuer'] ?? '',
      twoFactorRememberDays: Number(values['security.two_factor_remember_days'] ?? 0),
      backofficeMode: values['security.two_factor_backoffice_mode'] ?? 'off',
      backofficeMinutes: Number(values['security.two_factor_backoffice_minutes'] ?? 15),
      backofficeNetwork: values['security.two_factor_backoffice_network'] === 'true',
      backofficeBrowser: values['security.two_factor_backoffice_browser'] === 'true',
      newDeviceEmail: values['security.new_device_email'] === 'true',
      twoFactorPluginManage: values['security.two_factor_plugin_manage'] === 'true',
    };
    pluginSettings.load(values);
    initialReviewPrompt.value = values['security.signup_review_prompt'] ?? '';
    accept();
  } catch (failure) {
    error.value = failureText(failure);
  } finally {
    loaded.value = true;
  }
}

const coreCategories: WorkbenchGroup[] = [
  { id: 'accounts', label: 'controlAccounts', hint: 'controlAccountsHint', icon: IconUsers, sections: ['secAccounts', 'secRegistration', 'secRegistrationLimits'] },
  { id: 'verification', label: 'controlVerification', hint: 'controlVerificationHint', icon: IconLock, sections: ['secTurnstile', 'secVerificationScenes', 'secChatChallenge', 'secMail', 'secUserCheck'] },
  { id: 'review', label: 'controlReview', hint: 'controlReviewHint', icon: IconSpark, sections: ['secSignupReview', 'secReviewTrial'] },
  { id: 'signin', label: 'controlSignIn', hint: 'controlSignInHint', icon: IconGithub, sections: ['secOAuth', 'secApplications'] },
  { id: 'twofactor', label: 'controlTwoFactor', hint: 'controlTwoFactorHint', icon: IconShield, sections: ['secTwoFactorPolicy', 'secBackofficeVerify', 'secTwoFactorAdoption'] },
  { id: 'events', label: 'controlEvents', hint: 'controlEventsHint', icon: IconFile, sections: ['secSecurityLog'] },
];

const coreColumns: [string[], string[]] = [['secAccounts', 'secRegistrationLimits', 'secTurnstile', 'secChatChallenge', 'secSignupReview', 'secTwoFactorPolicy', 'secBackofficeVerify'], ['secRegistration', 'secVerificationScenes', 'secReviewTrial', 'secTwoFactorAdoption', 'secMail', 'secUserCheck']];
const categories = computed(() => pluginSettings.withSections(coreCategories));
const columns = computed(() => pluginSettings.withColumns(coreColumns));

// The sign-up challenge select, with whatever modes plugins added between
// the core's single challenges and "both".
const captchaModes = computed(() => [
  { value: 'off', label: t('captchaModeOff') },
  { value: 'turnstile', label: t('captchaModeTurnstile') },
  { value: 'pow', label: t('captchaModePoW') },
  ...plugins().flatMap((plugin) => plugin.captchaModes ?? []).map((mode) => ({ value: mode.value, label: mode.label() })),
  { value: 'both', label: t('captchaModeBoth') },
]);

onMounted(load);
</script>

<template>
  <Teleport :to="view.actionsHost">
    <span v-if="loaded && !error" class="oa-control-save-state" :class="{ dirty }" role="status">
      <span class="oa-dashboard-dot" />{{ dirty ? t('controlUnsaved') : t('controlSaved') }}
    </span>
    <button type="button" class="oa-btn primary" :disabled="busy || !loaded || !!error" @click="save">
      {{ saveLabel || t('save') }}
    </button>
  </Teleport>
  <AdminFailure v-if="error" :message="error" @retry="load" />
  <p v-else-if="!loaded" class="oa-table-empty">{{ t('loading') }}</p>
  <AdminWorkbench v-else page="security" :groups="categories" :columns="columns" :words="pluginSettings.words.value">
    <template #left="{ visible }">
      <PluginSettingsCard
        v-for="section in pluginSettings.sections.value.filter((entry) => entry.column === 0)"
        v-show="visible(section.id)"
        :key="section.id"
        :section="section"
        :draft="pluginSettings.draft"
        :stored-masks="pluginSettings.storedMasks"
      />
      <AdminControlCard id="secAccounts" v-show="visible('secAccounts')" :title="t('secAccounts')" :icon="IconUsers">
        <OaSwitchField
          v-model="form.registration"
          :label="t('anyoneCanRegister')"
          :hint="t('anyoneCanRegisterHint')"
        />
        <OaSelectField
          v-model="form.defaultGroup"
          :label="t('newAccountsJoin')"
          :options="defaultGroupChoices"
        />
      </AdminControlCard>
      <AdminControlCard v-for="document in legal" :id="`legal-${document.id}`" :key="document.id" v-show="visible('secAccounts')" :title="t(document.id === 'terms' ? 'userAgreement' : 'privacyPolicy')" :icon="IconFile" :hint="t('legalSettingsHint')">
        <OaSwitchField v-model="document.enabled" :label="t('legalEnabled')" />
        <OaTextField v-model="document.title" :label="t('legalTitle')" />
        <OaTextArea v-model="document.body" :label="t('legalBody')" :rows="8" :max-bytes="SETTING_MAX_BYTES" />
        <OaSwitchField v-model="document.required" :label="t('legalRequireAgreement')" />
      </AdminControlCard>
      <AdminControlCard id="secRegistrationLimits" v-show="visible('secRegistrationLimits')" :title="t('controlRegistrationLimits')" :icon="IconSliders" :hint="t('controlRegistrationLimitsHint')">
        <OaNumberField v-model="form.perMinute" :label="t('signupsPerMinute')" :min="0" :max="1000" />
        <OaNumberField
          v-model="form.perHour"
          :label="t('signupsPerHour')"
          :min="0"
          :max="10000"
          :hint="t('signupThrottleHint')"
        />
        <OaNumberField v-model="form.perIP" :label="t('signupsPerIP')" :min="0" :hint="t('signupsPerIPHint')" />
        <OaNumberField
          v-model="form.ipWindow"
          :label="t('signupsIPWindow')"
          :min="1"
          :hint="t('signupsIPWindowHint')"
        />
      </AdminControlCard>
      <AdminControlCard id="secTurnstile" v-show="visible('secTurnstile')" :title="t('secTurnstile')" :icon="IconKey" :hint="t('turnstileHint')">
        <OaTextField
          v-model="form.turnstileSiteKey"
          :label="t('turnstileSiteKey')"
          placeholder="0x4AAAAAAA…"
          :hint="t('turnstileSiteKeyHint')"
          monospace
        />
        <OaTextField
          v-model="form.turnstileSecret"
          type="password"
          :label="t('turnstileSecretKey')"
          :placeholder="form.turnstileSecretHint || '0x4AAAAAAA…'"
          :hint="t('turnstileSecretHint')"
          monospace
        />
      </AdminControlCard>
      <AdminControlCard id="secChatChallenge" v-show="visible('secChatChallenge')" :title="t('controlChatChallenge')" :icon="IconSpark" :hint="t('controlChatChallengeHint')">
        <OaNumberField
          v-model="form.chatChallengeRequests"
          :label="t('chatChallengeRequests')"
          :hint="t('chatChallengeRequestsHint')"
          :min="0"
          :max="1000"
        />
        <template v-if="(form.chatChallengeRequests ?? 0) > 0">
          <OaNumberField
            v-model="form.chatChallengeWindowSecs"
            :label="t('chatChallengeWindow')"
            :hint="t('chatChallengeWindowHint')"
            :min="5"
            :max="3600"
          />
          <OaNumberField
            v-model="form.chatChallengeClearMins"
            :label="t('chatChallengeClearance')"
            :hint="t('chatChallengeClearanceHint')"
            :min="1"
            :max="1440"
          />
        </template>
      </AdminControlCard>
      <AdminControlCard id="secSignupReview" v-show="visible('secSignupReview')" :title="t('secSignupReview')" :icon="IconSpark" :hint="t('signupReviewIntro')">
        <OaSwitchField v-model="form.reviewEnabled" :label="t('signupReview')" :hint="t('signupReviewHint')" />
        <OaSwitchField v-if="form.reviewEnabled" v-model="form.reviewOAuth" :label="t('signupReviewOAuth')" />
        <OaSelectField
          v-model="form.reviewModel"
          :label="t('signupReviewModel')"
          :hint="t('signupReviewModelHint')"
          :options="reviewModelChoices"
        />
        <OaSelectField
          v-model="form.reviewMode"
          :label="t('signupReviewMode')"
          :hint="t('signupReviewModeHint')"
          :options="reviewModeChoices"
        />
        <OaNumberField
          v-model="form.reviewRestrictHours"
          :label="t('signupReviewRestrictHours')"
          :hint="t('signupReviewRestrictHoursHint')"
          :min="0"
          :max="8760"
        />
        <OaTextArea
          v-model="form.reviewPrompt"
          :label="t('signupReviewPrompt')"
          :rows="8"
          :placeholder="t('signupReviewPromptPlaceholder')"
          :hint="t('signupReviewPromptHint')"
          :max-bytes="SETTING_MAX_BYTES"
        />
        <div v-if="defaultReviewPrompt" class="oa-control-actions">
          <button type="button" class="oa-btn" :disabled="reviewPromptIsDefault" @click="restoreReviewPrompt">
            {{ t('signupReviewPromptRestore') }}
          </button>
        </div>
        <OaTextArea
          v-model="form.reviewRefusal"
          :label="t('signupReviewRefusal')"
          :rows="3"
          :placeholder="t('signupReviewRefusalPlaceholder')"
          :hint="t('signupReviewRefusalHint')"
          :max-bytes="SETTING_MAX_BYTES"
        />
      </AdminControlCard>
      <AdminControlCard id="secTwoFactorPolicy" v-show="visible('secTwoFactorPolicy')" :title="t('secTwoFactorPolicy')" :icon="IconShield" :hint="t('twoFactorPolicyHint')">
        <OaSelectField
          v-model="form.twoFactorPolicy"
          :label="t('twoFactorPolicyLabel')"
          :hint="policyHint"
          :options="twoFactorPolicyChoices"
        />
        <!-- Said before the save rather than after it: the server refuses a
             policy that would shut its author out of this screen. -->
        <p v-if="selfWithout" class="oa-field-hint oa-2fa-self">
          {{ t('twoFactorPolicySelfNote') }}
          <RouterLink :to="securityPanel">{{ t('twoFactorSetUpMine') }}</RouterLink>
        </p>
        <OaTextField
          v-model="form.twoFactorIssuer"
          :label="t('twoFactorIssuerLabel')"
          :placeholder="adoption?.issuer_fallback || site?.name || ''"
          :hint="t('twoFactorIssuerHint')"
          :max-length="64"
        />
        <OaNumberField
          v-model="form.twoFactorRememberDays"
          :label="t('twoFactorRememberLabel')"
          :hint="t('twoFactorRememberHint')"
          :min="0"
          :max="365"
        />
        <!-- Inert without SMTP for the reason verifyEmail is: the server
             checks for mail before sending, so the switch alone does nothing. -->
        <div :class="{ 'oa-field-inert': !mailConfigured }">
          <OaSwitchField
            v-model="form.newDeviceEmail"
            :label="t('newDeviceEmailLabel')"
            :hint="mailConfigured ? t('newDeviceEmailHint') : t('verifyEmailNoMail')"
          />
        </div>
        <OaSwitchField
          v-model="form.twoFactorPluginManage"
          :label="t('twoFactorPluginManageLabel')"
          :hint="t('twoFactorPluginManageHint')"
        />
      </AdminControlCard>
      <AdminControlCard id="secBackofficeVerify" v-show="visible('secBackofficeVerify')" :title="t('secBackofficeVerify')" :icon="IconLock" :hint="t('backofficeVerifyHint')">
        <OaSelectField
          v-model="form.backofficeMode"
          :label="t('backofficeVerifyMode')"
          :hint="backofficeHint"
          :options="backofficeModeChoices"
        />
        <OaNumberField
          v-if="form.backofficeMode !== 'off'"
          v-model="form.backofficeMinutes"
          :label="backofficeMinutesLabel"
          :hint="backofficeMinutesHint"
          :min="1"
          :max="10080"
        />
        <template v-if="form.backofficeMode !== 'off'">
          <OaSwitchField v-model="form.backofficeNetwork" :label="t('backofficeNetwork')" :hint="t('backofficeNetworkHint')" />
          <OaSwitchField v-model="form.backofficeBrowser" :label="t('backofficeBrowser')" :hint="t('backofficeBrowserHint')" />
        </template>
        <p v-if="selfWithout && form.backofficeMode !== 'off'" class="oa-field-hint oa-2fa-self">
          {{ t('twoFactorPolicySelfNote') }}
          <RouterLink :to="securityPanel">{{ t('twoFactorSetUpMine') }}</RouterLink>
        </p>
      </AdminControlCard>
    </template>
    <template #right="{ visible }">
      <PluginSettingsCard
        v-for="section in pluginSettings.sections.value.filter((entry) => entry.column === 1)"
        v-show="visible(section.id)"
        :key="section.id"
        :section="section"
        :draft="pluginSettings.draft"
        :stored-masks="pluginSettings.storedMasks"
      />
      <AdminControlCard id="secRegistration" v-show="visible('secRegistration')" :title="t('secRegistration')" :icon="IconUsers">
        <OaSwitchField v-model="form.requireEmail" :label="t('requireEmail')" :hint="t('requireEmailHint')" />
        <!-- Offered but inert without SMTP, and the hint says so. The server
             ignores it in that state too, so an operator cannot lock every new
             account out of an instance that cannot send the link. -->
        <div :class="{ 'oa-field-inert': !mailConfigured }">
          <OaSwitchField
            v-model="form.verifyEmail"
            :label="t('verifyEmail')"
            :hint="mailConfigured ? t('verifyEmailHint') : t('verifyEmailNoMail')"
          />
        </div>
        <OaTextArea
          v-model="form.emailDomains"
          :label="t('emailDomains')"
          :rows="2"
          :placeholder="t('emailDomainsPlaceholder')"
          :hint="t('emailDomainsHint')"
        />
      </AdminControlCard>
      <AdminControlCard id="secVerificationScenes" v-show="visible('secVerificationScenes')" :title="t('controlVerificationScenes')" :icon="IconLock" :hint="t('controlVerificationScenesHint')">
        <OaSelectField
          v-model="form.captchaMode"
          :label="t('captchaMode')"
          :hint="t('captchaModeHint')"
          :options="captchaModes"
        />
        <template v-if="form.captchaMode === 'pow' || form.captchaMode === 'both'">
          <OaNumberField
            v-model="form.powBaseMaxNumber"
            :label="t('powBaseMaxNumber')"
            :min="1"
            :hint="t('powBaseMaxNumberHint')"
          />
          <OaNumberField
            v-model="form.powElevatedMaxNumber"
            :label="t('powElevatedMaxNumber')"
            :min="1"
            :hint="t('powElevatedMaxNumberHint')"
          />
          <OaNumberField
            v-model="form.powThreshold"
            :label="t('powThreshold')"
            :min="1"
            :hint="t('powThresholdHint')"
          />
        </template>
        <OaSwitchField
          v-model="form.turnstileOnLogin"
          :label="t('turnstileOnLogin')"
          :hint="t('turnstileOnLoginHint')"
        />
        <OaSwitchField
          v-model="form.turnstileOnAPIKey"
          :label="t('turnstileOnAPIKey')"
          :hint="t('turnstileOnAPIKeyHint')"
        />
        <OaSwitchField
          v-model="form.turnstileOnRedeem"
          :label="t('turnstileOnRedeem')"
          :hint="t('turnstileOnRedeemHint')"
        />
        <OaSwitchField
          v-model="form.turnstileOnFeedback"
          :label="t('turnstileOnFeedback')"
          :hint="t('turnstileOnFeedbackHint')"
        />
        <OaSwitchField
          v-model="form.turnstileOnImages"
          :label="t('turnstileOnImages')"
          :hint="t('turnstileOnImagesHint')"
        />
        <OaSwitchField
          v-model="form.powOnImages"
          :label="t('powOnImages')"
          :hint="t('powOnImagesHint')"
        />
      </AdminControlCard>
      <SecurityMailCard v-show="visible('secMail')" @configured="(value) => { mailConfigured = value; }" />
      <SecurityUserCheckCard v-show="visible('secUserCheck')" />
      <AdminControlCard id="secReviewTrial" v-show="visible('secReviewTrial')" :title="t('reviewTry')" :icon="IconSliders" :hint="t('reviewTryHint')">
        <div class="oa-field">
          <OaTextField v-model="trial.username" :label="t('username')" placeholder="123123123123" />
          <OaTextField v-model="trial.email" :label="t('email')" placeholder="123123123123@qq.com" />
          <OaAccountFields v-model="trial.fields" :plan="trialFields" />
          <OaNumberField
            v-model="trial.fromThisAddress"
            :label="t('reviewTrialFromAddress')"
            :hint="t('reviewTrialFromAddressHint')"
            :min="0"
            :max="1000"
          />
          <button type="button" class="oa-btn" :disabled="trial.running" @click="runTrial">
            {{ t('reviewTryRun') }}
          </button>
          <p class="oa-field-hint">{{ trial.answer }}</p>
        </div>
      </AdminControlCard>
      <AdminControlCard id="secTwoFactorAdoption" v-show="visible('secTwoFactorAdoption')" :title="t('secTwoFactorAdoption')" :icon="IconUsers" :hint="t('twoFactorAdoptionHint')">
        <template v-if="adoption">
          <div class="oa-2fa-adoption">
            <div v-for="row in [
              { label: t('twoFactorAdoptionAccounts'), part: adoption.enabled, whole: adoption.accounts },
              { label: t('twoFactorAdoptionAdmins'), part: adoption.admins_enabled, whole: adoption.admins },
            ]" :key="row.label" class="oa-2fa-adoption-row">
              <div class="oa-2fa-adoption-head">
                <span>{{ row.label }}</span>
                <span class="oa-2fa-adoption-figure">
                  {{ t('twoFactorAdoptionOf', { enabled: row.part, total: row.whole }) }} · {{ share(row.part, row.whole) }}
                </span>
              </div>
              <div class="oa-2fa-meter" role="presentation">
                <span :style="{ width: row.whole > 0 ? `${(row.part / row.whole) * 100}%` : '0%' }" />
              </div>
            </div>
          </div>
          <h4 class="oa-2fa-subhead">{{ t('twoFactorAdminsWithout') }}</h4>
          <p v-if="!adoption.admins_without.length" class="oa-field-hint">{{ t('twoFactorAdminsAllSet') }}</p>
          <OaBadgeRow v-else>
            <OaBadge v-for="member in adoption.admins_without" :key="member.id" tone="warning">
              @{{ maskUser(member.username) }}
            </OaBadge>
          </OaBadgeRow>
        </template>
        <p v-else class="oa-table-empty">{{ t('loading') }}</p>
      </AdminControlCard>
    </template>
    <template #default="{ visible }">
      <!-- Both halves of the sign-in tab are full-width rows: one narrow card
           beside one wide one reads as a mistake, and these two are the same
           kind of thing pointing in opposite directions. -->
      <AdminControlCard id="secOAuth" v-show="visible('secOAuth')" :title="t('secOAuth')" :icon="IconGithub" :hint="t('oauthHint')" class="oa-control-card-wide">
        <div class="oa-providers">
          <div class="oa-provider">
            <div class="oa-provider-head"><IconGithub :size="15" />GitHub</div>
            <OaSwitchField v-model="form.githubEnabled" :label="t('oauthGitHub')" :hint="t('oauthGitHubHint')" />
            <OaTextField
              v-if="isSuperAdmin"
              v-model="form.githubClientID"
              :label="t('oauthClientID')"
              placeholder="Iv1.…"
              monospace
            />
            <OaTextField
              v-if="isSuperAdmin"
              v-model="form.githubSecret"
              type="password"
              :label="t('oauthClientSecret')"
              :placeholder="form.githubSecretHint || '••••'"
              :hint="t('oauthCallback', { url: callbackURL('github') })"
              monospace
            />
          </div>
          <div class="oa-provider">
            <div class="oa-provider-head"><IconGoogle :size="15" />Google</div>
            <OaSwitchField v-model="form.googleEnabled" :label="t('oauthGoogle')" :hint="t('oauthGoogleHint')" />
            <OaTextField
              v-if="isSuperAdmin"
              v-model="form.googleClientID"
              :label="t('oauthClientID')"
              placeholder="…apps.googleusercontent.com"
              monospace
            />
            <OaTextField
              v-if="isSuperAdmin"
              v-model="form.googleSecret"
              type="password"
              :label="t('oauthClientSecret')"
              :placeholder="form.googleSecretHint || '••••'"
              :hint="t('oauthCallback', { url: callbackURL('google') })"
              monospace
            />
          </div>
          <div class="oa-provider">
            <div class="oa-provider-head"><IconKey :size="15" />OpenID Connect</div>
            <OaSwitchField v-model="form.oidcEnabled" :label="t('oauthOIDC')" :hint="t('oauthOIDCHint')" />
            <OaTextField
              v-model="form.oidcDisplayName"
              :label="t('oauthOIDCDisplayName')"
              :hint="t('oauthOIDCDisplayNameHint')"
              placeholder="OpenID Connect"
            />
            <OaTextField
              v-if="isSuperAdmin"
              v-model="form.oidcIssuer"
              :label="t('oauthOIDCIssuer')"
              :hint="t('oauthOIDCIssuerHint')"
              :placeholder="exampleIssuer"
              monospace
            />
            <OaTextField
              v-if="isSuperAdmin"
              v-model="form.oidcClientID"
              :label="t('oauthClientID')"
              placeholder="obsidian-arc"
              monospace
            />
            <OaTextField
              v-if="isSuperAdmin"
              v-model="form.oidcSecret"
              type="password"
              :label="t('oauthClientSecret')"
              :placeholder="form.oidcSecretHint || '••••'"
              :hint="t('oauthCallback', { url: callbackURL('oidc') })"
              monospace
            />
            <OaTextField
              v-model="form.oidcScopes"
              :label="t('oauthOIDCScopes')"
              :hint="t('oauthOIDCScopesHint')"
              placeholder="openid email profile"
              monospace
            />
            <OaSwitchField
              v-if="isSuperAdmin"
              v-model="form.oidcTrustEmail"
              :label="t('oauthOIDCTrustEmail')"
              :hint="t('oauthOIDCTrustEmailHint')"
            />
            <OaSwitchField
              v-model="form.oidcRequireForAll"
              :label="t('oauthOIDCRequireForAll')"
              :hint="t('oauthOIDCRequireForAllHint')"
            />
            <OaSwitchField
              v-model="form.oauthOIDCRequireCompletion"
              :label="t('oauthOIDCRequireCompletion')"
              :hint="t('oauthOIDCRequireCompletionHint')"
            />
            <OaTextField
              v-if="isSuperAdmin"
              v-model="form.oidcAuthURL"
              :label="t('oauthOIDCAuthURL')"
              :placeholder="exampleIssuer + '/oauth/authorize'"
              monospace
            />
            <OaTextField
              v-if="isSuperAdmin"
              v-model="form.oidcTokenURL"
              :label="t('oauthOIDCTokenURL')"
              :placeholder="exampleIssuer + '/oauth/token'"
              monospace
            />
            <OaTextField
              v-if="isSuperAdmin"
              v-model="form.oidcUserInfoURL"
              :label="t('oauthOIDCUserInfoURL')"
              :placeholder="exampleIssuer + '/oauth/userinfo'"
              monospace
            />
          </div>
        </div>
        <OaSwitchField
          v-model="form.thirdPartyOnlySignup"
          :label="t('oauthThirdPartyOnlySignup')"
          :hint="t('oauthThirdPartyOnlySignupHint')"
        />
        <OaSwitchField
          v-model="form.oauthRequireUsername"
          :label="t('oauthRequireUsername')"
          :hint="t('oauthRequireUsernameHint')"
        />
        <OaSwitchField
          v-model="form.oauthAllowPassword"
          :label="t('oauthAllowPassword')"
          :hint="t('oauthAllowPasswordHint')"
        />
        <OaSwitchField
          v-if="form.oauthAllowPassword"
          v-model="form.oauthRequirePassword"
          :label="t('oauthRequirePassword')"
          :hint="t('oauthRequirePasswordHint')"
        />
        <OaSwitchField
          v-model="form.oauthAllowSignup"
          :label="t('oauthAllowSignup')"
          :hint="t('oauthAllowSignupHint')"
        />
        <OaSwitchField
          v-if="isSuperAdmin"
          v-model="form.oauthLinkByEmail"
          :label="t('oauthLinkByEmail')"
          :hint="t('oauthLinkByEmailHint')"
        />
      </AdminControlCard>
      <SecurityApplicationsCard v-show="visible('secApplications')" @issuer="issuer = $event" />
      <SecurityLogCard v-show="visible('secSecurityLog')" @failed="flash = $event" />
    </template>
  </AdminWorkbench>
  <p v-if="flash" class="oa-drawer-flash visible oa-control-flash" role="status">{{ flash }}</p>

  <OaOverlay v-if="showTwoFactorModal" overlay-class="oa-modal-overlay" :label="t('signupReviewPrompt2FATitle')" @close="cancelTwoFactor">
    <div class="oa-auth-card oa-modal-card oa-2fa-unlock">
      <OaIconButton class="oa-icon-btn oa-modal-close" :label="t('close')" @click="cancelTwoFactor">
        <IconClose :size="16" />
      </OaIconButton>

      <header class="oa-2fa-unlock-head">
        <span class="oa-2fa-head-mark"><IconLock :size="18" /></span>
        <div class="oa-2fa-pane-head">
          <h2 class="oa-2fa-title">{{ t('signupReviewPrompt2FATitle') }}</h2>
          <p class="oa-2fa-desc">{{ t('signupReviewPrompt2FADesc') }}</p>
        </div>
      </header>

      <form class="oa-auth-form" novalidate @submit.prevent="submitTwoFactor">
        <div class="oa-field">
          <input
            ref="twoFactorField"
            class="oa-2fa-code"
            :value="twoFactorCode"
            type="text"
            inputmode="numeric"
            autocomplete="one-time-code"
            spellcheck="false"
            maxlength="16"
            placeholder="000000"
            :aria-label="t('twoFactorCodeLabel')"
            @input="onTwoFactorInput"
          >
        </div>
        <p v-if="twoFactorError" class="oa-auth-error" role="alert">{{ twoFactorError }}</p>
        <footer class="oa-2fa-foot">
          <button type="button" class="oa-btn" @click="cancelTwoFactor">{{ t('cancel') }}</button>
          <button type="submit" class="oa-btn primary" :disabled="twoFactorBusy || !twoFactorCode.trim()">
            {{ twoFactorBusy ? t('twoFactorVerifying') : t('confirmWord') }}
          </button>
        </footer>
      </form>
    </div>
  </OaOverlay>
</template>
