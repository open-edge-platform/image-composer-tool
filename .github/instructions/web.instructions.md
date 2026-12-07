---
applyTo: "web/**"
---

# Web UI conventions

Use these in addition to the root `copilot-instructions.md`. The web UI (`web/`) is a
React 19 + TypeScript + Vite + Tailwind frontend for `ict-server` (`cmd/ict-server`), which
runs every build on a Jenkins farm (see [web/README.md](../../web/README.md)).

## Dev loop

Run the local stack (`docker compose up`; see
`docs/user-guide/get-started/web-ui-quick-start.md`) with its backend published on
`127.0.0.1:8080` (the quick start's "Frontend hot reload"), then:

- `cd web && npm run dev -- --host 127.0.0.1`

Vite serves at `http://localhost:5174` and proxies `/api` to `:8080`.

## Verification

- **Type check**: `cd web && npx tsc -b` before declaring a frontend change done.
- **Verify in a browser**: for any UI change, load it via the dev server (or the rebuilt
  images) and exercise the feature — passing `tsc`/tests does not confirm the UI actually
  works. Check the golden path and obvious edge cases.

## Testing the real images

```bash
docker compose up --build -d backend frontend
```

Hard-refresh (Ctrl/Cmd+Shift+R) afterwards to bypass the cached bundle.
