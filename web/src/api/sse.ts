// Server-sent events over fetch.
//
// EventSource cannot set request headers, so it cannot carry a bearer token. The
// usual workaround — putting the token in the query string — writes credentials
// into access logs, browser history and Referer headers. Reading the stream with
// fetch keeps the token in the Authorization header where it belongs.
//
// What is reimplemented here is only the framing (event:/data: lines separated
// by blank lines) and cancellation. Automatic reconnection with Last-Event-ID is
// deliberately not: both callers replay from the beginning on reconnect anyway,
// and a silent retry would duplicate log lines. The one retry is for a token the
// server refuses at connect, before anything has been delivered.

import { getIdToken, renewIdToken } from '../auth/msal'

export type EventStreamHandlers = {
  onEvent: (event: string, data: string) => void
  onError?: (err: unknown) => void
  // onEnd is the server (or a proxy in between) closing the stream normally.
  // Not called after close().
  onEnd?: () => void
}

export type EventStream = { close: () => void }

export type EventStreamOptions = {
  // A stream that delivers nothing at all, keep-alives included, for this long
  // is taken for a dead connection: it is closed and reported through onError.
  // A connection can die without either end being told (sleep, a VPN switch, a
  // NAT dropping it), and the read would otherwise wait forever.
  idleTimeoutMs?: number
}

export function openEventStream(
  url: string,
  handlers: EventStreamHandlers,
  options: EventStreamOptions = {},
): EventStream {
  const controller = new AbortController()
  let reader: ReadableStreamDefaultReader<Uint8Array> | undefined
  let idle: ReturnType<typeof setTimeout> | undefined
  let timedOut = false
  const armIdle = () => {
    if (!options.idleTimeoutMs) return
    clearTimeout(idle)
    idle = setTimeout(() => {
      timedOut = true
      controller.abort()
      // Ends a read the abort did not reach (one already handed its body).
      void reader?.cancel().catch(() => {})
    }, options.idleTimeoutMs)
  }

  void (async () => {
    try {
      const connect = (token: string | null) =>
        fetch(url, {
          signal: controller.signal,
          headers: {
            Accept: 'text/event-stream',
            ...(token ? { Authorization: `Bearer ${token}` } : {}),
          },
        })

      const token = await getIdToken()
      armIdle()
      let res = await connect(token)
      // A refused token is renewed and the stream opened once more. Nothing has
      // been read yet, so unlike a reconnect mid-stream this cannot repeat a line.
      if (res.status === 401 && token) {
        const renewed = await renewIdToken(token).catch(() => null)
        if (controller.signal.aborted && !timedOut) return
        if (renewed && renewed !== token) {
          void res.body?.cancel().catch(() => {})
          res = await connect(renewed)
        }
      }
      if (!res.ok || !res.body) {
        throw new Error(`${res.status} ${res.statusText}`)
      }

      reader = res.body.getReader()
      const decoder = new TextDecoder()
      let buffer = ''

      for (;;) {
        const { done, value } = await reader.read()
        if (done) break
        armIdle()
        // stream: true so a multi-byte character split across two chunks is not
        // decoded as two replacement characters.
        buffer += decoder.decode(value, { stream: true })

        // Events are separated by a blank line. Anything after the last separator
        // is a partial event and stays in the buffer.
        let sep: number
        while ((sep = buffer.indexOf('\n\n')) !== -1) {
          const frame = buffer.slice(0, sep)
          buffer = buffer.slice(sep + 2)
          dispatch(frame, handlers.onEvent)
        }
      }
      if (timedOut) throw new Error('idle')
      if (!controller.signal.aborted) handlers.onEnd?.()
    } catch (err) {
      // An abort is this stream being closed by the caller, not a failure.
      if (controller.signal.aborted && !timedOut) return
      handlers.onError?.(timedOut ? new Error(`no data for ${options.idleTimeoutMs} ms`) : err)
    } finally {
      clearTimeout(idle)
    }
  })()

  return { close: () => controller.abort() }
}

// dispatch parses one SSE frame. Per the spec a frame may carry several data:
// lines, which are joined with newlines, and an absent event: means "message".
function dispatch(frame: string, onEvent: (event: string, data: string) => void) {
  let event = 'message'
  const data: string[] = []

  for (const rawLine of frame.split('\n')) {
    const line = rawLine.endsWith('\r') ? rawLine.slice(0, -1) : rawLine
    if (line === '' || line.startsWith(':')) continue // comment / keep-alive
    const colon = line.indexOf(':')
    const field = colon === -1 ? line : line.slice(0, colon)
    // A single leading space after the colon is part of the framing, not data.
    let value = colon === -1 ? '' : line.slice(colon + 1)
    if (value.startsWith(' ')) value = value.slice(1)

    if (field === 'event') event = value
    else if (field === 'data') data.push(value)
  }

  if (data.length > 0) onEvent(event, data.join('\n'))
}
