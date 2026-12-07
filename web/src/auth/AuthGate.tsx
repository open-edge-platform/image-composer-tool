// Gates the app behind sign-in and exposes the current user.
//
// The gate is the server's answer to GET /me, not MSAL's local cache: MSAL
// holding an account only means a token was issued at some point, which says
// nothing about whether this API accepts it. Asking the server also means the
// SSO-off path needs no special case — the backend reports its development
// identity and the app renders normally.

import { createContext, useContext, useEffect, useState, type ReactNode } from 'react'
import { api, isUnauthenticated, type CurrentUser } from '../api/client'
import { initAuth, signIn, signOut, ssoEnabled } from './msal'

// With the diagnostic on, a failed sign-in must not bounce straight to Entra:
// the redirect happens in milliseconds and takes the diagnostic with it, which
// is precisely when it needs to stay on screen.
const holdForDebug = import.meta.env.VITE_DEBUG_AUTH === 'true'

// Entra's sign-in page refuses to be framed (X-Frame-Options: DENY) and MSAL
// refuses to start a redirect from inside a frame (redirect_in_iframe), so an
// embedded viewer — VS Code's Simple Browser, an <iframe> in a portal — can never
// complete sign-in. Better to say so, with the address to open properly, than to
// show MSAL's error code or a blank page.
const framed = window.self !== window.top

// Set when the gate sends the browser to sign in after a 401. A server that keeps
// refusing freshly issued tokens (a wrong audience, say) then gets the error
// screen on the way back rather than an endless redirect loop.
const AUTO_SIGN_IN_KEY = 'ict.auth.autoSignInAt'
const AUTO_SIGN_IN_WINDOW_MS = 5 * 60_000

// mayAutoSignIn claims the one automatic sign-in allowed per window. Without
// storage it declines, because the loop guard could not work.
function mayAutoSignIn(): boolean {
  try {
    const last = Number(sessionStorage.getItem(AUTO_SIGN_IN_KEY))
    if (last && Date.now() - last < AUTO_SIGN_IN_WINDOW_MS) return false
    sessionStorage.setItem(AUTO_SIGN_IN_KEY, String(Date.now()))
    return true
  } catch {
    return false
  }
}

function forgetAutoSignIn() {
  try {
    sessionStorage.removeItem(AUTO_SIGN_IN_KEY)
  } catch {
    /* nothing to forget */
  }
}

type AuthState = {
  user: CurrentUser | null
  signOut: () => void
}

const Ctx = createContext<AuthState>({ user: null, signOut: () => {} })

export function useAuth() {
  return useContext(Ctx)
}

export function AuthGate({ children }: { children: ReactNode }) {
  const [user, setUser] = useState<CurrentUser | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [ready, setReady] = useState(false)

  useEffect(() => {
    if (ssoEnabled && framed) {
      setReady(true)
      return
    }
    let cancelled = false
    const fail = (e: unknown) => {
      if (cancelled) return
      setError((e as Error).message)
      setReady(true)
    }
    initAuth()
      .then(() => api.me())
      .then((u) => {
        if (cancelled) return
        forgetAutoSignIn()
        setUser(u)
        setReady(true)
      })
      .catch((e) => {
        if (cancelled) return
        // A 401 here outlived authFetch's retry with a renewed token, so the token
        // MSAL can get silently is not one this server accepts. Signing in again
        // is the remedy, so do it rather than leave the user a button to press.
        // "Signing in…" stays up meanwhile, so the app does not start calling the
        // API with a credential about to be replaced. Once per window only: see
        // AUTO_SIGN_IN_KEY.
        if (ssoEnabled && !holdForDebug && isUnauthenticated(e) && mayAutoSignIn()) {
          // loginRedirect can resolve without navigating away; show the error
          // screen then instead of leaving "Signing in…" up for good.
          signIn().then(() => fail(new Error('Sign-in did not start. Please try again.')), fail)
          return
        }
        fail(e)
      })
    return () => {
      cancelled = true
    }
  }, [])

  if (!ready) {
    return (
      <div className="flex h-screen items-center justify-center text-[13px] text-slate-500">
        Signing in…
      </div>
    )
  }

  if (ssoEnabled && framed) {
    return (
      <div className="flex h-screen flex-col items-center justify-center gap-3 px-6 text-center text-[13px]">
        <p className="text-red-600">
          Sign-in cannot run inside an embedded browser frame (such as the VS Code Simple
          Browser): Microsoft's sign-in page refuses to load in a frame.
        </p>
        <p className="text-slate-600">
          Open this address in a regular browser tab:{' '}
          <code className="select-all rounded bg-slate-100 px-1.5 py-0.5">{window.location.href}</code>
        </p>
      </div>
    )
  }

  if (error) {
    return (
      <div className="flex h-screen flex-col items-center justify-center gap-3 text-[13px]">
        <p className="text-red-600">Could not sign in: {error}</p>
        <button
          onClick={() => void signIn()}
          className="rounded bg-[#0071c5] px-3 py-1.5 text-white"
        >
          {holdForDebug ? 'Start sign-in now' : 'Try again'}
        </button>
        {holdForDebug && (
          <p className="max-w-md text-center text-slate-500">
            Automatic redirect is paused because VITE_DEBUG_AUTH=true. The values above are
            what this page will send to Entra.
          </p>
        )}
      </div>
    )
  }

  return <Ctx.Provider value={{ user, signOut: () => void signOut() }}>{children}</Ctx.Provider>
}
