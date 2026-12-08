// @vitest-environment happy-dom

// Regression: importing this module used to construct MSAL at module scope. With
// no tenant configured that runs MSAL's config validation during import, and
// anything it throws escapes before React mounts — which the user sees as a
// blank page with nothing in the console but a module-evaluation error.
//
// Loading the module must therefore be inert when SSO is off.

import { describe, it, expect, beforeEach, vi } from 'vitest'

describe('auth module loading', () => {
  beforeEach(() => {
    vi.resetModules()
  })

  it('imports without touching MSAL when SSO is disabled', async () => {
    vi.stubEnv('VITE_ENABLE_SSO', '')
    const mod = await import('./msal')
    expect(mod.ssoEnabled).toBe(false)
    // No account, no redirect, no throw — the whole module is dormant.
    expect(mod.activeAccount()).toBeNull()
    await expect(mod.initAuth()).resolves.toBeUndefined()
    await expect(mod.getIdToken()).resolves.toBeNull()
    await expect(mod.renewIdToken('refused')).resolves.toBeNull()
  })

  it('imports without throwing even when SSO is on but unconfigured', async () => {
    // The worst case: someone flips the flag and forgets the client id. That must
    // surface as a sign-in failure the UI can report, not as a blank page.
    vi.stubEnv('VITE_ENABLE_SSO', 'true')
    vi.stubEnv('VITE_AZURE_CLIENT_ID', '')
    vi.stubEnv('VITE_AZURE_AUTHORITY', '')
    await expect(import('./msal')).resolves.toBeDefined()
  })
})
