<script setup lang="ts">
// Sign in and sign up.
//
// One screen with two modes rather than two pages: the fields and the layout
// are nearly identical, and switching between them should not cost a
// navigation or re-render the card.
//
// Signing in has a second stage for an account with two-step verification:
// the same card asks for the code once the password was right. A provider
// sign-in arrives at that stage by redirect, with the session store already
// saying a code is wanted, so the card opens on it.

import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import { safeNext, serverOwned } from '@/lib/next';
import { GUARD_DEADLINE_MS, GuardTimeout, withDeadline } from '@/lib/deadline';
import { completeSignIn, fetchPoWChallenge, login, logout, register, type LoginResult, type PoWSolution } from '@/api/auth';
import { solvePoW, type PoWTask } from '@/lib/pow';
import { signInURL, startSignIn } from '@/api/oauth';
import HomeNotice from '@/announce/HomeNotice.vue';
import OaField from '@/components/OaField.vue';
import OaThemeToggle from '@/components/OaThemeToggle.vue';
import OaTurnstile from '@/components/OaTurnstile.vue';
import OaAccountFields from '@/components/OaAccountFields.vue';
import { fieldProblem, fieldValues, signupFields } from '@/lib/account-fields';
import { guards, pluginDisclosures, pluginOAuthError } from '@/plugins/registry';
import type { GuardAction } from '@/plugins/types';
import { t, type StringKey } from '@/composables/useI18n';
import { ApiError } from '@/api/client';
import { loginRefusalText, refusalText } from '@/lib/refusal';
import { providerMark } from '@/lib/provider-marks';
import { IconSpark } from '@/icons';
import { adopt, forget, pendingSecondFactor, siteInfo } from '@/stores/session';
import { useLoginBackground } from '@/composables/useLoginBackground';
import OaBackdrop from '@/components/OaBackdrop.vue';
import { legalAcceptanceMissing } from '@/lib/legal';
import OaLegalDocuments from '@/components/OaLegalDocuments.vue';

const props = defineProps<{ mode: 'login' | 'register' }>();

const router = useRouter();
const route = useRoute();
const site = computed(() => siteInfo.value);
const disclosures = computed(() => pluginDisclosures());
const { loginBg, loginBgUrl, loginBgFrame } = useLoginBackground();

// An instance with no accounts is being set up: the person in front of it is
// about to become the administrator, and saying so removes the "did I just
// make a normal account?" doubt.
const setup = computed(() => site.value.setup_required);
const registering = computed(() => props.mode === 'register' || setup.value);

function switchMode(path: string): Promise<void> {
  const update = async (): Promise<void> => {
    await router.push({ path, query: route.query });
    // The new fields must be painted before the browser captures their size.
    await nextTick();
    identifierField.value?.focus({ preventScroll: true });
  };
  if (!document.startViewTransition || window.matchMedia?.('(prefers-reduced-motion: reduce)').matches) return update();
  const transition = document.startViewTransition(update);
  // Rapid navigation can skip a snapshot; the route must still finish.
  void transition.ready.catch(() => {});
  void transition.finished.catch(() => {});
  return transition.updateCallbackDone;
}

const domains = computed(() => site.value.email_domains ?? []);
const emailRequired = computed(() => !setup.value && (site.value.require_email ?? false));
// The account fields a plugin added, where sign-up asks for them. None for
// the first account, which no registration control applies to.
const fieldPlan = computed(() => (setup.value ? { keys: [], required: [] } : signupFields(site.value)));

// Registration mode, as the server derived it from registration.enabled and
// invites.required. Absent (an older server) reads as 'open' — the behaviour
// before the setting existed.
const inviteMode = computed(() => (setup.value ? 'open' : site.value.invite_mode ?? 'open'));
const inviteCode = ref('');
// Open once a code is required, or once one arrived on the link — never
// collapsed back on its own, so a link with ?invite= does not hide what it
// just filled in.
const inviteOpen = ref(false);
const inviteVisible = computed(() => registering.value && (inviteMode.value === 'invite' || inviteOpen.value));

const identityLabel = computed(() => (registering.value ? t('username') : t('usernameOrEmail')));

// What to say under the address field: which domains are taken, that a link
// is coming, or both. Nothing when neither applies.
const emailHint = computed(() => {
  const parts: string[] = [];
  if (domains.value.length) parts.push(t('emailAccepted', { domains: domains.value.join(', ') }));
  if (!setup.value && (site.value.verify_email ?? false)) parts.push(t('verifySignupNote'));
  return parts.length ? parts.join(' ') : undefined;
});

const identifier = ref('');
const email = ref('');
const fields = ref<Record<string, string>>({});
const password = ref('');
const legalAccepted = ref<Record<string, boolean>>({});
const legalDocuments = computed(() => setup.value ? [] : site.value.legal_documents ?? []);

const error = ref('');
const busy = ref(false);
const buttonLabel = ref('');

const identifierField = ref<HTMLInputElement | null>(null);
const passwordField = ref<HTMLInputElement | null>(null);
// The Cloudflare widget. Named apart from the plugin guards below, which are
// guards too but answer to guards(), not to this ref.
const turnstile = ref<InstanceType<typeof OaTurnstile> | null>(null);

let currentPoWTask: PoWTask | null = null;
let powPromise: Promise<PoWSolution> | null = null;
let powSolution: PoWSolution | null = null;
// Bumped by every reset. An attempt that was started before a reset must not
// start a worker, write a solution or clear the state of the attempt after it.
let powGeneration = 0;
// Whoever is waiting on a proof, released when it is abandoned: cancel() ends
// the worker without settling the promise, and a submit awaiting it would stay
// busy until reload.
let proofWaiters: Array<() => void> = [];

function startPoWIfNeeded(): void {
  if (!registering.value || !site.value.pow_on_signup) return;
  if (powSolution || powPromise) return;

  const generation = powGeneration;
  const attempt = fetchPoWChallenge()
    .then((challenge) => {
      if (generation !== powGeneration) throw new Error('proof of work abandoned');
      currentPoWTask = solvePoW(challenge);
      return currentPoWTask.promise;
    })
    .then((solution) => {
      if (generation === powGeneration) powSolution = solution;
      return solution;
    })
    .catch((err) => {
      if (generation === powGeneration) {
        powPromise = null;
        currentPoWTask = null;
      }
      throw err;
    });
  powPromise = attempt;
  // Every waiter handles a failure itself; this keeps an unwaited one, such as
  // a reset's, from being reported as unhandled.
  attempt.catch(() => {});
}

function resetPoW(): void {
  powGeneration += 1;
  if (currentPoWTask) {
    currentPoWTask.cancel();
    currentPoWTask = null;
  }
  powPromise = null;
  powSolution = null;
  const waiters = proofWaiters;
  proofWaiters = [];
  for (const release of waiters) release();
}

/** The solved proof, or null when the attempt was abandoned while it was awaited. */
function awaitProof(promise: Promise<PoWSolution>): Promise<PoWSolution | null> {
  return new Promise((resolve, reject) => {
    const release = (): void => resolve(null);
    proofWaiters.push(release);
    const settle = (): void => {
      proofWaiters = proofWaiters.filter((entry) => entry !== release);
    };
    promise.then(
      (solution) => { settle(); resolve(solution); },
      (failure: unknown) => { settle(); reject(failure); },
    );
  });
}

watch(
  [registering, () => site.value.pow_on_signup],
  ([isReg, isPoW]) => {
    if (isReg && isPoW) {
      startPoWIfNeeded();
    } else {
      resetPoW();
    }
  },
  { immediate: true },
);

// --- the second stage ----------------------------------------------------------

const stage = computed(() => (!registering.value && pendingSecondFactor.value ? 'code' : 'password'));
const code = ref('');
// The one-time code is six digits. The field takes one character more, so a
// code typed with a space between the halves still fits.
const TWO_FACTOR_DIGITS = 6;
/** A recovery code instead of one from the app: a different field, not a
 *  different endpoint. */
const recoveryMode = ref(false);
const remember = ref(false);
const rememberDays = computed(() => site.value.two_factor_remember_days ?? 0);
const codeField = ref<HTMLInputElement | null>(null);

/** Where to go once signed in. A path the router has no screen for is the
 *  server's, and gets a real navigation. */
async function proceed(): Promise<void> {
  const next = safeNext(route.query['next']) || '/';
  if (serverOwned(next)) {
    window.location.assign(next);
    return;
  }
  await router.replace(next);
}

async function askForCode(): Promise<void> {
  pendingSecondFactor.value = true;
  code.value = '';
  recoveryMode.value = false;
  error.value = '';
  await nextTick();
  codeField.value?.focus();
}

async function onCode(): Promise<void> {
  const value = code.value.trim();
  if (busy.value || !value) return;
  busy.value = true;
  error.value = '';
  try {
    const result = await completeSignIn(value, remember.value);
    adopt(result.user, result.preferences);
    await proceed();
  } catch (failure) {
    busy.value = false;
    error.value = refusalText(failure);
    // Timed out or already gone: the code has nothing to finish, so the card
    // goes back to the password rather than asking for codes forever.
    if (failure instanceof ApiError && (failure.code === 'two_factor_expired' || failure.code === 'account_banned')) {
      forget();
      await nextTick();
      passwordField.value?.focus();
      return;
    }
    code.value = '';
    await nextTick();
    codeField.value?.focus();
  }
}

/** Six digits is the whole answer from an app, so there is nothing to wait for. */
function onCodeInput(event: Event): void {
  code.value = (event.target as HTMLInputElement).value;
  if (!recoveryMode.value && code.value.replace(/\D/g, '').length === TWO_FACTOR_DIGITS) void onCode();
}

function toggleRecovery(): void {
  recoveryMode.value = !recoveryMode.value;
  code.value = '';
  error.value = '';
  void nextTick(() => codeField.value?.focus());
}

/** Out of the half-way sign-in, which the server forgets too. */
function startOver(): void {
  void logout().catch(() => {
    // Expired already; the cookie is worth nothing either way.
  }).finally(() => {
    forget();
    // The account that was halfway in is the one being left behind.
    identifier.value = '';
    password.value = '';
    error.value = '';
    void nextTick(() => identifierField.value?.focus());
  });
}

// Challenged on sign-up or sign-in when the operator switched them on.
// Never during first-run setup, where no challenge has been configured yet.
const guarded = computed(() =>
  registering.value
    ? !setup.value && !!site.value.turnstile_on_signup
    : !setup.value && !!site.value.turnstile_on_login,
);

// A plugin's guards, on the same terms. Each is prepared as soon as the card
// opens on a door it stands at, rather than on submit: a service that scores
// behaviour has nothing to score if it starts at submit time.
const guardAction = computed<GuardAction>(() => (registering.value ? 'register' : 'login'));
const activeGuards = computed(() => (setup.value
  ? []
  : guards().filter(({ guard, config }) => guard.active(guardAction.value, config))));
const formEl = ref<HTMLFormElement | null>(null);

watch(activeGuards, (list) => {
  for (const { guard, config } of list) guard.prepare?.(guardAction.value, config);
}, { immediate: true });

// The sign-ins that do not start here. Never during setup: the first account
// is the administrator, and a provider cannot be configured before there is
// one to configure it.
const providers = computed(() => (setup.value ? [] : site.value.oauth ?? []));
const thirdPartyOnlySignup = computed(() => !!(site.value.oauth_only_signup || site.value.oidc_only_signup));

// The text that was shown for a challenge refusal, kept as that exact string.
// Comparing with a fresh t() would stop matching after a language switch, because
// the shown text stays in the language it was shown in.
let shownChallengeError = '';

function showChallengeError(message: string): void {
  shownChallengeError = message;
  error.value = message;
}

function onTurnstileSolved(): void {
  if (shownChallengeError && error.value === shownChallengeError) {
    error.value = '';
  }
  shownChallengeError = '';
}

// A solution this close to running out is solved again rather than sent: the
// start request is one redirect away, and the server refuses an expired one.
const PROOF_SLACK_MS = 30_000;

function proofIsFresh(solution: PoWSolution): boolean {
  return solution.expires * 1000 - Date.now() > PROOF_SLACK_MS;
}

/**
 * The proof of work for a provider sign-up. The one already being solved on this
 * page is used if it is still good; a stale one is solved again. Whatever is
 * taken is spent, because the start request uses up its salt.
 */
async function proofForProvider(): Promise<PoWSolution> {
  if (powSolution && proofIsFresh(powSolution)) {
    const solution = powSolution;
    resetPoW();
    return solution;
  }
  if (powSolution) resetPoW();
  startPoWIfNeeded();
  if (!powPromise) throw new Error('no proof of work is being solved');
  const solution = await awaitProof(powPromise);
  if (!solution) throw new Error('no proof of work is being solved');
  resetPoW();
  return solution;
}

// The link is a navigation with nothing on it the sign-up door checks, so the
// click is taken over: the Turnstile token and the proof of work go on the
// request the browser makes to the start. One click at a time, because a second
// would spend the proof the first is still carrying.
let providerPending = false;

async function onProviderClick(event: MouseEvent, providerId: string): Promise<void> {
  const proofNeeded = registering.value && !setup.value && !!site.value.pow_on_signup;
  if (!guarded.value && !proofNeeded) return;
  event.preventDefault();
  if (providerPending) return;
  providerPending = true;
  try {
    const token = guarded.value ? (turnstile.value?.token() ?? '') : '';
    if (guarded.value && !token) {
      showChallengeError(t('challengeRequired'));
      return;
    }
    let pow: PoWSolution | undefined;
    if (proofNeeded) {
      try {
        pow = await proofForProvider();
      } catch (failure) {
        error.value = refusalText(failure, domains.value);
        return;
      }
    }
    try {
      await startSignIn(providerId, {
        next: safeNext(route.query['next']),
        ...(token ? { turnstile: token } : {}),
        register: registering.value,
        ...(pow ? { pow } : {}),
      });
    } catch (failure) {
      error.value = refusalText(failure, domains.value);
    }
  } finally {
    providerPending = false;
  }
}


/**
 * Why a provider sign-in came back without signing anybody in.
 *
 * The callback is a redirect, so there is no response body to read — the
 * reason arrives as a code in the query and is worded here, in the reader's
 * own language. Anything unrecognised gets the general sentence rather than
 * the raw code, which would mean nothing to the person reading it.
 */
const OAUTH_REFUSALS: Record<string, StringKey> = {
  denied: 'oauthDenied',
  state: 'oauthState',
  unavailable: 'oauthUnavailable',
  provider: 'oauthProviderFailed',
  address_taken: 'oauthAddressTaken',
  signup_closed: 'oauthSignupClosed',
  signup_challenge_required: 'oauthSignupChallengeRequired',
  // A redirect carries no operator notice to show, so this is the plain sentence
  // the sign-up form falls back to, which does not say which check refused.
  signup_refused: 'signupRefused',
  registration_closed: 'registrationClosed',
  oidc_only: 'oauthOIDCOnly',
  third_party_only: 'oauthThirdPartyOnly',
  challenge_failed: 'challengeFailed',
  disabled: 'accountBanned',
  ip_blocked: 'signupBlocked',
  throttled: 'oauthThrottled',
  // A plugin's login guard turned the sign-in away. The guard's own words are
  // not sent on a redirect, so this is the general sentence, as for sign-up.
  login_refused: 'oauthLoginRefused',
  domain: 'oauthDomain',
  disposable_email: 'disposableEmailRejected',
  email_screening_unavailable: 'emailScreeningUnavailable',
  email_required: 'oauthEmailRequired',
};

onMounted(() => {
  document.body.classList.add('has-auth-page');
  const oauthError = route.query['oauth_error'];
  if (typeof oauthError === 'string' && oauthError) {
    const banReason = route.query['ban_reason'];
    if (oauthError === 'disabled' && typeof banReason === 'string' && banReason.trim()) {
      error.value = t('accountBannedWithReason', { reason: banReason.trim() });
    } else {
      // Own keys only: the code is whatever the query carried, and every object
      // inherits some names (constructor), which would pass for a known refusal.
      const known = Object.hasOwn(OAUTH_REFUSALS, oauthError) ? OAUTH_REFUSALS[oauthError] : undefined;
      error.value = known ? t(known) : pluginOAuthError(oauthError) ?? t('oauthFailed');
    }
    // Out of the address bar: a reload should not raise a message about a
    // sign-in that is long over. The page the sign-in was for stays, so the
    // next try carries the visitor on to it.
    const next = safeNext(route.query['next']);
    void router.replace({ path: route.path, query: next ? { next } : {} });
  }
  // A partner or friend's link: the code the visitor arrived with is worth
  // more than an empty field they would have to go find again.
  const invite = route.query['invite'];
  if (typeof invite === 'string' && invite) {
    inviteCode.value = invite;
    inviteOpen.value = true;
  }
  void nextTick(() => (stage.value === 'code' ? codeField.value : identifierField.value)?.focus());
});

onUnmounted(() => {
  resetPoW();
  document.body.classList.remove('has-auth-page');
});

// The server's sign-up rules (internal/user and internal/auth), mirrored so a
// mistake in them is named on the spot. Passwords count characters, as the
// server does.
const USERNAME_RE = /^[A-Za-z0-9._-]{3,32}$/;
const EMAIL_RE = /^[^@\s]+@[^@\s.]+\.[^@\s]+$/;
const MIN_PASSWORD_CHARS = 8;
// A review that takes longer than this is said so on the button. A quick answer
// never shows the note at all, so it does not flash past.
const REVIEW_NOTE_DELAY_MS = 900;

// The checks made before anything is sent, in the order the form reads. The server
// makes the same ones and is the one that decides; these only say the reason in
// words straight away. Returns the sentence to show, or '' when the form may go.
function formProblem(identity: string, secret: string): string {
  if (registering.value && legalAcceptanceMissing(legalDocuments.value, legalAccepted.value)) return t('legalAcceptanceRequired');
  if (!identity || !secret) return t('fillBothFields');
  if (registering.value && emailRequired.value && !email.value.trim()) return t('emailRequiredHere');
  const fieldError = registering.value ? fieldProblem(fields.value, fieldPlan.value) : null;
  if (fieldError) return fieldError;
  if (registering.value && inviteMode.value === 'invite' && !inviteCode.value.trim()) {
    return t('inviteRequiredHere');
  }
  // The rules the server applies to a sign-up, checked here only so the reason
  // is said in words. A refusal from the server would reach the reader as a
  // generic sentence, because the server's codes for these are not separate.
  if (registering.value) {
    if (!USERNAME_RE.test(identity)) return t('usernameInvalid');
    if ([...secret].length < MIN_PASSWORD_CHARS) return t('passwordTooShort');
    if (email.value.trim() && !EMAIL_RE.test(email.value.trim())) return t('emailInvalid');
  }
  return '';
}

async function onSubmit(): Promise<void> {
  if (busy.value) return;

  const identity = identifier.value.trim();
  const secret = password.value;
  const problem = formProblem(identity, secret);
  if (problem) {
    error.value = problem;
    return;
  }

  busy.value = true;
  error.value = '';

  let solution: PoWSolution | undefined;
  if (registering.value && site.value.pow_on_signup) {
    // A solution that has run out is solved again, as proofForProvider does:
    // the server refuses an expired one, and the reader would have to click
    // a second time to get past it.
    if (powSolution && !proofIsFresh(powSolution)) resetPoW();
    if (!powSolution) {
      buttonLabel.value = t('powSolving');
      if (!powPromise) startPoWIfNeeded();
      try {
        if (powPromise) {
          const proof = await awaitProof(powPromise);
          // The reader moved to another form while the proof was solving, so
          // this sign-up is no longer what the form is asking for.
          if (!proof) {
            busy.value = false;
            buttonLabel.value = '';
            return;
          }
          solution = proof;
        }
      } catch (failure) {
        busy.value = false;
        buttonLabel.value = '';
        error.value = refusalText(failure, domains.value);
        resetPoW();
        startPoWIfNeeded();
        return;
      }
    } else {
      solution = powSolution;
    }
  }

  // A guard's interactive check, where one asks, runs inside this call —
  // the button says what the reader is waiting on. A refusal here ends the
  // attempt before anything is submitted: resubmitting would only carry a
  // verdict the guard has already given.
  const guardTokens: Record<string, string> = {};
  for (const { guard, config } of activeGuards.value) {
    buttonLabel.value = guard.checking();
    try {
      guardTokens[guard.name] = await withDeadline(
        guard.token(guardAction.value, config, formEl.value ?? undefined),
        GUARD_DEADLINE_MS,
      );
    } catch (failure: unknown) {
      busy.value = false;
      buttonLabel.value = '';
      error.value = failure instanceof GuardTimeout ? t('guardTimeout') : guard.failed(failure);
      return;
    }
  }

  buttonLabel.value = registering.value ? t('creatingAccount') : t('signingIn');
  // A review takes seconds. Saying so beats a button that sits on "creating
  // account" long enough to read as a form that has hung.
  const reviewNote = registering.value && site.value.signup_review
    ? window.setTimeout(() => { buttonLabel.value = t('signupReviewing'); }, REVIEW_NOTE_DELAY_MS)
    : 0;

  try {
    const result: LoginResult = registering.value
      ? await register({
          legalAccepted: legalAccepted.value,
          username: identity,
          password: secret,
          email: email.value.trim(),
          fields: fieldValues(fields.value, fieldPlan.value),
          turnstile: turnstile.value?.token() ?? '',
          guards: guardTokens,
          inviteCode: inviteCode.value.trim(),
          ...(solution ? { pow: solution } : {}),
        })
      : await login(identity, secret, turnstile.value?.token() ?? '', guardTokens);

    window.clearTimeout(reviewNote);
    turnstile.value?.reset();
    if (!result.user) {
      busy.value = false;
      buttonLabel.value = '';
      await askForCode();
      return;
    }
    adopt(result.user, result.preferences);
    // Back to whatever asked for a session — the consent screen, usually,
    // where another site is waiting on the answer.
    await proceed();
  } catch (failure) {
    window.clearTimeout(reviewNote);
    // A token is good for one submission, so a refusal for any reason — a
    // taken username as much as a failed challenge — leaves a spent token
    // behind that would fail the next attempt on its own.
    turnstile.value?.reset();
    resetPoW();
    startPoWIfNeeded();
    const message = registering.value
      ? refusalText(failure, domains.value)
      : loginRefusalText(failure);
    if (failure instanceof ApiError && failure.code === 'challenge_failed') showChallengeError(message);
    else error.value = message;
    busy.value = false;
    buttonLabel.value = '';
    await nextTick();
    passwordField.value?.focus();
    passwordField.value?.select();
  }
}
</script>

<template>
  <div
    class="oa-auth"
    :class="[
      { 'has-login-bg': !!loginBg },
      `position-${site.auth_card_position || 'center'}`,
    ]"
    :style="loginBgUrl ? { backgroundImage: `url(${loginBgUrl})` } : undefined"
  >
    <OaBackdrop v-if="loginBgFrame" :key="loginBgFrame" :url="loginBgFrame" />
    <!-- The instance's standing notice, for somebody who has not signed in
         either: this is the first page most of them see. -->
    <HomeNotice floating />
    <form ref="formEl" class="oa-auth-card" novalidate @submit.prevent="stage === 'code' ? onCode() : onSubmit()">
      <div class="oa-auth-content">
        <div class="oa-auth-brand">
          <img v-if="site.logo_url" :src="site.logo_url" class="oa-auth-brand-logo" alt="">
          <span v-else class="oa-auth-mark"><IconSpark :size="15" /></span>
          <span>{{ site.name }}</span>
        </div>

        <template v-if="stage === 'code'">
          <h1 class="oa-auth-title">{{ t('twoFactorSignInTitle') }}</h1>
          <p class="oa-auth-sub">
            {{ recoveryMode ? t('twoFactorSignInRecoveryBody') : t('twoFactorSignInBody') }}
          </p>
          <div class="oa-auth-form">
            <OaField :label="recoveryMode ? t('twoFactorRecoveryLabel') : t('twoFactorCodeLabel')">
              <input
                ref="codeField"
                class="oa-2fa-code"
                :value="code"
                type="text"
                :inputmode="recoveryMode ? 'text' : 'numeric'"
                :autocomplete="recoveryMode ? 'off' : 'one-time-code'"
                spellcheck="false"
                :maxlength="recoveryMode ? 16 : TWO_FACTOR_DIGITS + 1"
                :placeholder="recoveryMode ? 'xxxxx-xxxxx' : '000000'"
                @input="onCodeInput"
              >
            </OaField>
            <label v-if="rememberDays > 0" class="oa-checkbox-field">
              <input v-model="remember" type="checkbox">
              <span>{{ t('twoFactorRemember', { days: rememberDays }) }}</span>
            </label>
            <p class="oa-auth-error" role="alert" :hidden="!error">{{ error }}</p>
            <button
              type="submit"
              class="oa-btn primary oa-btn-block"
              :disabled="busy || !code.trim()"
              :data-busy="busy ? 'true' : undefined"
            >
              {{ busy ? t('twoFactorVerifying') : t('twoFactorVerify') }}
            </button>
          </div>
          <p class="oa-auth-switch">
            <button type="button" @click="toggleRecovery">
              {{ recoveryMode ? t('twoFactorUseApp') : t('twoFactorUseRecovery') }}
            </button>
            <span> · </span>
            <button type="button" @click="startOver">{{ t('twoFactorOtherAccount') }}</button>
          </p>
          <p v-if="recoveryMode" class="oa-auth-note">{{ t('twoFactorLostHelp') }}</p>
        </template>

        <template v-else>
          <h1 class="oa-auth-title">
            {{ setup ? t('firstAccountTitle') : registering ? t('createAccountTitle') : t('welcomeBack') }}
          </h1>
          <p class="oa-auth-sub">
            {{
              setup
                ? t('firstAccountBody')
                : registering && thirdPartyOnlySignup
                  ? t('oauthThirdPartyOnlyNotice')
                  : registering
                    ? t('createAccountBody')
                    : t('welcomeBackBody')
            }}
          </p>

          <OaLegalDocuments v-if="registering && thirdPartyOnlySignup && legalDocuments.length" v-model="legalAccepted" :documents="legalDocuments" readonly />

          <div v-if="registering && thirdPartyOnlySignup" class="oa-auth-form">
            <OaTurnstile
              v-if="guarded"
              ref="turnstile"
              :site-key="site.turnstile_site_key ?? ''"
              @solved="onTurnstileSolved"
            />
            <p class="oa-auth-error" role="alert" :hidden="!error">{{ error }}</p>
            <div class="oa-auth-providers">
              <a
                v-for="provider in providers"
                :key="provider.id"
                class="oa-btn primary oa-btn-block oa-auth-provider"
                :href="signInURL(provider.id, { next: safeNext(route.query['next']), register: true })"
                @click="onProviderClick($event, provider.id)"
              >
                <component :is="providerMark(provider.id)" :size="15" />
                <span>{{ t('continueWith', { provider: provider.name }) }}</span>
              </a>
            </div>
          </div>

          <div v-else class="oa-auth-form">
            <OaField :label="identityLabel">
              <input
                ref="identifierField"
                v-model="identifier"
                type="text"
                spellcheck="false"
                :placeholder="identityLabel"
                autocomplete="username"
                maxlength="254"
              >
            </OaField>

            <!-- The label carries whether it is optional; the hint carries which
                 addresses will be taken. Both are things you want before typing,
                 not after submitting. -->
            <OaField
              v-if="registering"
              :label="emailRequired ? t('email') : t('emailOptional')"
              :hint="emailHint"
            >
              <input
                v-model="email"
                type="email"
                spellcheck="false"
                :placeholder="domains.length ? `you@${domains[0]}` : 'you@example.com'"
                autocomplete="email"
                maxlength="254"
                :required="emailRequired"
              >
            </OaField>

            <OaAccountFields v-if="registering" v-model="fields" :plan="fieldPlan" />

            <!-- Required in invite-only mode; otherwise a collapsed link, so a
                 field almost nobody fills in does not sit open on every visit. -->
            <p v-if="registering && inviteMode === 'open' && !inviteOpen" class="oa-auth-switch">
              <button type="button" @click="inviteOpen = true">{{ t('haveInviteCode') }}</button>
            </p>
            <OaField v-if="inviteVisible" :label="inviteMode === 'invite' ? t('inviteCodeLabel') : t('inviteCodeOptionalLabel')">
              <input
                v-model="inviteCode"
                type="text"
                spellcheck="false"
                :placeholder="t('inviteCodePlaceholder')"
                autocomplete="off"
                maxlength="32"
                :required="inviteMode === 'invite'"
              >
            </OaField>

            <OaLegalDocuments v-if="registering && legalDocuments.length" v-model="legalAccepted" :documents="legalDocuments" />

            <OaField :label="t('password')">
              <input
                ref="passwordField"
                v-model="password"
                type="password"
                spellcheck="false"
                :placeholder="registering ? t('passwordHint') : t('password')"
                :autocomplete="registering ? 'new-password' : 'current-password'"
                maxlength="256"
              >
            </OaField>

            <OaTurnstile
              v-if="guarded"
              ref="turnstile"
              :site-key="site.turnstile_site_key ?? ''"
              @solved="onTurnstileSolved"
            />

            <p class="oa-auth-error" role="alert" :hidden="!error">{{ error }}</p>

            <button
              type="submit"
              class="oa-btn primary oa-btn-block"
              :disabled="busy"
              :data-busy="busy ? 'true' : undefined"
            >
              {{ buttonLabel || (registering ? t('createAccount') : t('signIn')) }}
            </button>

            <!-- Links rather than buttons, because each one is a navigation to
                 somebody else's site: the server answers with a redirect, which a
                 fetch could not follow anywhere useful. -->
            <template v-if="providers.length">
              <p class="oa-auth-or"><span>{{ t('orContinueWith') }}</span></p>
              <div class="oa-auth-providers">
                <a
                  v-for="provider in providers"
                  :key="provider.id"
                  class="oa-btn oa-btn-block oa-auth-provider"
                  :href="signInURL(provider.id, { next: safeNext(route.query['next']), register: registering })"
                  @click="onProviderClick($event, provider.id)"
                >
                  <component :is="providerMark(provider.id)" :size="15" />
                  <span>{{ t('continueWith', { provider: provider.name }) }}</span>
                </a>
              </div>
            </template>
          </div>

          <p v-if="!setup" class="oa-auth-switch">
            <template v-if="registering">
              <span>{{ t('haveAccount') }}</span>
              <button type="button" @click="switchMode('/login')">{{ t('signIn') }}</button>
            </template>
            <template v-else-if="site.registration_enabled || thirdPartyOnlySignup">
              <span>{{ t('noAccount') }}</span>
              <button type="button" @click="switchMode('/register')">{{ t('createOne') }}</button>
            </template>
            <template v-else>{{ t('registrationClosed') }}</template>
          </p>

          <p v-if="site.description" class="oa-auth-note">{{ site.description }}</p>
          <p v-if="disclosures.length" class="oa-auth-note">
            <template v-for="(item, idx) in disclosures" :key="`${idx}:${item.text}`">
              <span v-if="idx > 0"> · </span>
              <a
                v-if="item.href"
                :href="item.href"
                :target="/^https?:/i.test(item.href) ? '_blank' : undefined"
                :rel="/^https?:/i.test(item.href) ? 'noopener noreferrer' : undefined"
              >{{ item.text }}</a>
              <span v-else>{{ item.text }}</span>
            </template>
          </p>
        </template>
      </div>
    </form>
  </div>

  <!-- The theme toggle belongs here too: the sign-in page is the first thing
       a new user sees, and being stuck in the wrong scheme until they have an
       account would be an odd first impression. -->
  <div class="oa-auth-corner">
    <OaThemeToggle />
  </div>
</template>
