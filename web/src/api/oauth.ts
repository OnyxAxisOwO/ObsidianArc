import type { LegalDocument, PoWSolution } from './auth';
import { api } from './client';

// Signing in with an account somebody already holds at GitHub or Google.
//
// The sign-in itself is a navigation: the browser leaves for the provider and
// comes back to a callback that sets the session cookie. What this module has
// is the address to leave for (or, when a one-use token rides along, the
// request that answers with it), and the calls the settings screen makes about
// connections that already exist.

/** One provider account linked to this account. */
export interface OAuthConnection {
  provider: string;
  /** What the provider calls the person, as of their last sign-in. */
  login: string;
  email: string;
  created_at: number;
  last_login_at: number;
}

/** A provider this build knows, and whether this server offers it. */
export interface OAuthProvider {
  id: string;
  name: string;
  enabled: boolean;
}

interface OAuthConnections {
  connections: OAuthConnection[];
  providers: OAuthProvider[];
  /**
   * Whether this account also has a password. It decides two things on the
   * screen: whether the password box says "set" or "change", and whether the
   * last connection may be removed.
   */
  has_password: boolean;
}

/**
 * Where a sign-in button goes.
 *
 * A URL rather than a fetch: the response is a redirect to somebody else's
 * site, which is a navigation the browser has to make itself. `next` is where to
 * land afterwards, and the server keeps it to a path of this site whatever is
 * passed. Adding a connection to an account is not a navigation of this kind, and
 * is started by connectProvider instead.
 *
 * `pow` is the proof of work a sign-up from the register page has solved. It
 * rides on this request because the request is the browser's own navigation to
 * the server, the one place a sign-up's answer can be carried; the provider's
 * redirect back carries nothing the browser solved.
 */
export function signInURL(
  provider: string,
  options: {
    next?: string;
    turnstile?: string;
    pow?: PoWSolution;
    register?: boolean;
  } = {},
): string {
  const query = new URLSearchParams();
  if (options.next) query.set('next', options.next);
  if (options.turnstile) query.set('turnstile', options.turnstile);
  if (options.pow) query.set('pow', JSON.stringify(options.pow));
  if (options.register) query.set('register', '1');
  const suffix = query.toString();
  return `/api/auth/oauth/start/${encodeURIComponent(provider)}${suffix ? `?${suffix}` : ''}`;
}

/**
 * Starts a sign-in as a request rather than a navigation to signInURL, and
 * then leaves for the address the server answers with.
 *
 * Used when the request carries a challenge token or a proof of work: both
 * are one-use, but in an address they land in proxy logs, the browser's
 * history and the Referer the provider's page is sent, so they travel in the
 * body. Not as a form post: the shell's CSP says form-action 'self', and
 * Chrome holds every redirect of a form's navigation to it, so a form whose
 * answer redirects to the provider never leaves the page. The navigation made
 * here is the page's own, which form-action does not govern. A refusal at the
 * door is an address too (back to this page, with the reason), so the page is
 * left the same way whatever the door said. The plain link stays for a
 * sign-in that carries neither.
 */
export async function startSignIn(
  provider: string,
  options: {
    next?: string;
    turnstile?: string;
    pow?: PoWSolution;
    register?: boolean;
  } = {},
): Promise<void> {
  const { redirect } = await api.post<{ redirect: string }>(
    `/api/auth/oauth/start/${encodeURIComponent(provider)}`,
    {
      ...(options.next ? { next: options.next } : {}),
      ...(options.turnstile ? { turnstile: options.turnstile } : {}),
      ...(options.pow ? { pow: options.pow } : {}),
      ...(options.register ? { register: true } : {}),
    },
  );
  window.location.assign(redirect);
}

/**
 * Starts connecting a provider to this account, and answers with the address the
 * browser has to leave for: the provider's consent screen, which comes back to
 * this site when it is done.
 *
 * A request rather than a link, because the account has to prove itself first. An
 * account with a password is asked for it: the server answers password_required
 * until it is given, and current_password_wrong for a wrong one. An account with no
 * password has to have signed in just now, and answers reauth_required when it has
 * not. Nothing is connected by this call; the callback does that, and only for the
 * browser that asked.
 */
export function connectProvider(
  provider: string,
  options: { password?: string; next?: string } = {},
): Promise<{ redirect: string }> {
  return api.post<{ redirect: string }>(`/api/auth/oauth/connections/${encodeURIComponent(provider)}`, {
    password: options.password ?? '',
    next: options.next ?? '',
  });
}

/**
 * A sign-in that stopped to ask something.
 *
 * The provider has said who this is; what is missing is a plugin's account
 * field or an address it could not supply. Nothing exists on the server yet — the identity
 * is held in a signed cookie, and the account is opened by completeSignup.
 */
export interface PendingSignup {
  legal_documents?: LegalDocument[];
  provider: string;
  provider_name: string;
  /** What the provider calls them, so the form can say whose sign-in this is. */
  login: string;
  suggested_username?: string;
  /**
   * Account fields the provider has already answered — a subject a plugin
   * bound to a field, verified before it vouched. Prefilled, still confirmed
   * by hand.
   */
  fields?: Record<string, string>;
  /** Only ever an address the provider proved. Empty otherwise. */
  email: string;
  /** fields: the keys of required plugin fields. */
  needs: { fields?: string[]; email: boolean; invite?: boolean };
  needs_password?: boolean;
  password_required?: boolean;
  username_required?: boolean;
  email_domains: string[];
  /** Whether a typed address will be sent a confirmation link. */
  verify_email: boolean;
}

export function fetchPendingSignup(): Promise<PendingSignup> {
  return api.get<PendingSignup>('/api/auth/oauth/signup');
}

/** Opens the account, and answers with where to go next. */
export function completeSignup(
  details: { legalAccepted?: Record<string, boolean>; username?: string; password?: string; fields?: Record<string, string>; email?: string; inviteCode?: string },
): Promise<{ redirect: string }> {
  return api.post<{ redirect: string }>('/api/auth/oauth/signup', {
    legal_accepted: details.legalAccepted ?? {},
    username: details.username ?? '',
    password: details.password ?? '',
    ...(details.fields && Object.keys(details.fields).length ? { fields: details.fields } : {}),
    email: details.email ?? '',
    invite_code: details.inviteCode ?? '',
  });
}

export function fetchConnections(): Promise<OAuthConnections> {
  return api.get<OAuthConnections>('/api/auth/oauth/connections');
}

export function disconnectProvider(provider: string, password?: string): Promise<void> {
  return api.delete<void>(
    `/api/auth/oauth/connections/${encodeURIComponent(provider)}`,
    password ? { body: { password } } : undefined,
  );
}
