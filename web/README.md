<!--
SPDX-FileCopyrightText: (C) 2026 Intel Corporation
SPDX-License-Identifier: Apache-2.0
-->

# ICT Web UI

React 19 + TypeScript + Vite frontend for the Image Composer Tool web UI. Its
backend is `ict-server` (`cmd/ict-server`), which hands every build to a
Jenkins build farm. To run the whole service on one machine, use the local
stack: [Web UI Quick Start](../docs/user-guide/get-started/web-ui-quick-start.md).

## Development

The Vite dev server proxies `/api` to a backend on `localhost:8080`:

```bash
npm ci
npm run dev -- --host 127.0.0.1    # http://localhost:5174
```

For the backend, publish the local stack's `ict-server` on `127.0.0.1:8080`;
see "Frontend hot reload" in the quick start.

## Building

```bash
npm run build    # type-checks, then writes web/dist/
```

The container images build the UI themselves: `dockerfiles/Dockerfile.frontend`
serves it with nginx, and `dockerfiles/Dockerfile.backend` embeds it into
`ict-server` (`internal/webui`). To embed a local build instead, copy
`web/dist/` to `internal/webui/dist/` before `go build ./cmd/ict-server`.

## Sign-in settings

Sign-in is set at build time, because Vite compiles `import.meta.env.VITE_*`
into the bundle:

| Variable | Meaning |
|---|---|
| `VITE_ENABLE_SSO` | `true` to sign in with Entra ID; unset, every request is the backend's `--dev-user` |
| `VITE_AZURE_CLIENT_ID` | The app registration's client ID |
| `VITE_AZURE_AUTHORITY` | `https://login.microsoftonline.com/<tenant id>` |
| `VITE_TOKEN_RENEWAL_OFFSET_SECONDS` | How long before expiry a token is renewed |
| `VITE_DEBUG_AUTH` | `true` shows a sign-in debug panel |

The backend must accept the same tenant: `ict-server --sso` with `JWKS_URL`,
`ISS` and `CLIENT_ID`.

## Tests

```bash
npm test         # vitest
npx tsc -b       # type-check, tests included
```

Component tests run in jsdom (`src/test/setup.ts`); a test that starts with
`// @vitest-environment happy-dom` runs in happy-dom instead.
