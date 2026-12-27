import { expect, it } from 'vitest'
import type { VariableState } from '@/stores/variables'
import { formatVariableValue } from '../variableUtils'

const show = (type: VariableState['type'], value: unknown) =>
  formatVariableValue({ name: 'v', label: 'v', type, inputType: 'input', value: value as VariableState['value'] }).trim()

it.each([
  ['number', 0, 'Value: 0'],
  ['number', 5, 'Value: 5'],
  ['text', '0', '"0"'],
  ['text', false, '"false"'],
  ['text', '', ''],
  ['number', '', ''],
  ['text', null, ''],
  ['text', undefined, ''],
  ['text', [], ''],
] as const)('shows a %s variable set to %j as %j', (type, value, expected) => {
  expect(show(type, value)).toBe(expected)
})
