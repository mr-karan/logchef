const IDENT_START = /[A-Za-z_@]/
const IDENT_CHAR = /[\w.@-]/
// A pipe that starts with `filter` or `where` holds a filter expression.
const FILTER_PIPE = /^\s*(?:filter|where)\b/i
// LogsQL pipe names and aliases. These pipes name fields in other roles, such
// as the projection in `fields a, b`. VictoriaLogs reads a pipe that starts
// with a filter instead, such as `| _msg:="1"` or `| NOT level:debug`, as a
// filter pipe.
const OTHER_PIPES = new Set([
  'block_stats', 'blocks_count', 'coalesce', 'collapse_nums', 'copy', 'cp', 'decolorize', 'delete', 'del', 'rm',
  'drop', 'drop_empty_fields', 'extract', 'extract_regexp', 'facets', 'field_names', 'field_values', 'fields',
  'keep', 'first', 'format', 'generate_sequence', 'hash', 'join', 'json_array_concat', 'json_array_len', 'last',
  'len', 'limit', 'head', 'math', 'eval', 'offset', 'skip', 'pack_json', 'pack_logfmt', 'query_stats', 'rename',
  'mv', 'replace', 'replace_regexp', 'running_stats', 'sample', 'set_stream_fields', 'sort', 'order', 'split',
  'stats', 'stats_remote', 'by', 'stream_context', 'time_add', 'top', 'total_stats', 'union', 'uniq',
  'unpack_json', 'unpack_logfmt', 'unpack_syslog', 'unpack_words', 'unroll',
])

// The filter expression a pipe holds, or null for a pipe of another kind.
// A pipe may leave out `stats`, starting with `by (...)`, `(...)` or a stats
// function such as `count()`. `NOT(...)` negates a filter, as in
// VictoriaLogs, which reads `not` as a filter operator.
function pipeFilter(pipe: string): string | null {
  const keyword = FILTER_PIPE.exec(pipe)
  if (keyword) return pipe.slice(keyword[0].length)
  if (/^\s*\(/.test(pipe)) return null
  const word = /^\s*([A-Za-z_]\w*)(\()?/.exec(pipe)
  if (!word || word[1].toLowerCase() === 'not') return pipe
  return word[2] || OTHER_PIPES.has(word[1].toLowerCase()) ? null : pipe
}

// Index just past the string literal that starts at `start`. Double- and
// single-quoted strings take backslash escapes; backtick strings take none.
function stringEnd(text: string, start: number): number {
  const quote = text[start]
  let i = start + 1
  while (i < text.length && text[i] !== quote) i += quote !== '`' && text[i] === '\\' ? 2 : 1
  return Math.min(i + 1, text.length)
}

function unquote(literal: string): string {
  const body = literal.slice(1, literal.length > 1 && literal.endsWith(literal[0]) ? -1 : undefined)
  return literal[0] === '`' ? body : body.replace(/\\(.)/g, '$1')
}

// The query split at its top-level pipes, without comments, which run from #
// to the end of the line. A pipe inside parentheses belongs to a subquery such
// as in(* | fields id) and stays in its part.
function pipeParts(query: string): string[] {
  const parts: string[] = []
  let part = ''
  let depth = 0
  let i = 0
  while (i < query.length) {
    const char = query[i]
    if (char === '"' || char === "'" || char === '`') {
      const end = stringEnd(query, i)
      part += query.slice(i, end)
      i = end
      continue
    }
    if (char === '#') {
      const newline = query.indexOf('\n', i)
      i = newline < 0 ? query.length : newline
      continue
    }
    if (char === '(') depth++
    else if (char === ')') depth--
    else if (char === '|' && depth === 0) {
      parts.push(part)
      part = ''
      i++
      continue
    }
    part += char
    i++
  }
  parts.push(part)
  return parts
}

// Index of the parenthesis that closes the one at `open`, or the text length.
function closingParen(text: string, open: number): number {
  let depth = 0
  let i = open
  while (i < text.length) {
    const char = text[i]
    if (char === '"' || char === "'" || char === '`') {
      i = stringEnd(text, i)
      continue
    }
    if (char === '(') depth++
    else if (char === ')' && --depth === 0) return i
    i++
  }
  return text.length
}

// Adds the names in front of a colon in a filter expression, such as `level`
// in `level:error` or `service :="api"`. A subquery in parentheses, such as
// in(* | fields user), is read as a query of its own.
function addFilterFields(filter: string, found: Set<string>) {
  let i = 0
  while (i < filter.length) {
    const char = filter[i]
    let end: number
    let name: string
    if (char === '(') {
      const close = closingParen(filter, i)
      const inner = filter.slice(i + 1, close)
      if (pipeParts(inner).length > 1) {
        for (const field of logsqlFilterFields(inner)) found.add(field)
        i = close + 1
      } else {
        i++
      }
      continue
    }
    if (char === '"' || char === "'" || char === '`') {
      end = stringEnd(filter, i)
      name = unquote(filter.slice(i, end))
    } else if (IDENT_START.test(char) && !/[\w.@]/.test(filter[i - 1] ?? ' ')) {
      end = i
      while (end < filter.length && IDENT_CHAR.test(filter[end])) end++
      name = filter.slice(i, end)
    } else {
      i++
      continue
    }
    let next = end
    while (/\s/.test(filter[next] ?? '')) next++
    if (filter[next] === ':' && name) found.add(name)
    i = end
  }
}

// Field names a LogsQL query filters on: a bare or quoted name before a colon,
// in the filter expression ahead of the pipes and in filter pipes, so
// `| filter status:500` and `| status:500` count. The caller keeps only names
// the source knows, which drops a stray match such as the hour in an unquoted
// `12:30`.
export function logsqlFilterFields(query: string): string[] {
  const found = new Set<string>()
  const [filter, ...pipes] = pipeParts(query)
  addFilterFields(filter, found)
  for (const pipe of pipes) {
    const pipeFilterText = pipeFilter(pipe)
    if (pipeFilterText !== null) addFilterFields(pipeFilterText, found)
  }
  return [...found]
}
