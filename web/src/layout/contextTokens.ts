const thousands = new Intl.NumberFormat('en-US', { useGrouping: false, maximumFractionDigits: 1 })

export function contextTokens(value: number) {
  return value < 1000 ? String(value) : `${thousands.format(value / 1000)}k`
}
