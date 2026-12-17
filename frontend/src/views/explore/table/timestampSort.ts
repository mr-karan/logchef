function timestampKey(value: unknown): bigint | null {
  if (value instanceof Date) {
    const milliseconds = value.getTime()
    return Number.isFinite(milliseconds) ? BigInt(milliseconds) * 1_000_000n : null
  }
  if (typeof value !== 'string') return null
  const match = /^(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})$/.exec(value)
  if (!match) return null
  const seconds = Date.parse(`${match[1]}${match[3]}`)
  if (!Number.isFinite(seconds)) return null
  return BigInt(seconds) * 1_000_000n + BigInt((match[2] ?? '').padEnd(9, '0'))
}

type TimestampRow = { getValue(columnId: string): unknown }

export function createTimestampSort(columnId: string) {
  // TanStack caches cell values for the lifetime of a row. Share that lifetime
  // without retaining rows from previous results.
  const keys = new WeakMap<TimestampRow, bigint | null>()
  function key(row: TimestampRow) {
    const cached = keys.get(row)
    if (cached !== undefined) return cached
    const parsed = timestampKey(row.getValue(columnId))
    keys.set(row, parsed)
    return parsed
  }

  return (left: TimestampRow, right: TimestampRow): number => {
    const leftKey = key(left)
    const rightKey = key(right)
    if (leftKey === rightKey) return 0
    if (leftKey === null) return -1
    if (rightKey === null) return 1
    return leftKey < rightKey ? -1 : 1
  }
}
