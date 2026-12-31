import { expect, it } from 'vitest'
import { contextTokens } from './contextTokens'

it('keeps small token counts exact and uses k even for million-token windows', () => {
  expect([0, 375, 999, 1000, 27160, 41000, 850000, 1000000].map(contextTokens))
    .toEqual(['0', '375', '999', '1k', '27.2k', '41k', '850k', '1000k'])
})
