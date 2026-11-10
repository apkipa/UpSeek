// Page buttons to render: first/last page plus the current one and its
// neighbours, with null marking a collapsed gap. Kept out of Pager.vue so the
// ellipsis rule can be tested without mounting the component.
export function pagerSlots(page: number, pageCount: number): (number | null)[] {
  const last = Math.max(1, pageCount)
  const cur = Math.min(Math.max(1, page), last)
  if (last <= 7) return Array.from({ length: last }, (_, i) => i + 1)
  const keep = [...new Set([1, cur - 1, cur, cur + 1, last])]
    .filter((n) => n >= 1 && n <= last)
    .sort((a, b) => a - b)
  const out: (number | null)[] = []
  keep.forEach((n, i) => {
    if (i > 0 && n - keep[i - 1] > 1) out.push(null)
    out.push(n)
  })
  return out
}
