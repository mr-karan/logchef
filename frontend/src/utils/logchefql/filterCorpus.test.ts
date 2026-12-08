import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { getLogchefQLFields } from './diagnostics'
import { filteredColumns, hasSelect } from './filters'

interface CorpusField {
  name: string
  base_name: string
}

interface CorpusCondition {
  field: string
  operator: string
  value: string
  is_regex: boolean
}

interface FilterCorpusCase {
  name: string
  query: string
  fields_used: string[]
  all_fields: CorpusField[]
  conditions: CorpusCondition[]
  filtered_columns: string[]
  has_pipe: boolean
}

// Shared with internal/logchefql/filter_corpus_test.go so parser/lexer drift
// between Go and the frontend fails the corpus on whichever side diverged.
const corpus: { cases: FilterCorpusCase[] } = JSON.parse(readFileSync(
  resolve(import.meta.dirname, '../../../../internal/logchefql/testdata/filter_cases.json'),
  'utf8',
))

describe('shared Go <-> frontend filter and diagnostics corpus', () => {
  it('loads cases from Go-generated fixture', () => {
    expect(corpus.cases.length).toBeGreaterThan(0)
  })

  it.each(corpus.cases)('$name: $query', (tc) => {
    const fields = getLogchefQLFields(tc.query)

    expect(fields.map(f => ({ name: f.name, base_name: f.baseName }))).toEqual(tc.all_fields)
    expect(fields.every(f => f.complete)).toBe(true)

    // The WHERE-clause prefix of getLogchefQLFields must match Go Translate().Conditions
    // field names and deduplicated base columns in Translate().FieldsUsed.
    const whereFields = fields.slice(0, tc.conditions.length)
    expect(whereFields.map(f => f.name)).toEqual(tc.conditions.map(c => c.field))
    expect([...new Set(whereFields.map(f => f.baseName))]).toEqual(tc.fields_used)

    expect(filteredColumns(tc.query)).toEqual(tc.filtered_columns)
    expect(hasSelect(tc.query)).toBe(tc.has_pipe)
  })
})
