import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

// auth.ts keeps the token in module state, so each test loads a fresh copy.
async function loadAuth() {
  vi.resetModules()
  return import('./auth')
}

function sseResponse(chunks: string[], init: ResponseInit = {}) {
  const enc = new TextEncoder()
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      for (const ch of chunks) c.enqueue(enc.encode(ch))
      c.close()
    },
  })
  return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' }, ...init })
}

describe('captureToken', () => {
  afterEach(() => window.history.replaceState(null, '', '/'))

  it('takes the token from the fragment and removes it from the address', async () => {
    window.history.replaceState(null, '', '/?x=1#token=abc123')
    const auth = await loadAuth()
    auth.captureToken()
    expect(auth.authHeaders()).toEqual({ Authorization: 'Bearer abc123' })
    expect(window.location.hash).toBe('')
    expect(window.location.search).toBe('?x=1')
  })

  it('leaves a non-token fragment such as a guide topic alone', async () => {
    window.history.replaceState(null, '', '/#guide/basics')
    const auth = await loadAuth()
    auth.captureToken()
    expect(auth.authHeaders()).toEqual({})
    expect(window.location.hash).toBe('#guide/basics')
  })
})

describe('api client', () => {
  afterEach(() => {
    vi.unstubAllGlobals()
    window.history.replaceState(null, '', '/')
  })

  it('sends the token on JSON calls', async () => {
    window.history.replaceState(null, '', '/#token=tok')
    const auth = await loadAuth()
    auth.captureToken()
    const { api } = await import('./client')
    const fetchMock = vi.fn(() => Promise.resolve(new Response('{"builds":[]}', { status: 200 })))
    vi.stubGlobal('fetch', fetchMock)
    await api.listBuilds()
    const init = (fetchMock.mock.calls[0] as unknown as [string, RequestInit])[1]
    expect((init.headers as Record<string, string>).Authorization).toBe('Bearer tok')
  })

  it('downloads a build file through a single-use ticket, never the token', async () => {
    window.history.replaceState(null, '', '/#token=tok')
    const auth = await loadAuth()
    auth.captureToken()
    const { api } = await import('./client')
    const fetchMock = vi.fn(() => Promise.resolve(new Response('{"ticket":"tk1"}', { status: 201 })))
    vi.stubGlobal('fetch', fetchMock)
    const clicked: string[] = []
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      clicked.push(this.getAttribute('href') ?? '')
    })
    await api.downloadFile('/api/v1/builds/b1/artifacts/disk%20a.raw', 'disk a.raw')
    click.mockRestore()

    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit]
    expect(url).toBe('/api/v1/download-tickets')
    expect(JSON.parse(init.body as string)).toEqual({ path: '/api/v1/builds/b1/artifacts/disk a.raw' })
    expect(clicked).toEqual(['/api/v1/builds/b1/artifacts/disk%20a.raw?ticket=tk1'])
    expect(clicked[0]).not.toContain('tok')
  })
})

describe('AuthEventSource', () => {
  beforeEach(() => window.history.replaceState(null, '', '/#token=tok'))
  afterEach(() => {
    vi.unstubAllGlobals()
    window.history.replaceState(null, '', '/')
  })

  it('sends the token and dispatches events split across chunks', async () => {
    const auth = await loadAuth()
    auth.captureToken()
    const fetchMock = vi.fn(() =>
      Promise.resolve(sseResponse(['event: log\ndata: {"m":', '1}\n\n: keep-alive\n\nevent: done\r\ndata: {}\r\n\r\n'])),
    )
    vi.stubGlobal('fetch', fetchMock)
    const es = auth.openEventStream('/api/v1/builds/b1/logs')
    const got: string[] = []
    await new Promise<void>((resolve) => {
      es.addEventListener('log', (e) => got.push('log ' + (e as MessageEvent).data))
      es.addEventListener('done', (e) => {
        got.push('done ' + (e as MessageEvent).data)
        es.close()
        resolve()
      })
    })
    expect(got).toEqual(['log {"m":1}', 'done {}'])
    const init = (fetchMock.mock.calls[0] as unknown as [string, RequestInit])[1]
    expect((init.headers as Record<string, string>).Authorization).toBe('Bearer tok')
  })

  it('reports a data-less error when the server refuses the stream', async () => {
    const auth = await loadAuth()
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response('{}', { status: 401 }))))
    const es = auth.openEventStream('/api/v1/builds/b1/logs')
    const ev = await new Promise<Event>((resolve) => es.addEventListener('error', resolve))
    expect((ev as MessageEvent).data).toBeUndefined()
  })

  it('stays quiet after close()', async () => {
    const auth = await loadAuth()
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(sseResponse(['event: log\ndata: 1\n\n']))))
    const es = auth.openEventStream('/x')
    const onError = vi.fn()
    es.addEventListener('error', onError)
    es.close()
    await new Promise((r) => setTimeout(r, 20))
    expect(onError).not.toHaveBeenCalled()
  })
})
