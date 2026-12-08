import { describe, expect, it } from 'vitest'
import { logsqlFilterFields } from './fields'

describe('logsqlFilterFields', () => {
  it('reads bare, quoted and negated filter fields, ahead of and inside pipes', () => {
    const query = 'service:="api" NOT level:="debug" -env:dev "http.status":>=500 | filter user.id:~"x:y" | stats by (host) count()'
    expect(logsqlFilterFields(query).sort()).toEqual(['env', 'http.status', 'level', 'service', 'user.id'])
  })

  it('ignores colons inside quoted values and plain words', () => {
    expect(logsqlFilterFields('error "a: b" msg:"k:v"')).toEqual(['msg'])
  })

  it('returns nothing for a match-all query', () => {
    expect(logsqlFilterFields('*')).toEqual([])
  })

  it('reads a name with a space before the colon', () => {
    expect(logsqlFilterFields('service :="api" NOT level :error')).toEqual(['service', 'level'])
  })

  it('ignores comments', () => {
    expect(logsqlFilterFields('error # status:error\n| filter level:warn # host:x')).toEqual(['level'])
  })

  it('reads only filter expressions, not other pipes', () => {
    expect(logsqlFilterFields('* | fields level:status')).toEqual([])
    expect(logsqlFilterFields('* | stats by (level) count() c | where c:>5 | fields level')).toEqual(['c'])
    expect(logsqlFilterFields('user:in(* | fields host:x) OR warn')).toEqual(['user'])
    expect(logsqlFilterFields('user:in(env:dev | filter level:error | fields user) (a:1 or b:2)')).toEqual(['user', 'env', 'level', 'a', 'b'])
    expect(logsqlFilterFields('path:`C:\\` env:dev')).toEqual(['path', 'env'])
  })

  it('reads a pipe that starts with a filter instead of a pipe name', () => {
    expect(logsqlFilterFields('* | generate_sequence 3 | _msg:="1"')).toEqual(['_msg'])
    expect(logsqlFilterFields('* | NOT level:debug | "http.status":>=500 | -env:dev OR host :a'))
      .toEqual(['level', 'http.status', 'env', 'host'])
  })

  it('reads NOT( as a negated filter, not a stats function', () => {
    expect(logsqlFilterFields('* | NOT(level:error)')).toEqual(['level'])
    expect(logsqlFilterFields('* | not (host:a or env:dev)')).toEqual(['host', 'env'])
  })

  it('ignores the fields named by pipes of other kinds', () => {
    expect(logsqlFilterFields('* | keep level:status | rename host as h | copy a as b | sort by (c:d) | stats by (e:f) count()')).toEqual([])
    expect(logsqlFilterFields('* | (level:1h) count()')).toEqual([])
    expect(logsqlFilterFields('* | count() as c | sum_len(_msg)')).toEqual([])
    expect(logsqlFilterFields('* | # status:500\n fields level')).toEqual([])
    expect(logsqlFilterFields('* | generate_sequence 1 | json_array_concat level:warn from tags')).toEqual([])
    expect(logsqlFilterFields('* | coalesce (a:b, c) as d | stats_remote by (e:f) count()')).toEqual([])
  })
})
