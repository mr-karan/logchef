// Builds VictoriaLogs LogsQL filters from table and row actions, the native
// counterpart of utils/logchefql/filters. It edits query text and does not
// validate it: VictoriaLogs reports a malformed query when it runs.
import { quoteValue, type FilterOperator } from '@/utils/logchefql/filters'

const BARE_FIELD = /^[a-zA-Z_][a-zA-Z0-9_.]*$/
const REGEX_SPECIAL = /[\\.+*?()|[\]{}^$]/g

// Table cells name a column as is; the expanded row names it as a LogchefQL
// path, which quotes names such as "http.status". VictoriaLogs stores nested
// JSON flattened, so a single quoted segment is the column name.
export function logsqlColumn(field: string): string {
  const quoted = /^"((?:[^"\\]|\\.)*)"$/.exec(field)
  return quoted ? quoted[1].replace(/\\(.)/g, '$1') : field
}

export function logsqlField(field: string): string {
  const name = logsqlColumn(field)
  return BARE_FIELD.test(name) ? name : quoteValue(name)
}

function exactValue(value: unknown): string {
  if (value === null || value === undefined) return '""'
  if (typeof value === 'number' || typeof value === 'boolean') return String(value)
  return quoteValue(typeof value === 'string' ? value : JSON.stringify(value))
}

function textValue(value: unknown): string {
  if (value === null || value === undefined) return ''
  return typeof value === 'string' ? value : JSON.stringify(value)
}

export function escapeRegex(text: string): string {
  return text.replace(REGEX_SPECIAL, '\\$&')
}

// `=` is an exact match, `~` matches the literal text anywhere in the value,
// and the comparisons are LogsQL range filters. A missing field reads as "".
export function buildLogsqlFilter(field: string, operator: FilterOperator, value: unknown): string {
  const name = logsqlField(field)
  switch (operator) {
    case '=': return `${name}:=${exactValue(value)}`
    case '!=': return `NOT ${name}:=${exactValue(value)}`
    case '~': return `${name}:~${quoteValue(escapeRegex(textValue(value)))}`
    case '!~': return `NOT ${name}:~${quoteValue(escapeRegex(textValue(value)))}`
    default: return `${name}:${operator}${exactValue(value)}`
  }
}

// Hides the parts of a query that are not LogsQL syntax, keeping every index
// in place: the text of a quoted string becomes "x", and a comment, which runs
// from # to the end of the line, becomes "#". Double- and single-quoted
// strings take backslash escapes; backtick strings take none.
function maskLiterals(query: string): string {
  let masked = ''
  let i = 0
  while (i < query.length) {
    const char = query[i]
    if (char === '"' || char === "'" || char === '`') {
      let end = i + 1
      while (end < query.length && query[end] !== char) end += char !== '`' && query[end] === '\\' ? 2 : 1
      end = Math.min(end + 1, query.length)
      masked += 'x'.repeat(end - i)
      i = end
    } else if (char === '#') {
      const newline = query.indexOf('\n', i)
      const end = newline < 0 ? query.length : newline
      masked += '#'.repeat(end - i)
      i = end
    } else {
      masked += char
      i++
    }
  }
  return masked
}

// Index of the first pipe outside strings, comments and parentheses, or -1.
// A pipe inside parentheses belongs to a subquery such as in(* | fields id).
function pipeIndex(query: string): number {
  const masked = maskLiterals(query)
  let depth = 0
  for (let i = 0; i < masked.length; i++) {
    const char = masked[i]
    if (char === '(') depth++
    else if (char === ')') depth--
    else if (char === '|' && depth === 0) return i
  }
  return -1
}

// True when `or` appears outside strings, comments and parentheses.
function hasTopLevelOr(filter: string): boolean {
  const masked = maskLiterals(filter)
  let depth = 0
  for (let i = 0; i < masked.length; i++) {
    const char = masked[i]
    if (char === '(') {
      depth++
    } else if (char === ')') {
      depth--
    } else if (depth === 0 && /\s/.test(masked[i - 1] ?? ' ') && /^or(?=[\s(])/i.test(masked.slice(i))) {
      return true
    }
  }
  return false
}

// True when the last line of the text ends in a comment, so anything written
// after it on the same line would be commented out.
function endsInComment(text: string): boolean {
  const masked = maskLiterals(text)
  return masked.slice(masked.lastIndexOf('\n') + 1).includes('#')
}

// Joins two parts of a query, on a new line when the first ends in a comment.
function join(left: string, right: string): string {
  return `${left}${endsInComment(left) ? '\n' : ' '}${right}`
}

// Where a clicked value comes from. A table cell or an expanded row shows a
// value after the query's pipes; the sidebar lists values stored in the source.
export type LogsqlValueOrigin = 'result' | 'source'

// Adds a filter to the filter expression, where LogsQL reads whitespace as
// "and" and a bare `*` matches everything.
function addToWhere(where: string, filter: string): string {
  if (!where || where === '*') return filter
  const grouped = hasTopLevelOr(where) ? `(${where}${endsInComment(where) ? '\n' : ''})` : where
  return join(grouped, filter)
}

// Adds a filter to the query. Without pipes it joins the filter expression.
// With pipes, a result value goes last as `| filter`, since a pipe can create a
// field or rewrite a stored one and only a filter after the pipes matches what
// the table shows. A source value goes ahead of the first pipe, since the
// pipes may drop or aggregate the field it tests.
export function appendLogsqlFilter(query: string, filter: string, origin: LogsqlValueOrigin): string {
  const trimmed = query.trim()
  const pipe = pipeIndex(trimmed)
  if (pipe < 0) return addToWhere(trimmed, filter)
  if (origin === 'result') return join(trimmed, `| filter ${filter}`)
  return `${addToWhere(trimmed.slice(0, pipe).trim(), filter)} ${trimmed.slice(pipe)}`
}
