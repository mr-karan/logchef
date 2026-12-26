import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createApp, defineComponent, type App, type Component } from 'vue'
import { createPinia } from 'pinia'
import { AxiosError, type AxiosResponse } from 'axios'
import { createMemoryHistory, createRouter } from 'vue-router'
import { api } from '@/api/config'
import { i18n } from '@/i18n'
import { useAuthStore } from '@/stores/auth'
import { useContextStore } from '@/stores/context'
import ManageSources from '@/views/sources/ManageSources.vue'
import TeamsList from '@/views/access/teams/TeamsList.vue'
import UsersList from '@/views/access/users/UsersList.vue'
import ServiceTokens from '@/views/access/service-accounts/ServiceTokens.vue'
import DashboardsList from '@/views/dashboards/DashboardsList.vue'
import AlertsOverview from '@/views/alerts/AlertsOverview.vue'
import AlertSilences from '@/views/alerts/AlertSilences.vue'
import NotificationDestinations from '@/views/alerts/NotificationDestinations.vue'
import ReportsList from '@/views/reports/ReportsList.vue'

const admin = { id: '1', email: 'admin@example.com', full_name: 'Admin', role: 'admin', status: 'active' }
const team = { id: 1, name: 'Platform', role: 'member', member_count: 1, created_at: '2026-01-01T00:00:00Z' }
const source = { id: 1, name: 'app', source_type: 'clickhouse', is_connected: true, connection: {} }

const pages: { name: string; page: Component; url: string; empty: string }[] = [
  { name: 'sources', page: ManageSources, url: '/admin/sources', empty: 'sources.noSourcesConfigured' },
  { name: 'teams', page: TeamsList, url: '/admin/teams', empty: 'access.noTeamsYet' },
  { name: 'users', page: UsersList, url: '/users', empty: 'access.noUsersYet' },
  { name: 'service accounts', page: ServiceTokens, url: '/admin/service-accounts', empty: 'access.noServiceAccounts' },
  { name: 'dashboards', page: DashboardsList, url: '/dashboards', empty: 'ui.noDashboardsYet' },
  { name: 'alerts', page: AlertsOverview, url: '/alerts', empty: 'ui.noAlertsYetCreateYourFirstAlertToReceiveNotificationsWhenLog' },
  { name: 'silences', page: AlertSilences, url: '/alert-silences', empty: 'silences.empty' },
  { name: 'destinations', page: NotificationDestinations, url: '/notification-destinations', empty: 'destinations.empty' },
  { name: 'reports', page: ReportsList, url: '/reports', empty: 'reports.empty' },
]

describe('a list page whose load failed', () => {
  const originalAdapter = api.defaults.adapter
  let failing: string | null
  let app: App | undefined
  let host: HTMLElement

  beforeEach(() => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
    api.defaults.adapter = async (config) => {
      const respond = (status: number, data: unknown): AxiosResponse => ({ config, data, status, statusText: '', headers: {} })
      if (config.url?.split('?')[0] === failing) {
        const body = { status: 'error', message: 'database is down', error_type: 'DatabaseError' }
        throw new AxiosError('failed', undefined, config, undefined, respond(500, body))
      }
      const data: Record<string, unknown> = { '/me': { user: admin, session: {} }, '/me/teams': [team], '/teams/1/sources': [source] }
      return respond(200, { status: 'success', data: data[config.url ?? ''] ?? [] })
    }
  })

  afterEach(() => {
    app?.unmount()
    host.remove()
    api.defaults.adapter = originalAdapter
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
    localStorage.clear()
  })

  async function mount(page: Component) {
    host = document.createElement('div')
    document.body.appendChild(host)
    const blank = defineComponent({ template: '<div />' })
    const router = createRouter({ history: createMemoryHistory(), routes: [
      { path: '/', component: blank },
      ...['AlertRules', 'AlertsOverview', 'AlertSilences', 'NotificationDestinations', 'NewSource'].map(name => ({ path: `/${name}`, name, component: blank })),
    ] })
    const pinia = createPinia()
    app = createApp(page).use(pinia).use(i18n).use(router)
    await useAuthStore(pinia).initialize()
    useContextStore(pinia).selectTeam(1)
    useContextStore(pinia).selectSource(1)
    app.mount(host)
  }

  it.each(pages)('shows the error and a retry on $name, not the empty state', async ({ page, url, empty }) => {
    failing = url
    await mount(page)
    await vi.waitFor(() => expect(host.textContent).toContain('database is down'))
    expect(host.textContent).not.toContain(i18n.global.t(empty))

    failing = null
    const retry = [...host.querySelectorAll('button')].find(button => button.textContent?.trim() === 'Retry')
    retry?.click()
    await vi.waitFor(() => expect(host.textContent).toContain(i18n.global.t(empty)))
    expect(host.textContent).not.toContain('database is down')
  })
})
