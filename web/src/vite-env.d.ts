/// <reference types="vite/client" />

interface ImportMetaEnv {
  // "true" turns on Entra sign-in. Anything else runs unauthenticated against a
  // backend that is itself running with --sso off.
  readonly VITE_ENABLE_SSO?: string
  readonly VITE_AZURE_CLIENT_ID?: string
  // Full authority URL, e.g. https://login.microsoftonline.com/<tenant-id>
  readonly VITE_AZURE_AUTHORITY?: string
  // Seconds before the ID token expires at which it is renewed silently: a whole
  // number from 0 to 1800. Unset or anything else means 300.
  readonly VITE_TOKEN_RENEWAL_OFFSET_SECONDS?: string
}

interface ImportMeta {
  readonly env: ImportMetaEnv
}
