// Entra ID sign-in: MSAL acquires an ID token by redirect, and every API call
// carries it as a bearer token.
//
// Everything is driven by VITE_* config so a deployment can point at its own
// tenant without a rebuild of the source — only the bundle's env at build time.
// With VITE_ENABLE_SSO unset the app runs unauthenticated and the backend
// attributes requests to its --dev-user, which keeps a laptop usable without a
// tenant.

import {
  PublicClientApplication,
  AuthError,
  CacheLookupPolicy,
  InteractionRequiredAuthError,
  type AccountInfo,
  type AuthenticationResult,
  type Configuration,
  type IdTokenClaims,
} from '@azure/msal-browser'

export const ssoEnabled = import.meta.env.VITE_ENABLE_SSO === 'true'

const clientId = import.meta.env.VITE_AZURE_CLIENT_ID ?? ''
const authority = import.meta.env.VITE_AZURE_AUTHORITY ?? ''

export const msalConfig: Configuration = {
  auth: {
    clientId,
    authority,
    redirectUri: window.location.origin,
  },
  cache: {
    // sessionStorage rather than localStorage: the token dies with the tab, so a
    // shared machine does not leave a signed-in session behind. It costs a silent
    // re-acquire when a new tab opens, which is cheap.
    cacheLocation: 'sessionStorage',
  },
}

// The backend validates an ID token, so that is what we request. Asking for an
// access token would yield one whose audience is Graph, which the API would
// reject.
const tokenRequest = { scopes: ['openid', 'profile', 'email'] }

// Built on first use rather than at module load. Constructing it eagerly means
// an unconfigured deployment (no client id, no authority) runs MSAL's config
// validation during import, and anything it throws there escapes before React
// mounts — which renders as a blank page with no visible error.
let instance: PublicClientApplication | null = null

function getInstance(): PublicClientApplication {
  if (!instance) {
    instance = new PublicClientApplication(msalConfig)
  }
  return instance
}

let initialised: Promise<void> | null = null

// MSAL v3 requires initialize() before any other call, and handleRedirectPromise
// must run before we ask for an account or the redirect response is dropped.
export function initAuth(): Promise<void> {
  if (!ssoEnabled) return Promise.resolve()
  if (!initialised) {
    const msal = getInstance()
    initialised = msal
      .initialize()
      .then(() => msal.handleRedirectPromise())
      .then((result) => {
        if (result?.account) msal.setActiveAccount(result.account)
        else {
          const [first] = msal.getAllAccounts()
          if (first) msal.setActiveAccount(first)
        }
      })
  }
  return initialised
}

export function activeAccount(): AccountInfo | null {
  return ssoEnabled ? getInstance().getActiveAccount() : null
}

let redirecting: Promise<void> | null = null

// signIn sends the browser to Entra. Concurrent callers share one redirect: a
// second loginRedirect while the first is navigating fails with
// interaction_in_progress, which would surface as an error just before the page
// unloads. A redirect that never navigates rejects after MSAL's timeout, and the
// next call then tries afresh.
export function signIn(): Promise<void> {
  redirecting ??= getInstance()
    .loginRedirect(tokenRequest)
    .finally(() => {
      redirecting = null
    })
  return redirecting
}

export function signOut(): Promise<void> {
  return getInstance().logoutRedirect()
}

// The server checks exp with no leeway, so a token is renewed while it still has
// this long to run: enough for a request in flight and a few minutes of clock
// disagreement. VITE_TOKEN_RENEWAL_OFFSET_SECONDS sets it at build time; the
// default is the margin MSAL allows access tokens.
const DEFAULT_RENEWAL_OFFSET_SECONDS = 300

// At or past the ID token's one-hour lifetime every token would look due for
// renewal, so a configured offset is capped at half of it.
const MAX_RENEWAL_OFFSET_SECONDS = 1800

export const tokenRenewalOffsetSeconds = renewalOffset(import.meta.env.VITE_TOKEN_RENEWAL_OFFSET_SECONDS)
const RENEW_MARGIN_MS = tokenRenewalOffsetSeconds * 1000

// renewalOffset reads the configured offset: a whole number of seconds up to the
// cap. Anything else, unset included, gets the default.
function renewalOffset(raw: string | undefined): number {
  const value = raw?.trim() ?? ''
  if (!/^\d+$/.test(value)) return DEFAULT_RENEWAL_OFFSET_SECONDS
  const seconds = Number(value)
  return seconds <= MAX_RENEWAL_OFFSET_SECONDS ? seconds : DEFAULT_RENEWAL_OFFSET_SECONDS
}

// A token Entra minted this recently is not renewed again when the server refuses
// it. The refusal is then about the server (its configuration or its clock), and
// renewing on every request would only hammer Entra's token endpoint.
const JUST_MINTED_MS = 60_000

// MSAL's network calls have no timeout, and every token lookup waits behind the
// one in flight, so a stalled refresh would hold up every request. It is given up
// after this long instead.
const ACQUIRE_TIMEOUT_MS = 15_000

function withTimeout<T>(p: Promise<T>, ms: number): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined
  const expired = new Promise<never>((_, reject) => {
    timer = setTimeout(() => reject(new Error('token renewal timed out')), ms)
  })
  return Promise.race([p, expired]).finally(() => clearTimeout(timer))
}

let minted: { token: string; at: number } | null = null

// Whether this browser's clock can judge an ID token's exp. A token Entra has
// just minted has about an hour to run; if even that looks expired, the clock is
// wrong, and expiry is left to the server's 401 rather than renewed on every call.
let clockTrusted = true

// MSAL calls run one at a time. MSAL merges concurrent identical requests on a key
// that ignores forceRefresh, so a forced refresh overlapping a plain lookup could
// be handed the plain lookup's stale token. In turn, callers queued behind a
// refresh read MSAL's updated cache instead of refreshing again.
let queue: Promise<unknown> = Promise.resolve()

function serially<T>(task: () => Promise<T>): Promise<T> {
  const run = queue.then(task)
  queue = run.catch(() => undefined)
  return run
}

// getIdToken returns an ID token with at least RENEW_MARGIN_MS to run by this
// browser's clock, or null when SSO is off. It is renewed silently when needed;
// a redirect is the fallback only when Entra wants the user, and that navigates
// away and therefore never returns.
export function getIdToken(): Promise<string | null> {
  return idToken()
}

// renewIdToken is for a token the server refused: it returns a different one, or
// null when none can be had without the user.
export function renewIdToken(rejected: string): Promise<string | null> {
  return idToken(rejected)
}

async function idToken(rejected?: string): Promise<string | null> {
  if (!ssoEnabled) return null
  await initAuth()

  const account = getInstance().getActiveAccount()
  if (!account) {
    await signIn()
    return null
  }
  try {
    return await serially(() => withTimeout(acquire(account, rejected), ACQUIRE_TIMEOUT_MS))
  } catch (err) {
    // Only Entra asking for the user justifies a redirect; anything else is a real
    // error and must not silently bounce them through a login.
    if (!needsInteraction(err)) throw err
    await signIn()
    return null
  }
}

async function acquire(account: AccountInfo, rejected?: string): Promise<string | null> {
  const last = minted
  if (rejected && last?.token === rejected && Date.now() - last.at < JUST_MINTED_MS) return null

  let res = await silent(account, false)
  // MSAL judges its cache by the access token alone and hands back the cached ID
  // token as it is. Entra ID tokens last an hour and access tokens 60-90 minutes,
  // so the cached ID token can already have expired. forceRefresh redeems the
  // refresh token for a new pair, with no UI.
  if (!res.idToken || res.idToken === rejected || (clockTrusted && msLeft(res) <= RENEW_MARGIN_MS)) {
    res = await silent(account, true)
  }
  if (!res.idToken) throw new Error('Entra returned no ID token')
  return res.idToken
}

async function silent(account: AccountInfo, forceRefresh: boolean): Promise<AuthenticationResult> {
  const res = await getInstance().acquireTokenSilent({
    ...tokenRequest,
    account,
    forceRefresh,
    // Cache, then refresh token, and no further. The default goes on to a hidden
    // iframe, which in MSAL 5 waits for a redirect-bridge page this app does not
    // serve: it could only stall for ten seconds and fail with timed_out, instead
    // of the interaction-required error that sends the user to sign in.
    cacheLookupPolicy: CacheLookupPolicy.AccessTokenAndRefreshToken,
  })
  if (!res.fromCache && res.idToken) {
    minted = { token: res.idToken, at: Date.now() }
    clockTrusted = msLeft(res) > RENEW_MARGIN_MS
  }
  return res
}

// msLeft is how long the response's ID token has to run by this browser's clock.
// A token without an exp counts as expired.
function msLeft(res: AuthenticationResult): number {
  const { exp } = res.idTokenClaims as IdTokenClaims
  return typeof exp === 'number' ? exp * 1000 - Date.now() : 0
}

// invalid_grant is a refresh token Entra will no longer redeem: the case MSAL's
// default would have handed to the iframe ruled out above.
function needsInteraction(err: unknown): boolean {
  return (
    err instanceof InteractionRequiredAuthError ||
    (err instanceof AuthError && err.errorCode === 'invalid_grant')
  )
}
