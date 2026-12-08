import { describe, expect, it } from 'vitest'
import { appendLogsqlFilter, buildLogsqlFilter, escapeRegex, logsqlColumn, logsqlField } from './filters'

describe('logsqlField', () => {
  it('keeps simple and dotted names bare and quotes the rest', () => {
    expect(logsqlField('level')).toBe('level')
    expect(logsqlField('_msg')).toBe('_msg')
    expect(logsqlField('http.status')).toBe('http.status')
    expect(logsqlField('user agent')).toBe('"user agent"')
    expect(logsqlField('k8s-pod')).toBe('"k8s-pod"')
  })

  it('reads a quoted LogchefQL segment as the column name', () => {
    expect(logsqlColumn('"http.status"')).toBe('http.status')
    expect(logsqlField('"http.status"')).toBe('http.status')
    expect(logsqlField('"say \\"hi\\""')).toBe('"say \\"hi\\""')
  })
})

describe('buildLogsqlFilter', () => {
  it('builds exact include and exclude filters', () => {
    expect(buildLogsqlFilter('level', '=', 'error')).toBe('level:="error"')
    expect(buildLogsqlFilter('level', '!=', 'error')).toBe('NOT level:="error"')
    expect(buildLogsqlFilter('status', '=', 500)).toBe('status:=500')
    expect(buildLogsqlFilter('user', '=', null)).toBe('user:=""')
  })

  it('escapes quotes and backslashes in values', () => {
    expect(buildLogsqlFilter('_msg', '=', 'say "hi" \\o/')).toBe('_msg:="say \\"hi\\" \\\\o/"')
  })

  it('matches contains filters as literal regex text', () => {
    expect(buildLogsqlFilter('_msg', '~', 'GET /api?id=1')).toBe('_msg:~"GET /api\\\\?id=1"')
    expect(buildLogsqlFilter('_msg', '!~', 'a.b')).toBe('NOT _msg:~"a\\\\.b"')
  })

  it('builds range comparisons', () => {
    expect(buildLogsqlFilter('duration', '>=', 100)).toBe('duration:>=100')
    expect(buildLogsqlFilter('duration', '<', 5)).toBe('duration:<5')
  })

  it('quotes field names that need it', () => {
    expect(buildLogsqlFilter('"user agent"', '=', 'curl')).toBe('"user agent":="curl"')
  })
})

describe('escapeRegex', () => {
  it('escapes RE2 metacharacters', () => {
    expect(escapeRegex('a.b*(c)|[d]{2}^$+?\\')).toBe('a\\.b\\*\\(c\\)\\|\\[d\\]\\{2\\}\\^\\$\\+\\?\\\\')
  })
})

describe('appendLogsqlFilter', () => {
  // Without pipes, both origins add to the filter expression.
  it('treats source and result values alike without pipes', () => {
    for (const query of ['', '*', 'error', 'a:=1 or b:=2', 'a:=1 # or b:=2', '_msg:~"a|b"', 'user_id:in(* | fields user_id) OR warn']) {
      expect(appendLogsqlFilter(query, 'c:=3', 'source')).toBe(appendLogsqlFilter(query, 'c:=3', 'result'))
    }
  })

  it('replaces an empty or match-all query', () => {
    expect(appendLogsqlFilter('', 'level:="error"', 'result')).toBe('level:="error"')
    expect(appendLogsqlFilter('  *  ', 'level:="error"', 'result')).toBe('level:="error"')
  })

  it('joins filters with whitespace when the query has no pipes', () => {
    expect(appendLogsqlFilter('error', 'NOT app:="api"', 'result')).toBe('error NOT app:="api"')
    expect(appendLogsqlFilter('level:="error" app:~"a|b"', 'c:=3', 'result')).toBe('level:="error" app:~"a|b" c:=3')
  })

  it('groups a top-level or', () => {
    expect(appendLogsqlFilter('a:=1 or b:=2', 'c:=3', 'result')).toBe('(a:=1 or b:=2) c:=3')
    expect(appendLogsqlFilter('a:=1 OR b:=2', 'c:=3', 'result')).toBe('(a:=1 OR b:=2) c:=3')
    expect(appendLogsqlFilter('(a:=1 or b:=2) d:=4', 'c:=3', 'result')).toBe('(a:=1 or b:=2) d:=4 c:=3')
    expect(appendLogsqlFilter('error:"or this"', 'c:=3', 'result')).toBe('error:"or this" c:=3')
  })

  // The table shows values after the pipes, so with any pipe the filter goes
  // last. Ahead of the pipes it would test the stored value instead.
  it('filters after the pipes when a pipe rewrites a stored field', () => {
    expect(appendLogsqlFilter('* | generate_sequence 3 | format "row-<_msg>" as _msg', '_msg:="row-1"', 'result'))
      .toBe('* | generate_sequence 3 | format "row-<_msg>" as _msg | filter _msg:="row-1"')
    expect(appendLogsqlFilter('error | format "<level>!" as level', 'level:="error!"', 'result'))
      .toBe('error | format "<level>!" as level | filter level:="error!"')
    expect(appendLogsqlFilter('* | math duration / 1000 as duration', 'duration:>=2', 'result'))
      .toBe('* | math duration / 1000 as duration | filter duration:>=2')
    expect(appendLogsqlFilter('* | rename host as service', 'service:="web-1"', 'result'))
      .toBe('* | rename host as service | filter service:="web-1"')
    expect(appendLogsqlFilter('* | extract "status=<status> " from _msg', 'status:=500', 'result'))
      .toBe('* | extract "status=<status> " from _msg | filter status:=500')
    expect(appendLogsqlFilter('* | unpack_json from _msg', 'level:="warn"', 'result'))
      .toBe('* | unpack_json from _msg | filter level:="warn"')
  })

  it('filters after the pipes on a field a pipe creates', () => {
    expect(appendLogsqlFilter('* | stats by (level) count() as c', 'c:="784"', 'result'))
      .toBe('* | stats by (level) count() as c | filter c:="784"')
    expect(appendLogsqlFilter('level:="error" | stats by (app) count() as c', 'app:="api"', 'result'))
      .toBe('level:="error" | stats by (app) count() as c | filter app:="api"')
    expect(appendLogsqlFilter('error | copy service as shown_service', 'NOT shown_service:="api"', 'result'))
      .toBe('error | copy service as shown_service | filter NOT shown_service:="api"')
    expect(appendLogsqlFilter('* | limit 10', 'level:="error"', 'result')).toBe('* | limit 10 | filter level:="error"')
  })

  it('keeps comments to the end of their line', () => {
    expect(appendLogsqlFilter('error # note\n| filter level:error', 'app:="api"', 'result'))
      .toBe('error # note\n| filter level:error | filter app:="api"')
    expect(appendLogsqlFilter('error # note | not a pipe', 'app:="api"', 'result')).toBe('error # note | not a pipe\napp:="api"')
    expect(appendLogsqlFilter('error#note', 'app:="api"', 'result')).toBe('error#note\napp:="api"')
    expect(appendLogsqlFilter('a:=1 or b:=2 # either', 'c:=3', 'result')).toBe('(a:=1 or b:=2 # either\n) c:=3')
    expect(appendLogsqlFilter('a:=1 # or b:=2', 'c:=3', 'result')).toBe('a:=1 # or b:=2\nc:=3')
    expect(appendLogsqlFilter('* | limit 5 # last', 'c:=1', 'result')).toBe('* | limit 5 # last\n| filter c:=1')
    expect(appendLogsqlFilter('_msg:"#1" | limit 5', 'c:=1', 'result')).toBe('_msg:"#1" | limit 5 | filter c:=1')
  })

  it('ignores pipes inside quoted values and parentheses', () => {
    expect(appendLogsqlFilter('_msg:~"a|b"', 'c:=3', 'result')).toBe('_msg:~"a|b" c:=3')
    expect(appendLogsqlFilter('user_id:in(* | fields user_id) OR warn', 'c:=3', 'result'))
      .toBe('(user_id:in(* | fields user_id) OR warn) c:=3')
    expect(appendLogsqlFilter('user_id:in(* | fields user_id) | limit 5', 'c:=3', 'result'))
      .toBe('user_id:in(* | fields user_id) | limit 5 | filter c:=3')
  })

  it('reads backtick strings without escapes', () => {
    expect(appendLogsqlFilter('path:`C:\\` OR warn', 'c:=3', 'result')).toBe('(path:`C:\\` OR warn) c:=3')
    expect(appendLogsqlFilter('path:`C:\\|` OR warn', 'c:=3', 'result')).toBe('(path:`C:\\|` OR warn) c:=3')
  })

  // The sidebar lists stored values, so its filters go ahead of the pipes,
  // where the field still holds them.
  it('filters source values ahead of the first pipe', () => {
    expect(appendLogsqlFilter('* | stats count() as c', 'level:="error"', 'source'))
      .toBe('level:="error" | stats count() as c')
    expect(appendLogsqlFilter('app:="api" | stats by (level) count() as c', 'NOT level:="warn"', 'source'))
      .toBe('app:="api" NOT level:="warn" | stats by (level) count() as c')
    expect(appendLogsqlFilter('a:=1 or b:=2 | limit 5', 'c:=3', 'source')).toBe('(a:=1 or b:=2) c:=3 | limit 5')
    expect(appendLogsqlFilter('_msg:~"a|b" | limit 5', 'c:=3', 'source')).toBe('_msg:~"a|b" c:=3 | limit 5')
    expect(appendLogsqlFilter('user_id:in(* | fields user_id) | limit 5', 'c:=3', 'source'))
      .toBe('user_id:in(* | fields user_id) c:=3 | limit 5')
    expect(appendLogsqlFilter('error # note | not a pipe\n| limit 5', 'c:=3', 'source'))
      .toBe('error # note | not a pipe\nc:=3 | limit 5')
  })
})
