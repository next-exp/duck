const timestampOptions = {
  year: 'numeric', month: '2-digit', day: '2-digit',
  hour: '2-digit', minute: '2-digit', second: '2-digit', fractionalSecondDigits: 3,
} as const
const formatter = new Intl.DateTimeFormat(undefined, timestampOptions)

export function formatLocalTimestamp(value: number | string): string {
  const time = typeof value === 'string' ? Date.parse(value) : value
  return Number.isFinite(time) ? formatter.format(time) : '—'
}
