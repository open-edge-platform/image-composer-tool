import { useAuth } from '../auth/AuthGate'

// Shows who the server believes is calling. The name comes from GET /me rather
// than from the token in the browser, so it reflects the identity that build
// history is actually filtered by.
export function UserBadge() {
  const { user, signOut } = useAuth()
  if (!user) return null

  return (
    <div className="flex items-center gap-2 text-sm">
      <span className="text-slate-200">
        Hello <span className="font-semibold text-white">{user.displayName}</span>
      </span>
      {user.ssoEnabled ? (
        <button
          onClick={signOut}
          className="rounded px-2 py-0.5 text-xs text-slate-300 hover:bg-white/10 hover:text-white"
        >
          Sign out
        </button>
      ) : (
        // Says plainly that nobody proved this identity, so a development
        // session is never mistaken for a signed-in one.
        <span
          title="Sign-in is disabled on this server: every request is attributed to this identity."
          className="rounded bg-amber-400/15 px-1.5 py-0.5 text-[11px] font-medium text-amber-200"
        >
          sign-in off
        </span>
      )}
    </div>
  )
}
