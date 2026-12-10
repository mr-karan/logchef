import { createApp, h, reactive } from 'vue'
import { createPinia, setActivePinia } from 'pinia'
import { afterEach, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n'
import { sourcesApi } from '@/api/sources'
import type { LogRow } from '@/api/windowed'
import { useExploreStore } from '@/stores/explore'
import FieldSideBar from '../FieldSideBar.vue'

afterEach(() => {
  vi.restoreAllMocks()
  document.body.innerHTML = ''
})

// Mounting hundreds of sidebar rows takes about 3 s under coverage on CI.
const WIDE_MOUNT_TIMEOUT_MS = 15_000

const flush = async () => {
  for (let i = 0; i < 10; i++) await new Promise(resolve => setTimeout(resolve, 0))
}

it('renders a wide schema in bounded steps and loads values only for rendered fields', async () => {
  const getFieldValues = vi.spyOn(sourcesApi, 'getFieldValues').mockImplementation(async (_team, _source, fieldName, fieldType) => ({
    status: 'success',
    data: { field_name: fieldName, field_type: fieldType, is_low_cardinality: false, values: [{ value: 'a', count: 1 }], total_distinct: 20 },
  }))
  const pinia = createPinia()
  setActivePinia(pinia)
  const exploreStore = useExploreStore()
  exploreStore.setWindow({ kind: "relative", spec: "15m" })

  const state = reactive({
    // Every tenth field auto-loads (Int64); the rest are click-to-load strings.
    fields: Array.from({ length: 1000 }, (_, i) => ({ name: `field_${String(i).padStart(4, '0')}`, type: i % 10 === 0 ? 'Int64' : 'String' })),
  })
  const host = document.createElement('div')
  document.body.appendChild(host)
  const app = createApp({ render: () => h(FieldSideBar, { fields: state.fields, expanded: true, sourceId: 1, teamId: 1 }) })
  app.use(pinia)
  app.use(i18n)
  try {
    app.mount(host)
    await flush()
    const collapsibles = () => host.querySelectorAll('[data-slot="collapsible"]')
    const requestedFields = () => new Set(getFieldValues.mock.calls.map(call => call[2]))

    expect(collapsibles()).toHaveLength(100)
    expect(host.querySelectorAll('[data-slot="collapsible-content"]')).toHaveLength(0)
    expect(host.querySelector('[data-field-render-hint]')?.textContent).toContain('Showing 100 of 1,000 fields')
    expect(requestedFields().size).toBe(10)

    const showMore = [...host.querySelectorAll('button')].find(button => button.textContent?.trim() === 'Show more')
    if (!showMore) throw new Error('Show more button was not rendered')
    showMore.click()
    await flush()
    expect(collapsibles()).toHaveLength(200)
    expect(requestedFields().size).toBe(20)
    // Growing the list must not refetch fields that already loaded.
    expect(getFieldValues).toHaveBeenCalledTimes(20)

    const input = host.querySelector('input')
    if (!input) throw new Error('Search input was not rendered')
    input.value = 'field_099'
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await flush()
    expect(collapsibles()).toHaveLength(10)
    expect(host.textContent).toContain('field_0999')
    expect(host.querySelector('[data-field-render-hint]')).toBeNull()
    expect(getFieldValues).toHaveBeenCalledTimes(21)

    // Typing more narrows the list without refetching anything.
    input.value = 'field_0990'
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await flush()
    expect(collapsibles()).toHaveLength(1)
    expect(getFieldValues).toHaveBeenCalledTimes(21)

    exploreStore.resetQueryToDefaults()
    await flush()
    expect(getFieldValues).toHaveBeenCalledTimes(21)

    const refresh = host.querySelector<HTMLButtonElement>('button')
    if (!refresh) throw new Error('Refresh button was not rendered')
    refresh.click()
    await flush()
    expect(getFieldValues).toHaveBeenCalledTimes(22)
    expect(getFieldValues.mock.calls.at(-1)?.[2]).toBe('field_0990')
  } finally {
    app.unmount()
  }
}, WIDE_MOUNT_TIMEOUT_MS)

it('auto-expands a low-cardinality field once and keeps it collapsed after the user closes it', async () => {
  vi.spyOn(sourcesApi, 'getFieldValues').mockImplementation(async (_team, _source, fieldName, fieldType) => ({
    status: 'success',
    data: {
      field_name: fieldName, field_type: fieldType, is_low_cardinality: false,
      values: [{ value: `${fieldName}-a`, count: 2 }],
      total_distinct: fieldName === 'level' ? 3 : 50,
    },
  }))
  const pinia = createPinia()
  setActivePinia(pinia)
  useExploreStore().setWindow({ kind: "relative", spec: "15m" })
  const fields = [{ name: 'level', type: 'Int64' }, { name: 'request', type: 'String' }]
  const host = document.createElement('div')
  document.body.appendChild(host)
  const app = createApp({ render: () => h(FieldSideBar, { fields, expanded: true, sourceId: 1, teamId: 1 }) })
  app.use(pinia)
  app.use(i18n)
  const trigger = (name: string) => [...host.querySelectorAll<HTMLButtonElement>('[data-slot="collapsible-trigger"]')]
    .find(button => button.textContent?.includes(name))
  try {
    app.mount(host)
    await flush()
    expect(host.textContent).toContain('level-a')

    trigger('level')?.click()
    await flush()
    expect(host.textContent).not.toContain('level-a')

    // Loading another field must not reopen the one the user closed.
    trigger('request')?.click()
    await flush()
    expect(host.textContent).toContain('request-a')
    expect(host.textContent).not.toContain('level-a')
  } finally {
    app.unmount()
  }
})

it('says a field has too many distinct values instead of listing fragments', async () => {
  const getFieldValues = vi.spyOn(sourcesApi, 'getFieldValues').mockImplementation(async (_team, _source, fieldName, fieldType) => ({
    status: 'success',
    data: {
      field_name: fieldName, field_type: fieldType, is_low_cardinality: false,
      values: [{ value: `${fieldName}-fragment`, count: 1 }],
      total_distinct: 212695,
    },
  }))
  const pinia = createPinia()
  setActivePinia(pinia)
  useExploreStore().setWindow({ kind: "relative", spec: "15m" })
  const fields = [{ name: 'msg', type: 'String' }, { name: 'request_id', type: 'String' }]
  const host = document.createElement('div')
  document.body.appendChild(host)
  const app = createApp({ render: () => h(FieldSideBar, { fields, expanded: true, sourceId: 1, teamId: 1 }) })
  app.use(pinia)
  app.use(i18n)
  const trigger = (name: string) => [...host.querySelectorAll<HTMLButtonElement>('[data-slot="collapsible-trigger"]')]
    .find(button => button.textContent?.includes(name))
  try {
    app.mount(host)
    await flush()
    expect(trigger('msg')?.textContent).toContain('String')
    expect(trigger('msg')?.textContent).not.toContain('click')

    trigger('msg')?.click()
    await flush()
    expect(getFieldValues).not.toHaveBeenCalled()
    expect(host.querySelector('[data-too-many-values]')?.textContent).toContain('Too many distinct values')

    trigger('request_id')?.click()
    await flush()
    expect(getFieldValues).toHaveBeenCalledOnce()
    expect(host.textContent).not.toContain('request_id-fragment')
    expect(host.textContent).toContain(`${(212695).toLocaleString()} distinct values: too many to list`)
  } finally {
    app.unmount()
  }
})

it('preloads Loki stream label values in one request and loads a label it skips on click', async () => {
  const labelValues = (field: string, values: string[]) => ({
    field_name: field, field_type: 'label', is_low_cardinality: true,
    values: values.map(value => ({ value, count: 0 })), total_distinct: values.length,
  })
  // The preload covers app and level only, as when pod is past its 30-label cap.
  const getAllFieldValues = vi.spyOn(sourcesApi, 'getAllFieldValues').mockResolvedValue({
    status: 'success',
    data: { app: labelValues('app', ['api', 'web']), level: labelValues('level', ['error', 'info']) },
  })
  const getFieldValues = vi.spyOn(sourcesApi, 'getFieldValues').mockImplementation(async (_team, _source, fieldName, fieldType) => ({
    status: 'success',
    data: { field_name: fieldName, field_type: fieldType, is_low_cardinality: true, values: [{ value: 'pod-a', count: 7 }], total_distinct: 1 },
  }))
  const pinia = createPinia()
  setActivePinia(pinia)
  useExploreStore().setWindow({ kind: "relative", spec: "15m" })
  const fields = [
    { name: 'app', type: 'label' }, { name: 'level', type: 'label' },
    { name: 'pod', type: 'label' }, { name: 'trace_id', type: 'String' },
  ]
  const host = document.createElement('div')
  document.body.appendChild(host)
  const app = createApp({ render: () => h(FieldSideBar, { fields, expanded: true, sourceId: 1, teamId: 1 }) })
  app.use(pinia)
  app.use(i18n)
  const trigger = (name: string) => [...host.querySelectorAll<HTMLButtonElement>('[data-slot="collapsible-trigger"]')]
    .find(button => button.textContent?.includes(name))
  const valueButton = (value: string) => [...host.querySelectorAll<HTMLButtonElement>('button[title]')]
    .find(button => button.title.endsWith(`"${value}"`))
  try {
    app.mount(host)
    await flush()
    expect(getAllFieldValues).toHaveBeenCalledOnce()
    expect(getFieldValues).not.toHaveBeenCalled()
    // Index values have no counts, so a value row shows no count.
    expect(valueButton('api')?.textContent?.trim()).toBe('api')
    expect(valueButton('error')?.textContent?.trim()).toBe('error')

    trigger('pod')?.click()
    await flush()
    expect(getFieldValues).toHaveBeenCalledOnce()
    expect(getFieldValues.mock.calls[0][2]).toBe('pod')
    expect(valueButton('pod-a')?.textContent).toContain('7')
    expect(getAllFieldValues).toHaveBeenCalledOnce()
  } finally {
    app.unmount()
  }
})

it('toggles a field between adding its column and hiding it', async () => {
  vi.spyOn(sourcesApi, 'getFieldValues').mockImplementation(async (_team, _source, fieldName, fieldType) => ({
    status: 'success',
    data: { field_name: fieldName, field_type: fieldType, is_low_cardinality: false, values: [], total_distinct: 0 },
  }))
  const pinia = createPinia()
  setActivePinia(pinia)
  const added: string[] = []
  const removed: string[] = []
  const state = reactive({ shownColumns: ['level'] as string[] })
  const host = document.createElement('div')
  document.body.appendChild(host)
  const app = createApp({
    render: () => h(FieldSideBar, {
      fields: [{ name: 'level', type: 'String' }, { name: 'service', type: 'String' }, { name: 'tags', type: 'Array(String)' }],
      expanded: true,
      sourceId: 1,
      teamId: 1,
      shownColumns: state.shownColumns,
      onAddColumn: (field: string) => added.push(field),
      onRemoveColumn: (field: string) => removed.push(field),
    }),
  })
  app.use(pinia)
  app.use(i18n)
  const toggle = (field: string) => {
    const button = host.querySelector<HTMLButtonElement>(`[data-column-toggle][aria-label$=": ${field}"]`)
    if (!button) throw new Error(`Column toggle for ${field} was not rendered`)
    return button
  }
  try {
    app.mount(host)
    await flush()
    expect(toggle('level').getAttribute('aria-pressed')).toBe('true')
    expect(toggle('level').getAttribute('aria-label')).toBe('Hide column: level')
    expect(toggle('service').getAttribute('aria-pressed')).toBe('false')
    expect(toggle('service').getAttribute('aria-label')).toBe('Add as column: service')

    toggle('level').click()
    toggle('service').click()
    // Fields without value lookups get the toggle too.
    toggle('tags').click()
    expect(removed).toEqual(['level'])
    expect(added).toEqual(['service', 'tags'])

    state.shownColumns = ['service']
    await flush()
    expect(toggle('level').getAttribute('aria-pressed')).toBe('false')
    expect(toggle('service').getAttribute('aria-pressed')).toBe('true')
  } finally {
    app.unmount()
    host.remove()
  }
})

it('lists the fields the query filters on first, under In query', async () => {
  vi.spyOn(sourcesApi, 'getFieldValues').mockImplementation(async (_team, _source, fieldName, fieldType) => ({
    status: 'success',
    data: { field_name: fieldName, field_type: fieldType, is_low_cardinality: false, values: [], total_distinct: 0 },
  }))
  const pinia = createPinia()
  setActivePinia(pinia)
  const state = reactive({
    fields: [
      { name: 'host', type: 'String' },
      { name: 'level', type: 'String' },
      { name: 'log', type: 'String' },
      { name: 'service', type: 'String' },
    ],
    queryFields: ['service', 'log.status'] as string[],
  })
  const host = document.createElement('div')
  document.body.appendChild(host)
  const app = createApp({ render: () => h(FieldSideBar, { fields: state.fields, expanded: true, sourceId: 1, teamId: 1, queryFields: state.queryFields }) })
  app.use(pinia)
  app.use(i18n)
  const groupFields = (id: string) => [...host.querySelectorAll(`[data-field-group="${id}"] [data-slot="collapsible"]`)]
    .map(row => row.textContent ?? '')
  try {
    app.mount(host)
    await flush()
    const groups = [...host.querySelectorAll<HTMLElement>('[data-field-group]')].map(group => group.dataset.fieldGroup)
    expect(groups[0]).toBe('query')
    expect(host.querySelector('[data-field-group="query"]')?.textContent).toContain('In query')
    // A nested path such as log.status brings its top-level column.
    const inQuery = groupFields('query')
    expect(inQuery).toHaveLength(2)
    expect(inQuery.some(text => text.includes('service'))).toBe(true)
    expect(inQuery.some(text => text.includes('log'))).toBe(true)
    // A field appears once, in the In query group only.
    expect(host.querySelectorAll('[data-slot="collapsible"]')).toHaveLength(4)

    state.queryFields = []
    await flush()
    expect(host.querySelector('[data-field-group="query"]')).toBeNull()
  } finally {
    app.unmount()
    host.remove()
  }
})

it('matches LogsQL query fields by their whole name', async () => {
  vi.spyOn(sourcesApi, 'getFieldValues').mockImplementation(async (_team, _source, fieldName, fieldType) => ({
    status: 'success',
    data: { field_name: fieldName, field_type: fieldType, is_low_cardinality: false, values: [], total_distinct: 0 },
  }))
  const pinia = createPinia()
  setActivePinia(pinia)
  const fields = [
    { name: 'http', type: 'String' },
    { name: 'http.method', type: 'String' },
    { name: 'level', type: 'String' },
  ]
  const host = document.createElement('div')
  document.body.appendChild(host)
  const app = createApp({ render: () => h(FieldSideBar, { fields, expanded: true, sourceId: 1, teamId: 1, queryFields: ['http.method'], queryFieldsLanguage: 'logsql' }) })
  app.use(pinia)
  app.use(i18n)
  try {
    app.mount(host)
    await flush()
    const inQuery = [...host.querySelectorAll('[data-field-group="query"] [data-slot="collapsible"]')].map(row => row.textContent ?? '')
    expect(inQuery).toHaveLength(1)
    expect(inQuery[0]).toContain('http.method')
  } finally {
    app.unmount()
    host.remove()
  }
})

function mountSidebar(getProps: () => InstanceType<typeof FieldSideBar>['$props']) {
  const host = document.createElement('div')
  document.body.appendChild(host)
  const pinia = createPinia()
  setActivePinia(pinia)
  useExploreStore().setWindow({ kind: 'relative', spec: '15m' })
  const app = createApp({ render: () => h(FieldSideBar, getProps()) })
  app.use(pinia)
  app.use(i18n)
  app.mount(host)
  return {
    host,
    notInResults: () => [...host.querySelectorAll('button')].find(button =>
      button.textContent?.trim().startsWith('Not in results')
    ),
    searchFor: async (value: string) => {
      const input = host.querySelector('input')
      if (!input) throw new Error('Search input was not rendered')
      input.value = value
      input.dispatchEvent(new Event('input', { bubbles: true }))
      await flush()
    },
    cleanup: () => {
      app.unmount()
      host.remove()
    },
  }
}

it('puts empty fields last, keeping query fields and fields with values visible', async () => {
  const fields = ['query_only', 'missing', 'blank', 'nullable', 'status', 'sampled', 'flag', 'http.method']
    .map(name => ({ name, type: 'String' }))
  const { host, notInResults, cleanup } = mountSidebar(() => ({
    fields,
    expanded: true,
    queryFields: ['query_only'],
    loadedRows: [
      { query_only: '', blank: '', nullable: null, status: 0, sampled: '', flag: false },
      { blank: null, sampled: 'available', 'http.method': 'GET' },
    ],
  }))
  try {
    const groups = [...host.querySelectorAll('[data-field-group]')]
    expect(groups[0]?.textContent).toContain('In query')
    expect(groups[0]?.querySelector('[title="query_only"]')).not.toBeNull()
    expect(groups.at(-1)?.textContent).toContain('Not in results')
    expect(notInResults()?.getAttribute('aria-expanded')).toBe('false')
    expect(notInResults()?.textContent).toMatch(/3\s*$/)
    expect(host.querySelector('[title="missing"]')).toBeNull()
    expect(host.querySelector('[data-field-render-hint]')).toBeNull()

    notInResults()?.click()
    await flush()
    expect(notInResults()?.getAttribute('aria-expanded')).toBe('true')
    const emptyFields = [...(groups.at(-1)?.querySelectorAll('[data-slot="collapsible-trigger"] span[title]') ?? [])]
      .map(field => field.textContent?.trim())
    expect(emptyFields).toEqual(['missing', 'blank', 'nullable'])
    for (const field of ['status', 'sampled', 'flag', 'http.method']) {
      expect(host.querySelector(`[title="${field}"]`)).not.toBeNull()
    }
  } finally {
    cleanup()
  }
})

it('groups an all-empty sample and restores the regular field groups when there are zero rows', async () => {
  const fields = [{ name: 'host', type: 'String' }, { name: 'body', type: 'String' }]
  const state = reactive<{ loadedRows: LogRow[] }>({ loadedRows: [{ host: null, body: '' }, {}] })
  const { host, notInResults, cleanup } = mountSidebar(() => ({ fields, expanded: true, loadedRows: state.loadedRows }))
  try {
    expect(host.querySelectorAll('[data-field-group]')).toHaveLength(1)
    expect(notInResults()?.getAttribute('aria-expanded')).toBe('false')
    expect(notInResults()?.textContent).toMatch(/2\s*$/)

    state.loadedRows = []
    await flush()
    expect(notInResults()).toBeUndefined()
    expect(host.querySelector('[data-field-group="core"] [title="body"]')).not.toBeNull()
    expect(host.querySelector('[data-field-group="context"] [title="host"]')).not.toBeNull()
  } finally {
    cleanup()
  }
})

it('groups empty maps and arrays while retaining populated collections and whitespace', async () => {
  const fields = [
    { name: 'LogAttributes', type: 'Map(String, String)' },
    { name: 'ResourceAttributes', type: 'Map(String, String)' },
    { name: 'empty_tags', type: 'Array(String)' },
    { name: 'tags', type: 'Array(String)' },
    { name: 'message', type: 'String' },
  ]
  const { host, notInResults, cleanup } = mountSidebar(() => ({
    fields, expanded: true,
    loadedRows: [
      { LogAttributes: {}, ResourceAttributes: {}, empty_tags: [], tags: [], message: ' ' },
      { ResourceAttributes: { env: 'dev' }, tags: ['a'] },
    ],
  }))
  try {
    expect(notInResults()?.textContent).toMatch(/2\s*$/)
    notInResults()?.click()
    await flush()
    const group = host.querySelector('[data-field-group="notInResults"]')
    expect(group?.querySelector('[title="LogAttributes"]')).not.toBeNull()
    expect(group?.querySelector('[title="empty_tags"]')).not.toBeNull()
    for (const field of ['ResourceAttributes', 'tags', 'message']) {
      expect(host.querySelector(`[data-field-group]:not([data-field-group="notInResults"]) [title="${field}"]`)).not.toBeNull()
    }
  } finally {
    cleanup()
  }
})

it('shows empty fields on expansion even when populated fields fill the render limit', async () => {
  const populated = Array.from({ length: 101 }, (_, index) => ({ name: `populated_${index}`, type: 'String' }))
  const missing = Array.from({ length: 101 }, (_, index) => ({ name: `missing_${index}`, type: 'String' }))
  const fields = [...populated, ...missing]
  const loadedRows = [Object.fromEntries(populated.map(field => [field.name, 'available']))]
  const { host, notInResults, cleanup } = mountSidebar(() => ({ fields, expanded: true, loadedRows }))
  try {
    notInResults()?.click()
    await flush()
    const group = host.querySelector('[data-field-group="notInResults"]')
    expect(group?.querySelectorAll('[data-slot="collapsible-trigger"]')).toHaveLength(100)
    expect(host.querySelector('[title="populated_100"]')).toBeNull()
    expect(group?.querySelector('[title="missing_100"]')).toBeNull()

    host.querySelector<HTMLButtonElement>('[data-field-render-hint] button')?.click()
    await flush()
    expect(group?.querySelector('[title="missing_100"]')).not.toBeNull()
    expect(host.querySelector('[data-field-render-hint]')).toBeNull()
  } finally {
    cleanup()
  }
}, WIDE_MOUNT_TIMEOUT_MS)

it('opens the group during search, supports its field actions, and restores the prior disclosure', async () => {
  vi.spyOn(sourcesApi, 'getFieldValues').mockImplementation(async (_team, _source, fieldName, fieldType) => ({
    status: 'success',
    data: {
      field_name: fieldName, field_type: fieldType, is_low_cardinality: false,
      values: [{ value: 'older-sample', count: 1 }], total_distinct: 1,
    },
  }))
  const fields = ['service', 'host', 'region'].map(name => ({ name, type: 'String' }))
  const onAddFilter = vi.fn()
  const onAddColumn = vi.fn()
  const onRemoveColumn = vi.fn()
  const state = reactive<{ shownColumns: string[] }>({ shownColumns: [] })
  const { host, notInResults, searchFor, cleanup } = mountSidebar(() => ({
    fields, expanded: true, loadedRows: [{ service: 'api' }], sourceId: 1, teamId: 1,
    shownColumns: state.shownColumns, onAddFilter, onAddColumn, onRemoveColumn,
  }))
  try {
    expect(notInResults()?.getAttribute('aria-expanded')).toBe('false')
    await searchFor('region')
    expect(notInResults()?.textContent).toMatch(/1\s*$/)
    expect(notInResults()?.getAttribute('aria-expanded')).toBe('true')
    expect(notInResults()?.querySelector('svg')?.classList.contains('rotate-90')).toBe(true)
    const group = host.querySelector('[data-field-group="notInResults"]')
    expect(group?.querySelector('[title="region"]')).not.toBeNull()
    expect(host.querySelector('[title="host"]')).toBeNull()
    group?.querySelector<HTMLButtonElement>('[data-slot="collapsible-trigger"]')?.click()
    await flush()
    group?.querySelector<HTMLButtonElement>(`button[title='region="older-sample"']`)?.click()
    group?.querySelector<HTMLButtonElement>(`button[aria-label='Exclude: region!="older-sample"']`)?.click()
    expect(onAddFilter.mock.calls).toEqual([['region', 'older-sample', '='], ['region', 'older-sample', '!=']])

    group?.querySelector<HTMLButtonElement>('[aria-label="Add as column: region"]')?.click()
    expect(onAddColumn).toHaveBeenCalledExactlyOnceWith('region')
    state.shownColumns = ['region']
    await flush()
    group?.querySelector<HTMLButtonElement>('[aria-label="Hide column: region"]')?.click()
    expect(onRemoveColumn).toHaveBeenCalledExactlyOnceWith('region')

    await searchFor('')
    expect(notInResults()?.getAttribute('aria-expanded')).toBe('false')
    expect(group?.querySelector('[title="region"]')).toBeNull()
    notInResults()?.click()
    await searchFor('region')
    await searchFor('')
    expect(notInResults()?.getAttribute('aria-expanded')).toBe('true')
    expect(group?.querySelector('[title="region"]')).not.toBeNull()
  } finally {
    cleanup()
  }
})
