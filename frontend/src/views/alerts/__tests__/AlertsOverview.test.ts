import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { createApp, type App } from 'vue'
import { createPinia } from 'pinia'
import type { AxiosResponse } from 'axios'
import { createMemoryHistory, createRouter } from 'vue-router'
import { api } from '@/api/config'
import { i18n } from '@/i18n'
import { useAuthStore } from '@/stores/auth'
import { useContextStore } from '@/stores/context'
import AlertsOverview from '../AlertsOverview.vue'

const frequencies = { 30: '30s', 60: '1m', 90: '1m 30s', 5400: '1h 30m', 7200: '2h', 86400: '24h' }
const alerts = Object.keys(frequencies).map((seconds, i) => ({
  id: i + 1, source_id: 1, name: `every-${seconds}`, frequency_seconds: Number(seconds), lookback_seconds: 60,
  query_language: 'clickhouse-sql', editor_mode: 'native', query: 'SELECT 1', threshold_operator: 'gt', threshold_value: 1,
  severity: 'warning', destination_ids: [], no_data_policy: 'zero', notify_on_resolve: true, is_active: true, last_state: 'resolved',
  created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
}))
const responses: Record<string, unknown> = {
  '/me': { user: { id: '1', email: 'admin@example.com', full_name: 'Admin', role: 'admin', status: 'active' }, session: {} },
  '/me/teams': [{ id: 1, name: 'Platform', role: 'admin', member_count: 1, created_at: '2026-01-01T00:00:00Z' }],
  '/teams/1/sources': [{ id: 1, name: 'app', source_type: 'clickhouse', is_connected: true, connection: {} }],
  '/alerts': alerts,
}

const originalAdapter = api.defaults.adapter
let app: App | undefined
let host: HTMLElement

beforeEach(() => {
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  api.defaults.adapter = async (config): Promise<AxiosResponse> => ({
    config, status: 200, statusText: '', headers: {},
    data: { status: 'success', data: responses[config.url?.split('?')[0] ?? ''] ?? [] },
  })
  host = document.createElement('div')
  document.body.appendChild(host)
})
afterEach(() => {
  app?.unmount()
  host.remove()
  api.defaults.adapter = originalAdapter
  vi.unstubAllGlobals()
  localStorage.clear()
})

it('shows how often each rule runs without rounding', async () => {
  const page = { render: () => null }
  const router = createRouter({ history: createMemoryHistory(), routes: [
    { path: '/', component: page },
    ...['AlertRules', 'AlertsOverview', 'AlertDetail', 'AlertCreate', 'AlertSilences', 'NotificationDestinations'].map(name => ({ path: `/${name}/:alertID?`, name, component: page })),
  ] })
  const pinia = createPinia()
  app = createApp(AlertsOverview).use(pinia).use(i18n).use(router)
  await useAuthStore(pinia).initialize()
  useContextStore(pinia).selectTeam(1)
  useContextStore(pinia).selectSource(1)
  app.mount(host)
  await vi.waitFor(() => expect(host.textContent).toContain('every-86400'))

  const shown = [...host.querySelectorAll('tr')].flatMap(row => {
    const name = /every-(\d+)/.exec(row.textContent ?? '')?.[1]
    const every = [...row.querySelectorAll('div')].map(el => el.textContent?.trim() ?? '').find(text => /^Every /i.test(text))
    return name ? [[name, every?.replace(/^Every\s+/i, '')]] : []
  })
  expect(Object.fromEntries(shown)).toEqual(frequencies)
})
