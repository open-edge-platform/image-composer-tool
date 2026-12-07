// @vitest-environment happy-dom

// getIdToken against a scripted MSAL. MSAL's silent lookup judges its cache by
// the access token alone and hands back the cached ID token as it is, so about an
// hour after sign-in it served an expired one: every API call came back 401
// ("invalid or expired token") and a build left running in an idle tab was shown
// as failed. These tests pin the renewal that fixes that.
//
// A separate file from msal.test.ts, whose checks need the real MSAL module.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { CacheLookupPolicy } from '@azure/msal-browser'

type Req = { forceRefresh?: boolean; cacheLookupPolicy?: number }
type Result = { idToken: string; idTokenClaims: { exp?: number }; fromCache: boolean }

const msal = vi.hoisted(() => {
  class AuthError extends Error {
    errorCode: string
    constructor(errorCode: string) {
      super(errorCode)
      this.errorCode = errorCode
    }
  }
  class InteractionRequiredAuthError extends AuthError {}
  return {
    AuthError,
    InteractionRequiredAuthError,
    accounts: [] as object[],
    active: null as object | null,
    acquireTokenSilent: vi.fn<(req: Req) => Promise<Result>>(),
    loginRedirect: vi.fn<() => Promise<void>>(),
  }
})

vi.mock('@azure/msal-browser', () => ({
  AuthError: msal.AuthError,
  InteractionRequiredAuthError: msal.InteractionRequiredAuthError,
  CacheLookupPolicy: {
    Default: 0,
    AccessToken: 1,
    AccessTokenAndRefreshToken: 2,
    RefreshToken: 3,
    RefreshTokenAndNetwork: 4,
    Skip: 5,
  },
  PublicClientApplication: class {
    initialize() {
      return Promise.resolve()
    }
    handleRedirectPromise() {
      return Promise.resolve(null)
    }
    getAllAccounts() {
      return msal.accounts
    }
    setActiveAccount(account: object | null) {
      msal.active = account
    }
    getActiveAccount() {
      return msal.active
    }
    acquireTokenSilent(req: Req) {
      return msal.acquireTokenSilent(req)
    }
    loginRedirect() {
      return msal.loginRedirect()
    }
    logoutRedirect() {
      return Promise.resolve()
    }
  },
}))

// issued is a token response whose ID token has secondsLeft to run.
function issued(idToken: string, secondsLeft: number): Result {
  return { idToken, idTokenClaims: { exp: Math.floor(Date.now() / 1000) + secondsLeft }, fromCache: true }
}

// entra scripts MSAL's cache: a plain lookup returns what is cached, a forced
// refresh mints the next token and caches it. Each call yields first, so calls
// that overlapped would show up as more than one in flight.
function entra(cached: Result, mint: (n: number) => Result) {
  const calls: Req[] = []
  let inFlight = 0
  let maxInFlight = 0
  let minted = 0
  msal.acquireTokenSilent.mockImplementation(async (req) => {
    calls.push(req)
    maxInFlight = Math.max(maxInFlight, ++inFlight)
    await new Promise((r) => setTimeout(r, 0))
    inFlight--
    if (req.forceRefresh) {
      cached = { ...mint(++minted), fromCache: false }
      return cached
    }
    return { ...cached, fromCache: true }
  })
  return {
    calls,
    forced: () => calls.filter((c) => c.forceRefresh).length,
    maxInFlight: () => maxInFlight,
  }
}

let mod: typeof import('./msal')

beforeEach(async () => {
  // The module keeps its MSAL instance and renewal state at module level, so each
  // test loads a fresh copy.
  vi.resetModules()
  vi.stubEnv('VITE_ENABLE_SSO', 'true')
  msal.accounts = [{ homeAccountId: 'home', username: 'user@example.com' }]
  msal.active = null
  msal.acquireTokenSilent.mockReset()
  msal.loginRedirect.mockReset()
  // A redirect that navigates away never settles.
  msal.loginRedirect.mockImplementation(() => new Promise(() => {}))
  mod = await import('./msal')
})

afterEach(() => {
  vi.unstubAllEnvs()
  vi.useRealTimers()
})

describe('getIdToken', () => {
  it('returns a cached token with time to run, without a refresh', async () => {
    const e = entra(issued('t1', 3600), (n) => issued(`fresh-${n}`, 3600))
    await expect(mod.getIdToken()).resolves.toBe('t1')
    expect(e.calls).toHaveLength(1)
    expect(e.calls[0]?.forceRefresh).toBeFalsy()
    // Never the default policy: its hidden-iframe fallback can only time out here.
    expect(e.calls[0]?.cacheLookupPolicy).toBe(CacheLookupPolicy.AccessTokenAndRefreshToken)
  })

  it('renews a cached ID token that has already expired', async () => {
    const e = entra(issued('stale', -60), (n) => issued(`fresh-${n}`, 3600))
    await expect(mod.getIdToken()).resolves.toBe('fresh-1')
    expect(e.forced()).toBe(1)
    expect(e.calls[1]?.cacheLookupPolicy).toBe(CacheLookupPolicy.AccessTokenAndRefreshToken)
  })

  it('renews a token about to expire, since the server allows no leeway', async () => {
    const e = entra(issued('closing', 120), (n) => issued(`fresh-${n}`, 3600))
    await expect(mod.getIdToken()).resolves.toBe('fresh-1')
    expect(e.forced()).toBe(1)
  })

  it('renews when MSAL has no ID token to return', async () => {
    const e = entra({ idToken: '', idTokenClaims: {}, fromCache: true }, (n) => issued(`fresh-${n}`, 3600))
    await expect(mod.getIdToken()).resolves.toBe('fresh-1')
    expect(e.forced()).toBe(1)
  })

  it('gives concurrent callers one refresh, with one MSAL call at a time', async () => {
    const e = entra(issued('stale', -60), (n) => issued(`fresh-${n}`, 3600))
    await expect(Promise.all([mod.getIdToken(), mod.getIdToken(), mod.getIdToken()])).resolves.toEqual([
      'fresh-1',
      'fresh-1',
      'fresh-1',
    ])
    expect(e.forced()).toBe(1)
    expect(e.maxInFlight()).toBe(1)
  })

  it('does not refresh on every call when the clock makes even new tokens look expired', async () => {
    const e = entra(issued('stale', -60), (n) => issued(`minted-${n}`, -600))
    await expect(mod.getIdToken()).resolves.toBe('minted-1')
    await expect(mod.getIdToken()).resolves.toBe('minted-1')
    await expect(mod.getIdToken()).resolves.toBe('minted-1')
    expect(e.forced()).toBe(1)
  })

  it('signs in when there is no account', async () => {
    msal.accounts = []
    void mod.getIdToken()
    await vi.waitFor(() => expect(msal.loginRedirect).toHaveBeenCalledTimes(1))
    expect(msal.acquireTokenSilent).not.toHaveBeenCalled()
  })
})

describe('renewIdToken', () => {
  it('forces a refresh when MSAL still holds the token the server refused', async () => {
    const e = entra(issued('t1', 3600), (n) => issued(`t${n + 1}`, 3600))
    await expect(mod.renewIdToken('t1')).resolves.toBe('t2')
    expect(e.forced()).toBe(1)
  })

  it('takes a newer token MSAL already holds', async () => {
    const e = entra(issued('t2', 3600), (n) => issued(`t${n + 2}`, 3600))
    await expect(mod.renewIdToken('t1')).resolves.toBe('t2')
    expect(e.forced()).toBe(0)
  })

  it('shares one refresh among concurrent renewals of the same token', async () => {
    const e = entra(issued('t1', 3600), (n) => issued(`t${n + 1}`, 3600))
    await expect(
      Promise.all([mod.renewIdToken('t1'), mod.renewIdToken('t1'), mod.renewIdToken('t1')]),
    ).resolves.toEqual(['t2', 't2', 't2'])
    expect(e.forced()).toBe(1)
  })

  it('does not renew a token Entra minted moments ago', async () => {
    vi.useFakeTimers({ toFake: ['Date'] })
    const e = entra(issued('stale', -60), (n) => issued(`minted-${n}`, 3600))
    await expect(mod.getIdToken()).resolves.toBe('minted-1')

    // Refused straight after minting: the server's problem, not the token's.
    await expect(mod.renewIdToken('minted-1')).resolves.toBeNull()
    expect(e.forced()).toBe(1)

    vi.setSystemTime(Date.now() + 61_000)
    await expect(mod.renewIdToken('minted-1')).resolves.toBe('minted-2')
    expect(e.forced()).toBe(2)
  })
})

describe('when Entra wants the user', () => {
  it('redirects once for concurrent callers', async () => {
    msal.acquireTokenSilent.mockRejectedValue(new msal.InteractionRequiredAuthError('refresh_token_expired'))
    void mod.getIdToken()
    void mod.getIdToken()
    void mod.renewIdToken('t1')
    await vi.waitFor(() => expect(msal.loginRedirect).toHaveBeenCalledTimes(1))
    await new Promise((r) => setTimeout(r, 10))
    expect(msal.loginRedirect).toHaveBeenCalledTimes(1)
  })

  it('treats a refresh token Entra will not redeem as needing the user', async () => {
    msal.acquireTokenSilent.mockRejectedValue(new msal.AuthError('invalid_grant'))
    void mod.getIdToken()
    await vi.waitFor(() => expect(msal.loginRedirect).toHaveBeenCalledTimes(1))
  })

  it('rethrows any other failure, and the next call still works', async () => {
    msal.acquireTokenSilent.mockRejectedValueOnce(new msal.AuthError('no_network_connectivity'))
    await expect(mod.getIdToken()).rejects.toMatchObject({ errorCode: 'no_network_connectivity' })
    expect(msal.loginRedirect).not.toHaveBeenCalled()

    entra(issued('t1', 3600), (n) => issued(`fresh-${n}`, 3600))
    await expect(mod.getIdToken()).resolves.toBe('t1')
  })

  it('gives up on a lookup that stalls, so later calls are not held up', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    msal.acquireTokenSilent.mockImplementationOnce(() => new Promise(() => {}))
    const stalled = mod.getIdToken().catch((e: unknown) => e)
    await vi.waitFor(() => expect(msal.acquireTokenSilent).toHaveBeenCalledTimes(1))
    await vi.advanceTimersByTimeAsync(15_000)
    expect(await stalled).toMatchObject({ message: 'token renewal timed out' })

    vi.useRealTimers()
    entra(issued('t1', 3600), (n) => issued(`fresh-${n}`, 3600))
    await expect(mod.getIdToken()).resolves.toBe('t1')
  })

  it('lets a redirect that never navigated be tried again', async () => {
    msal.acquireTokenSilent.mockRejectedValue(new msal.InteractionRequiredAuthError('no_tokens_found'))
    msal.loginRedirect.mockRejectedValueOnce(new msal.AuthError('timed_out'))
    await expect(mod.getIdToken()).rejects.toMatchObject({ errorCode: 'timed_out' })

    void mod.getIdToken()
    await vi.waitFor(() => expect(msal.loginRedirect).toHaveBeenCalledTimes(2))
  })
})

describe('the renewal offset', () => {
  // The offset is read once, when the module loads, so each case loads it afresh.
  async function load(offset: string) {
    vi.resetModules()
    vi.stubEnv('VITE_TOKEN_RENEWAL_OFFSET_SECONDS', offset)
    mod = await import('./msal')
  }

  it('defaults to five minutes, leaving a token with ten minutes to run alone', async () => {
    expect(mod.tokenRenewalOffsetSeconds).toBe(300)
    const e = entra(issued('t1', 600), (n) => issued(`fresh-${n}`, 3600))
    await expect(mod.getIdToken()).resolves.toBe('t1')
    expect(e.forced()).toBe(0)
  })

  it('is read from VITE_TOKEN_RENEWAL_OFFSET_SECONDS', async () => {
    await load('900')
    expect(mod.tokenRenewalOffsetSeconds).toBe(900)
    const e = entra(issued('t1', 600), (n) => issued(`fresh-${n}`, 3600))
    await expect(mod.getIdToken()).resolves.toBe('fresh-1')
    expect(e.forced()).toBe(1)
  })

  it('accepts zero, which renews a token only once it has expired', async () => {
    await load('0')
    expect(mod.tokenRenewalOffsetSeconds).toBe(0)
    const e = entra(issued('t1', 30), (n) => issued(`fresh-${n}`, 3600))
    await expect(mod.getIdToken()).resolves.toBe('t1')
    expect(e.forced()).toBe(0)
  })

  it.each(['', ' ', 'soon', '-5', '12.5', '1e3', '1801', '7200'])(
    'falls back to the default for %j',
    async (raw) => {
      await load(raw)
      expect(mod.tokenRenewalOffsetSeconds).toBe(300)
    },
  )
})
