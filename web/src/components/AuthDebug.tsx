import { msalConfig, ssoEnabled, tokenRenewalOffsetSeconds } from '../auth/msal'

// Temporary diagnostic, rendered only when VITE_DEBUG_AUTH=true.
//
// It prints msalConfig rather than import.meta.env: the env values are what we
// *set*, the config is what MSAL actually *uses*, and only the second one can
// explain what Entra received.
export function AuthDebug() {
  if (import.meta.env.VITE_DEBUG_AUTH !== 'true') return null

  const rows: Array<[string, string]> = [
    ['VITE_ENABLE_SSO', String(import.meta.env.VITE_ENABLE_SSO)],
    ['VITE_AZURE_CLIENT_ID', String(import.meta.env.VITE_AZURE_CLIENT_ID)],
    ['VITE_AZURE_AUTHORITY', String(import.meta.env.VITE_AZURE_AUTHORITY)],
    ['— msal clientId', msalConfig.auth.clientId],
    ['— msal authority', String(msalConfig.auth.authority)],
    ['— msal redirectUri', String(msalConfig.auth.redirectUri)],
    ['ssoEnabled (computed)', String(ssoEnabled)],
    ['VITE_TOKEN_RENEWAL_OFFSET_SECONDS', String(import.meta.env.VITE_TOKEN_RENEWAL_OFFSET_SECONDS)],
    ['— token renewal offset, seconds (in use)', String(tokenRenewalOffsetSeconds)],
  ]

  return (
    <div className="border-b-2 border-amber-400 bg-amber-50 px-6 py-3 font-mono text-[12px] text-slate-800">
      <div className="mb-1 font-bold">--- DEBUG INFO (VITE_DEBUG_AUTH=true) ---</div>
      {rows.map(([k, v]) => (
        <div key={k}>
          <strong>{k}:</strong> <span className="select-all">{v || '(empty)'}</span>
        </div>
      ))}
      <div className="mt-1 text-slate-500">
        redirectUri is derived from window.location.origin and must be registered on the app.
      </div>
    </div>
  )
}
