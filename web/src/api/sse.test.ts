import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest'
import { openEventStream } from './sse'

const auth = vi.hoisted(() => ({
  getIdToken: vi.fn<() => Promise<string | null>>(),
  renewIdToken: vi.fn<(rejected: string) => Promise<string | null>>(),
}))
vi.mock('../auth/msal', () => auth)

beforeEach(() => {
  auth.getIdToken.mockReset().mockResolvedValue('test-token')
  auth.renewIdToken.mockReset().mockResolvedValue('renewed-token')
})

// streamOf serves body as a fetch Response whose ReadableStream yields the given
// chunks, so a test can split frames at arbitrary byte boundaries.
function streamOf(chunks: string[]) {
  const encoder = new TextEncoder()
  return new Response(
    new ReadableStream({
      start(controller) {
        for (const c of chunks) controller.enqueue(encoder.encode(c))
        controller.close()
      },
    }),
    { status: 200 },
  )
}

function collect() {
  const seen: Array<[string, string]> = []
  return new Promise<Array<[string, string]>>((resolve) => {
    openEventStream('/api/v1/stream', {
      onEvent: (e, d) => seen.push([e, d]),
      onError: () => resolve(seen),
    })
    // The reader finishes a tick after the stream closes.
    setTimeout(() => resolve(seen), 20)
  })
}

afterEach(() => vi.unstubAllGlobals())

describe('openEventStream', () => {
  it('parses named events and sends the bearer token', async () => {
    const fetchMock = vi.fn(async (_url: string, _init: RequestInit) =>
      streamOf(['event: log\ndata: {"message":"hello"}\n\n', 'event: complete\ndata: {}\n\n']),
    )
    vi.stubGlobal('fetch', fetchMock)

    expect(await collect()).toEqual([
      ['log', '{"message":"hello"}'],
      ['complete', '{}'],
    ])

    const headers = fetchMock.mock.calls[0]?.[1]?.headers as Record<string, string>
    expect(headers.Authorization).toBe('Bearer test-token')
  })

  // The reason this is hand-rolled rather than using EventSource: a frame can be
  // split across TCP reads, and treating each chunk as a frame would corrupt it.
  it('reassembles an event split across chunks', async () => {
    vi.stubGlobal('fetch', async () => streamOf(['event: lo', 'g\ndata: {"message":"spl', 'it"}\n\n']))
    expect(await collect()).toEqual([['log', '{"message":"split"}']])
  })

  it('joins multi-line data and ignores comments and keep-alives', async () => {
    vi.stubGlobal('fetch', async () =>
      streamOf([': keep-alive\n\n', 'event: log\ndata: one\ndata: two\n\n']),
    )
    expect(await collect()).toEqual([['log', 'one\ntwo']])
  })

  it('treats an event with no name as message, per the SSE spec', async () => {
    vi.stubGlobal('fetch', async () => streamOf(['data: bare\n\n']))
    expect(await collect()).toEqual([['message', 'bare']])
  })

  it('reports a non-2xx response as an error rather than an empty stream', async () => {
    vi.stubGlobal('fetch', async () => new Response('nope', { status: 404 }))
    const err = await new Promise<unknown>((resolve) => {
      openEventStream('/api/v1/stream', { onEvent: () => {}, onError: resolve })
    })
    expect(String(err)).toContain('404')
    expect(auth.renewIdToken).not.toHaveBeenCalled()
  })

  it('renews a token refused at connect and opens the stream once more', async () => {
    const fetchMock = vi.fn(async (_url: string, init: RequestInit) =>
      (init.headers as Record<string, string>).Authorization === 'Bearer test-token'
        ? new Response('', { status: 401 })
        : streamOf(['event: log\ndata: {"message":"hello"}\n\n']),
    )
    vi.stubGlobal('fetch', fetchMock)

    expect(await collect()).toEqual([['log', '{"message":"hello"}']])
    expect(auth.renewIdToken).toHaveBeenCalledWith('test-token')
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })

  it('reports a token refused again once, without retrying further', async () => {
    const fetchMock = vi.fn(async () => new Response('', { status: 401, statusText: 'Unauthorized' }))
    vi.stubGlobal('fetch', fetchMock)
    const errors: unknown[] = []
    openEventStream('/api/v1/stream', { onEvent: () => {}, onError: (e) => errors.push(e) })

    await vi.waitFor(() => expect(errors).toHaveLength(1))
    expect(String(errors[0])).toContain('401')
    await new Promise((r) => setTimeout(r, 10))
    expect(errors).toHaveLength(1)
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })

  it('opens nothing when the caller closes the stream while the token is renewed', async () => {
    let release: (token: string) => void = () => {}
    auth.renewIdToken.mockImplementation(() => new Promise((resolve) => (release = resolve)))
    const fetchMock = vi.fn(async () => new Response('', { status: 401 }))
    vi.stubGlobal('fetch', fetchMock)
    const onError = vi.fn()

    const stream = openEventStream('/api/v1/stream', { onEvent: () => {}, onError })
    await vi.waitFor(() => expect(auth.renewIdToken).toHaveBeenCalled())
    stream.close()
    release('renewed-token')
    await new Promise((r) => setTimeout(r, 10))

    expect(fetchMock).toHaveBeenCalledTimes(1)
    expect(onError).not.toHaveBeenCalled()
  })

  it('does not report an error when the caller closes the stream', async () => {
    vi.stubGlobal(
      'fetch',
      (_url: string, init: RequestInit) =>
        new Promise((_resolve, reject) => {
          init.signal?.addEventListener('abort', () => reject(new Error('aborted')))
        }),
    )
    const onError = vi.fn()
    const stream = openEventStream('/api/v1/stream', { onEvent: () => {}, onError })
    stream.close()
    await new Promise((r) => setTimeout(r, 10))
    expect(onError).not.toHaveBeenCalled()
  })

  it('reports a stream the server ends, without calling it an error', async () => {
    vi.stubGlobal('fetch', async () => streamOf(['event: log\ndata: {}\n\n']))
    const onError = vi.fn()
    const ended = new Promise<void>((resolve) => {
      openEventStream('/api/v1/stream', { onEvent: () => {}, onError, onEnd: resolve })
    })
    await ended
    expect(onError).not.toHaveBeenCalled()
  })

  // A connection can die without either end being told; the read then waits for
  // good, and the build view would sit on "Composing…" after the build finished.
  it('reports a stream that goes silent past the idle timeout', async () => {
    const encoder = new TextEncoder()
    vi.stubGlobal('fetch', async () =>
      new Response(
        new ReadableStream({
          start(c) {
            c.enqueue(encoder.encode('event: log\ndata: {}\n\n'))
            // ...and then nothing, and no close.
          },
        }),
        { status: 200 },
      ),
    )
    const err = await new Promise<unknown>((resolve) => {
      openEventStream('/api/v1/stream', { onEvent: () => {}, onError: resolve }, { idleTimeoutMs: 30 })
    })
    expect(err).toMatchObject({ message: 'no data for 30 ms' })
  })

  it('stays open while keep-alives arrive', async () => {
    const encoder = new TextEncoder()
    let timer: ReturnType<typeof setInterval> | undefined
    vi.stubGlobal('fetch', async () =>
      new Response(
        new ReadableStream({
          start(c) {
            timer = setInterval(() => c.enqueue(encoder.encode(': keep-alive\n\n')), 10)
          },
          cancel() {
            clearInterval(timer)
          },
        }),
        { status: 200 },
      ),
    )
    const onError = vi.fn()
    const stream = openEventStream('/api/v1/stream', { onEvent: () => {}, onError }, { idleTimeoutMs: 40 })
    await new Promise((r) => setTimeout(r, 150))
    stream.close()
    clearInterval(timer)
    expect(onError).not.toHaveBeenCalled()
  })

  it('does not report the end of a stream the caller closed', async () => {
    const onEnd = vi.fn()
    const stream = openEventStream('/api/v1/stream', {
      onEvent: (event) => {
        if (event === 'complete') stream.close()
      },
      onEnd,
    })
    vi.stubGlobal('fetch', async () => streamOf(['event: complete\ndata: {}\n\n']))
    await new Promise((r) => setTimeout(r, 20))
    expect(onEnd).not.toHaveBeenCalled()
  })
})
