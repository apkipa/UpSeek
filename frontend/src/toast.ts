import { toast as sonner } from 'vue-sonner'

export type ToastKind = 'ok' | 'error' | 'info'

// Call sites keep the small `toast(text, kind)` shape; the shadcn Sonner
// wrapper owns the queue, timers and dismissal behind it.
export function toast(text: string, kind: ToastKind = 'info') {
  if (kind === 'ok') sonner.success(text, { duration: 4000 })
  else if (kind === 'error') sonner.error(text, { duration: 7000 })
  else sonner.info(text, { duration: 4000 })
}
