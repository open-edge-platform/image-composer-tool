// API token handling for the ICT web UI.
//
// `image-composer-tool serve` prints the UI address with a token in the URL
// fragment (#token=...). The fragment never reaches the server; the UI reads
// the token once at startup, removes it from the address bar and history, and
// keeps it only in memory to authenticate every API call.

let apiToken: string | null = null

// captureToken reads #token=... from the address, then strips it from the URL
// and the history entry. Any other fragment (e.g. a user-guide topic) is kept.
export function captureToken(): void {
  const params = new URLSearchParams(window.location.hash.replace(/^#/, ''))
  const token = params.get('token')
  if (!token) return
  apiToken = token
  window.history.replaceState(window.history.state, '', window.location.pathname + window.location.search)
}

// authHeaders returns the Authorization header for API calls, if a token is held.
export function authHeaders(): Record<string, string> {
  return apiToken ? { Authorization: `Bearer ${apiToken}` } : {}
}

// AuthEventSource is a minimal EventSource over fetch, so the stream request can
// carry the Authorization header that EventSource cannot send. It dispatches
// each server event as a MessageEvent of that name, and a data-less `error`
// Event when the connection fails or ends without close() being called.
export class AuthEventSource extends EventTarget {
  private readonly ctrl = new AbortController()

  constructor(url: string) {
    super()
    void this.run(url)
  }

  close(): void {
    this.ctrl.abort()
  }

  private async run(url: string): Promise<void> {
    try {
      const res = await fetch(url, {
        headers: { Accept: 'text/event-stream', ...authHeaders() },
        cache: 'no-store',
        signal: this.ctrl.signal,
      })
      if (!res.ok || !res.body || !(res.headers.get('Content-Type') ?? '').includes('text/event-stream')) {
        throw new Error(`event stream: ${res.status}`)
      }
      const reader = res.body.pipeThrough(new TextDecoderStream()).getReader()
      let buf = ''
      let event = 'message'
      let data: string[] = []
      for (;;) {
        const { value, done } = await reader.read()
        if (done) break
        buf += value
        let nl: number
        while ((nl = buf.indexOf('\n')) >= 0) {
          const line = buf.slice(0, nl).replace(/\r$/, '')
          buf = buf.slice(nl + 1)
          if (line === '') {
            if (data.length > 0) this.dispatchEvent(new MessageEvent(event, { data: data.join('\n') }))
            event = 'message'
            data = []
            continue
          }
          if (line.startsWith(':')) continue
          const colon = line.indexOf(':')
          const field = colon < 0 ? line : line.slice(0, colon)
          const value = colon < 0 ? '' : line.slice(colon + 1).replace(/^ /, '')
          if (field === 'event') event = value
          else if (field === 'data') data.push(value)
        }
      }
    } catch {
      // Reported below unless the caller closed the stream itself.
    }
    if (!this.ctrl.signal.aborted) this.dispatchEvent(new Event('error'))
  }
}

// openEventStream opens an authenticated server-sent event stream.
export function openEventStream(url: string): AuthEventSource {
  return new AuthEventSource(url)
}
