// @vitest-environment happy-dom

// The gate after the server refuses a token. It used to strand the user on
// "Could not sign in: invalid or expired token" with a Try again button: it looked
// for "401" in the error message, and the message never carried it.

import { StrictMode } from 'react'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { AuthGate } from './AuthGate'
import { ApiError } from '../api/client'

const msal = vi.hoisted(() => ({
  ssoEnabled: true,
  initAuth: vi.fn(async () => {}),
  signIn: vi.fn<() => Promise<void>>(),
  signOut: vi.fn(async () => {}),
  getIdToken: vi.fn(async () => 'token'),
  renewIdToken: vi.fn(async () => null),
}))
vi.mock('./msal', () => msal)

const me = vi.hoisted(() => vi.fn())
vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  api: { me },
}))

const USER = { owner: 'abc', idsid: 'abc', displayName: 'A B', email: 'a@example.com', ssoEnabled: true }

// refused is what api.me() throws once authFetch's retry with a renewed token has
// been refused too.
const refused = () => new ApiError(401, 'invalid or expired token', 'UNAUTHENTICATED')

function gate(strict = false) {
  const tree = (
    <AuthGate>
      <p>app</p>
    </AuthGate>
  )
  return render(strict ? <StrictMode>{tree}</StrictMode> : tree)
}

// Vitest globals are off here, so RTL's automatic per-test cleanup never registers.
afterEach(cleanup)

beforeEach(() => {
  sessionStorage.clear()
  me.mockReset()
  // A redirect that navigates away never settles.
  msal.signIn.mockReset().mockImplementation(() => new Promise(() => {}))
})

describe('AuthGate', () => {
  it('renders the app once the server accepts the token', async () => {
    me.mockResolvedValue(USER)
    gate()
    expect(await screen.findByText('app')).toBeTruthy()
  })

  it('signs in again by itself when the server refuses the token', async () => {
    me.mockRejectedValue(refused())
    gate()

    await vi.waitFor(() => expect(msal.signIn).toHaveBeenCalledTimes(1))
    // The app stays unmounted, so it cannot call the API with the refused token.
    expect(screen.getByText('Signing in…')).toBeTruthy()
    expect(screen.queryByText(/Could not sign in/)).toBeNull()
    expect(screen.queryByText('app')).toBeNull()
  })

  it('shows the error instead of looping when the server refuses a fresh sign-in too', async () => {
    me.mockRejectedValue(refused())
    gate()
    await vi.waitFor(() => expect(msal.signIn).toHaveBeenCalledTimes(1))

    // The page loading again on the way back from Entra.
    cleanup()
    gate()
    expect(await screen.findByText('Could not sign in: invalid or expired token')).toBeTruthy()
    expect(msal.signIn).toHaveBeenCalledTimes(1)
  })

  it('allows another automatic sign-in after a successful one', async () => {
    me.mockRejectedValueOnce(refused())
    gate()
    await vi.waitFor(() => expect(msal.signIn).toHaveBeenCalledTimes(1))

    cleanup()
    me.mockResolvedValueOnce(USER)
    gate()
    await screen.findByText('app')

    cleanup()
    me.mockRejectedValueOnce(refused())
    gate()
    await vi.waitFor(() => expect(msal.signIn).toHaveBeenCalledTimes(2))
  })

  it('shows any other failure as before, without a redirect', async () => {
    me.mockRejectedValue(new ApiError(502, 'Bad Gateway'))
    gate()
    expect(await screen.findByText('Could not sign in: Bad Gateway')).toBeTruthy()
    expect(msal.signIn).not.toHaveBeenCalled()
  })

  it('redirects once under StrictMode, which runs the effect twice', async () => {
    me.mockRejectedValue(refused())
    gate(true)
    await vi.waitFor(() => expect(msal.signIn).toHaveBeenCalledTimes(1))
    await new Promise((r) => setTimeout(r, 20))
    expect(msal.signIn).toHaveBeenCalledTimes(1)
  })

  it('shows the error when the redirect resolves without navigating', async () => {
    me.mockRejectedValue(refused())
    msal.signIn.mockResolvedValue(undefined)
    gate()
    expect(await screen.findByText(/Could not sign in: Sign-in did not start/)).toBeTruthy()
  })

  it('shows the error when the redirect itself fails', async () => {
    me.mockRejectedValue(refused())
    msal.signIn.mockRejectedValue(new Error('timed_out'))
    gate()
    expect(await screen.findByText('Could not sign in: timed_out')).toBeTruthy()
  })
})
