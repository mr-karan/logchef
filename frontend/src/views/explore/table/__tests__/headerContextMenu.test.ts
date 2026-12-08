import { createApp, nextTick } from 'vue'
import { i18n } from '@/i18n'
import { createPinia } from 'pinia'
import { afterEach, expect, it, vi } from 'vitest'
import DataTable from '../data-table.vue'

afterEach(() => {
  localStorage.clear()
  document.body.innerHTML = ''
})

function mountTable(names: string[], shown: string[][], timestampField?: string) {
  const host = document.createElement('div')
  document.body.appendChild(host)
  const app = createApp(DataTable, {
    columns: names.map(name => ({ name, type: 'String' })),
    data: [Object.fromEntries(names.map(name => [name, `${name}-value`]))],
    sourceId: `header-menu-${names.join('-')}`,
    teamId: null,
    timestampField,
    onShownColumns: (columns: string[]) => shown.push(columns),
  })
  app.use(createPinia())
  app.use(i18n)
  app.mount(host)
  return { host, unmount: () => { app.unmount(); host.remove() } }
}

async function openHeaderMenu(host: HTMLElement, column: string) {
  const header = host.querySelector(`thead th[data-column-id="${column}"]`)
  if (!header) throw new Error(`Header ${column} was not rendered`)
  header.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 10, clientY: 10 }))
  await nextTick()
  await nextTick()
  const menu = document.querySelector<HTMLElement>('[data-header-menu]')
  if (!menu) throw new Error('Header menu did not open')
  return menu
}

const headerIds = (host: HTMLElement) => [...host.querySelectorAll<HTMLElement>('thead th[data-column-id]')].map(th => th.dataset.columnId)

it('hides a column from the header context menu', async () => {
  const shown: string[][] = []
  const { host, unmount } = mountTable(['level', 'service', 'host'], shown)
  try {
    await nextTick()
    expect(headerIds(host)).toContain('service')
    expect(shown.at(-1)).toContain('service')

    const menu = await openHeaderMenu(host, 'service')
    // The header menu replaces the cell menu; it has no cell actions.
    expect(document.querySelector('[data-cell-menu]')).toBeNull()
    const hide = menu.querySelector<HTMLElement>('[data-hide-column]')
    expect(hide?.textContent).toContain('Hide column')
    hide?.click()
    await nextTick()

    expect(headerIds(host)).not.toContain('service')
    expect(shown.at(-1)).not.toContain('service')
  } finally {
    unmount()
  }
})

it('keeps the last shown column', async () => {
  const { host, unmount } = mountTable(['level'], [])
  try {
    await nextTick()
    const menu = await openHeaderMenu(host, 'level')
    const hide = menu.querySelector<HTMLElement>('[data-hide-column]')
    expect(hide?.hasAttribute('data-disabled')).toBe(true)
    hide?.click()
    await nextTick()
    expect(headerIds(host)).toEqual(['level'])
  } finally {
    unmount()
  }
})

it('opens the header menu from the keyboard on every header', async () => {
  const { host, unmount } = mountTable(['_time', 'level', 'service'], [], '_time')
  try {
    await nextTick()
    const headers = [...host.querySelectorAll<HTMLElement>('thead th[data-column-id]')]
    expect(headers.map(th => th.dataset.columnId)).toEqual(['_time', 'level', 'service'])

    const time = headers[0]
    time.focus()
    expect(document.activeElement).toBe(time)
    time.dispatchEvent(new KeyboardEvent('keydown', { key: 'ContextMenu', bubbles: true, cancelable: true }))
    await nextTick()
    await nextTick()
    const menu = document.querySelector<HTMLElement>('[data-header-menu]')
    expect(menu?.querySelector('[data-hide-column]')).not.toBeNull()
    menu?.querySelector<HTMLElement>('[data-hide-column]')?.click()
    await nextTick()
    expect(headerIds(host)).toEqual(['level', 'service'])

    const level = host.querySelector<HTMLElement>('thead th[data-column-id="level"]')!
    level.focus()
    level.dispatchEvent(new KeyboardEvent('keydown', { key: 'F10', shiftKey: true, bubbles: true, cancelable: true }))
    await nextTick()
    await nextTick()
    document.querySelector<HTMLElement>('[data-header-menu] [data-hide-column]')?.click()
    await nextTick()
    expect(headerIds(host)).toEqual(['service'])
  } finally {
    unmount()
  }
})

const key = (element: Element, init: KeyboardEventInit) =>
  element.dispatchEvent(new KeyboardEvent('keydown', { bubbles: true, cancelable: true, ...init }))
const tabStops = (host: HTMLElement) => [...host.querySelectorAll<HTMLElement>('thead th[data-column-id]')].filter(th => th.tabIndex === 0).map(th => th.dataset.columnId)
const focusedColumn = () => (document.activeElement as HTMLElement | null)?.dataset.columnId

it('makes the header row one tab stop and moves between headers with the arrow keys, Home and End', async () => {
  const { host, unmount } = mountTable(['_time', 'level', 'service', 'host'], [], '_time')
  try {
    await nextTick()
    expect(tabStops(host)).toEqual(['_time'])
    const header = (column: string) => host.querySelector<HTMLElement>(`thead th[data-column-id="${column}"]`)!
    header('_time').focus()

    key(header('_time'), { key: 'ArrowRight' })
    await nextTick()
    expect(focusedColumn()).toBe('level')
    expect(tabStops(host)).toEqual(['level'])

    key(header('level'), { key: 'End' })
    await nextTick()
    expect(focusedColumn()).toBe('host')
    key(header('host'), { key: 'ArrowRight' })
    expect(focusedColumn()).toBe('host')

    key(header('host'), { key: 'ArrowLeft' })
    await nextTick()
    expect(focusedColumn()).toBe('service')
    key(header('service'), { key: 'Home' })
    await nextTick()
    expect(focusedColumn()).toBe('_time')
    key(header('_time'), { key: 'ArrowLeft' })
    expect(focusedColumn()).toBe('_time')
    expect(tabStops(host)).toEqual(['_time'])
  } finally {
    unmount()
  }
})

it('moves focus to the next header after Hide column, or the previous one for the last header', async () => {
  const { host, unmount } = mountTable(['level', 'service', 'host'], [])
  try {
    await nextTick()
    const hideFromKeyboard = async (column: string) => {
      const th = host.querySelector<HTMLElement>(`thead th[data-column-id="${column}"]`)!
      th.focus()
      key(th, { key: 'ContextMenu' })
      await nextTick()
      await nextTick()
      document.querySelector<HTMLElement>('[data-header-menu] [data-hide-column]')?.click()
      await vi.waitFor(() => expect(headerIds(host)).not.toContain(column))
      await nextTick()
    }

    await hideFromKeyboard('level')
    await vi.waitFor(() => expect(focusedColumn()).toBe('service'))
    expect(tabStops(host)).toEqual(['service'])

    await hideFromKeyboard('host')
    await vi.waitFor(() => expect(focusedColumn()).toBe('service'))
    expect(tabStops(host)).toEqual(['service'])
  } finally {
    unmount()
  }
})
