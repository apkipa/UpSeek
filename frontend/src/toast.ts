import { toast as sonner } from 'vue-sonner'

export type ToastKind = 'ok' | 'error' | 'info'

export interface ToastAction {
  label: string
  onClick: () => void
}

// Call sites keep the small `toast(text, kind, action?)` shape; the shadcn Sonner
// wrapper owns the queue, timers and dismissal behind it.
export function toast(text: string, kind: ToastKind = 'info', action?: ToastAction) {
  const extra = action ? { action } : {}
  if (kind === 'ok') sonner.success(text, { duration: 4000, ...extra })
  else if (kind === 'error') sonner.error(text, { duration: 7000, ...extra })
  else sonner.info(text, { duration: 4000, ...extra })
}
