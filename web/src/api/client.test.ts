import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest'
import { api, ApiError, isUnauthenticated } from './client'

const auth = vi.hoisted(() => ({
  getIdToken: vi.fn<() => Promise<string | null>>(),
  renewIdToken: vi.fn<(rejected: string) => Promise<string | null>>(),
}))
vi.mock('../auth/msal', () => auth)

beforeEach(() => {
  auth.getIdToken.mockReset().mockResolvedValue('test-token')
  auth.renewIdToken.mockReset().mockResolvedValue('renewed-token')
})

afterEach(() => vi.unstubAllGlobals())

type FetchMock = ReturnType<typeof vi.fn<(url: string, init?: RequestInit) => Promise<Response>>>

function headersOf(fetchMock: FetchMock, call = 0): Record<string, string> {
  return fetchMock.mock.calls[call]?.[1]?.headers as Record<string, string>
}

// fetchSequence answers successive fetches with the given responses, in order.
function fetchSequence(...responses: Response[]): FetchMock {
  const fetchMock: FetchMock = vi.fn(async () => {
    const next = responses.shift()
    if (!next) throw new Error('unexpected extra fetch')
    return next
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

// unauthorized is the server's answer to a token it refuses, expired or not.
function unauthorized() {
  return new Response(JSON.stringify({ error: { code: 'UNAUTHENTICATED', message: 'invalid or expired token' } }), {
    status: 401,
  })
}

const ME = { owner: 'abc', idsid: 'abc', displayName: 'A B', email: 'a@example.com', ssoEnabled: true }

describe('a token the server refuses', () => {
  // The regression behind "Could not sign in: invalid or expired token": MSAL
  // served an expired ID token, and the 401 went straight to the caller.
  it('is renewed and the request sent once more', async () => {
    const fetchMock = fetchSequence(unauthorized(), new Response(JSON.stringify(ME), { status: 200 }))

    await expect(api.me()).resolves.toEqual(ME)
    expect(auth.renewIdToken).toHaveBeenCalledWith('test-token')
    expect(headersOf(fetchMock, 0).Authorization).toBe('Bearer test-token')
    expect(headersOf(fetchMock, 1).Authorization).toBe('Bearer renewed-token')
  })

  it('sends a POST again with its method, body and content type', async () => {
    const fetchMock = fetchSequence(
      unauthorized(),
      new Response(JSON.stringify({ buildId: 'b9', status: 'not-started' }), { status: 202 }),
    )

    await api.startBuild({ vertical: 'retail', platform: 'ptl', os: 'ubuntu24', imageType: 'iso' })
    const [first, retry] = fetchMock.mock.calls.map((c) => c[1])
    expect(retry?.method).toBe('POST')
    expect(retry?.body).toBe(first?.body)
    expect(headersOf(fetchMock, 1)['Content-Type']).toBe('application/json')
    expect(headersOf(fetchMock, 1).Authorization).toBe('Bearer renewed-token')
  })

  it('gives up after one retry, with an error that carries the status', async () => {
    const fetchMock = fetchSequence(unauthorized(), unauthorized())

    const err = await api.me().catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    // The message is the server's, as before; status and code are what callers key on.
    expect(err).toMatchObject({ status: 401, code: 'UNAUTHENTICATED', message: 'invalid or expired token' })
    expect(isUnauthenticated(err)).toBe(true)
    expect(fetchMock).toHaveBeenCalledTimes(2)
  })

  it('is not retried when no other token can be had', async () => {
    auth.renewIdToken.mockResolvedValue(null)
    const fetchMock = fetchSequence(unauthorized())

    await expect(api.me()).rejects.toMatchObject({ status: 401 })
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('stays a 401 when the renewal itself fails', async () => {
    auth.renewIdToken.mockRejectedValue(new Error('no_network_connectivity'))
    const fetchMock = fetchSequence(unauthorized())

    const err = await api.me().catch((e: unknown) => e)
    expect(isUnauthenticated(err)).toBe(true)
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })

  it('is not renewed when no token was sent (sign-in off)', async () => {
    auth.getIdToken.mockResolvedValue(null)
    const fetchMock = fetchSequence(unauthorized())

    await expect(api.me()).rejects.toMatchObject({ status: 401 })
    expect(auth.renewIdToken).not.toHaveBeenCalled()
    expect(headersOf(fetchMock).Authorization).toBeUndefined()
  })

  it('also covers the calls that read the response themselves', async () => {
    fetchSequence(unauthorized(), new Response('line one', { status: 200 }))
    await expect(api.logFileText('b1')).resolves.toBe('line one')
  })
})

describe('other failures', () => {
  it('are not retried and keep the server message', async () => {
    const fetchMock = fetchSequence(new Response(JSON.stringify({ error: { message: 'boom' } }), { status: 500 }))

    const err = await api.me().catch((e: unknown) => e)
    expect(err).toMatchObject({ status: 500, message: 'boom' })
    expect(isUnauthenticated(err)).toBe(false)
    expect(auth.renewIdToken).not.toHaveBeenCalled()
    expect(fetchMock).toHaveBeenCalledTimes(1)
  })
})

describe('api.logFileText', () => {
  // The regression behind "No log available for this compose": every other call
  // carried the token, this one went out bare and was refused with 401 the
  // moment sign-in was enabled.
  it('sends the bearer token like every other call', async () => {
    const fetchMock: FetchMock = vi.fn(async () => new Response('line one\nline two', { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)

    await expect(api.logFileText('b1')).resolves.toBe('line one\nline two')
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/api/v1/builds/b1/logfile')
    expect(headersOf(fetchMock).Authorization).toBe('Bearer test-token')
  })

  it('rejects with the status when there is no log file', async () => {
    vi.stubGlobal('fetch', async () => new Response('', { status: 404 }))
    await expect(api.logFileText('b1')).rejects.toThrow('404')
  })
})

describe('api.buildArtifacts', () => {
  it('sends the bearer token and unwraps the list', async () => {
    const fetchMock: FetchMock = vi.fn(
      async () =>
        new Response(JSON.stringify({ artifacts: [{ name: 'x.iso', type: 'image', path: 'https://af/x.iso' }] }), {
          status: 200,
        }),
    )
    vi.stubGlobal('fetch', fetchMock)

    await expect(api.buildArtifacts('b1')).resolves.toEqual([
      { name: 'x.iso', type: 'image', path: 'https://af/x.iso' },
    ])
    expect(headersOf(fetchMock).Authorization).toBe('Bearer test-token')
  })
})
