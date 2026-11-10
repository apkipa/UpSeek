// Date inputs are calendar days in the browser zone; the API takes unix seconds
// inclusive. Both server-side filters (archive list and search) share this pair
// so a day boundary cannot be defined twice and drift.
export function dayStartUnix(day: string): number | undefined {
  return day ? Math.floor(new Date(day + 'T00:00:00').getTime() / 1000) : undefined
}

export function dayEndUnix(day: string): number | undefined {
  return day ? Math.floor(new Date(day + 'T23:59:59').getTime() / 1000) : undefined
}

// Server timestamps are RFC3339 in UTC; a calendar day on a card is the viewer's
// day, so it is parsed and re-rendered rather than sliced out of the string. A
// slice would show the UTC date, which is the previous day west of Greenwich.
export function fmtDay(iso: string | null | undefined): string {
  if (!iso) return '—'
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso.slice(0, 10)
  const pad = (n: number) => String(n).padStart(2, '0')
  return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate())
}
