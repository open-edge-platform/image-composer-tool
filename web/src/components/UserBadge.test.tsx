// @vitest-environment happy-dom
import { describe, it, expect, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { UserBadge } from './UserBadge'

const mockAuth = vi.hoisted(() => ({ value: {} as any }))
vi.mock('../auth/AuthGate', () => ({ useAuth: () => mockAuth.value }))

const base = { owner: 'jdoe', idsid: 'jdoe', email: '', displayName: 'jdoe' }

describe('UserBadge', () => {
  it('greets the user the server reports', () => {
    mockAuth.value = { user: { ...base, ssoEnabled: true }, signOut: () => {} }
    const html = renderToStaticMarkup(<UserBadge />)
    expect(html).toContain('Hello')
    expect(html).toContain('jdoe')
    expect(html).toContain('Sign out')
  })

  // A development identity must never look like a real sign-in.
  it('marks the identity as unverified when SSO is off', () => {
    mockAuth.value = { user: { ...base, ssoEnabled: false }, signOut: () => {} }
    const html = renderToStaticMarkup(<UserBadge />)
    expect(html).toContain('sign-in off')
    expect(html).not.toContain('Sign out')
  })

  it('renders nothing before the identity is known', () => {
    mockAuth.value = { user: null, signOut: () => {} }
    expect(renderToStaticMarkup(<UserBadge />)).toBe('')
  })
})
