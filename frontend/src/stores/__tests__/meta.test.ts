// @vitest-environment node
import { describe, it, expect, beforeEach, vi } from 'vitest'
import { setActivePinia, createPinia } from 'pinia'
import { useMetaStore } from '../meta'

// Mock the meta API so we can drive the store from different server responses.
vi.mock('@/api/meta', () => ({
  metaApi: {
    getMeta: vi.fn(),
  },
}))

// Silence the toast side-effect via useToast when errors happen.
vi.mock('@/composables/useToast', () => ({
  useToast: () => ({ toast: vi.fn() }),
}))

import { metaApi } from '@/api/meta'

// apiClient wraps every response in { status, data } — useApiQuery keys off
// `status === "success"`. Build fake responses in that shape so the store's
// onSuccess handler runs end-to-end.
const okResponse = (overrides: Record<string, unknown> = {}) => ({
  status: 'success' as const,
  data: {
    version: '0.0.0-test',
    http_server_timeout: '30s',
    max_query_limit: 100000,
    max_query_timeout_seconds: 120,
    default_preview_limit: 1000,
    max_preview_limit: 100000,
    max_export_rows: 1000000,
    ...overrides,
  },
})

describe('useMetaStore alertsEnabled capability', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    vi.clearAllMocks()
  })

  it('defaults alertsEnabled to true before loadMeta runs', () => {
    const store = useMetaStore()
    expect(store.alertsEnabled).toBe(true)
  })

  it('defaults alertsEnabled to true when the field is absent from the API response (older server)', async () => {
    ;(metaApi.getMeta as any).mockResolvedValueOnce(okResponse())

    const store = useMetaStore()
    await store.loadMeta()

    expect(store.isInitialized).toBe(true)
    expect(store.alertsEnabled).toBe(true)
  })

  it('reflects alerts_enabled=false when the API says so', async () => {
    ;(metaApi.getMeta as any).mockResolvedValueOnce(okResponse({ alerts_enabled: false }))

    const store = useMetaStore()
    await store.loadMeta()

    expect(store.isInitialized).toBe(true)
    expect(store.alertsEnabled).toBe(false)
  })

  it('reflects alerts_enabled=true when the API explicitly says so', async () => {
    ;(metaApi.getMeta as any).mockResolvedValueOnce(okResponse({ alerts_enabled: true }))

    const store = useMetaStore()
    await store.loadMeta()

    expect(store.alertsEnabled).toBe(true)
  })

  it('defaults demoReadOnly to false for older servers', async () => {
    ;(metaApi.getMeta as any).mockResolvedValueOnce(okResponse())

    const store = useMetaStore()
    await store.loadMeta()

    expect(store.demoReadOnly).toBe(false)
  })

  it('reflects demo_read_only=true when the server advertises it', async () => {
    ;(metaApi.getMeta as any).mockResolvedValueOnce(okResponse({ demo_read_only: true }))

    const store = useMetaStore()
    await store.loadMeta()

    expect(store.demoReadOnly).toBe(true)
  })

  it('parses and clears advertised demo login credentials', async () => {
    ;(metaApi.getMeta as any).mockResolvedValueOnce(okResponse({
      demo_login_credentials: {
        email: 'demo@example.com',
        password: 'demo-password',
      },
    }))

    const store = useMetaStore()
    await store.loadMeta()

    expect(store.demoLoginCredentials).toEqual({
      email: 'demo@example.com',
      password: 'demo-password',
    })

    store.clearState()
    expect(store.demoLoginCredentials).toBeNull()
  })

  it('defaults malformed or absent demo login credentials to null', async () => {
    ;(metaApi.getMeta as any).mockResolvedValueOnce(okResponse({
      demo_login_credentials: { email: 'demo@example.com' },
    }))

    const store = useMetaStore()
    await store.loadMeta()

    expect(store.demoLoginCredentials).toBeNull()
  })
})

describe('useMetaStore askChefEnabled capability', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    vi.clearAllMocks()
  })

  it('stays disabled when an older server omits the field', async () => {
    vi.mocked(metaApi.getMeta).mockResolvedValueOnce(okResponse())

    const store = useMetaStore()
    await store.loadMeta()

    expect(store.askChefEnabled).toBe(false)
  })

  it('turns on when the server advertises it', async () => {
    vi.mocked(metaApi.getMeta).mockResolvedValueOnce(okResponse({ ask_chef_enabled: true }))

    const store = useMetaStore()
    await store.loadMeta()

    expect(store.askChefEnabled).toBe(true)
  })
})
