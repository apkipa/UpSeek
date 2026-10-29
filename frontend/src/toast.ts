import { reactive } from 'vue'

export type ToastKind = 'ok' | 'error' | 'info'

export interface ToastItem {
  id: number
  kind: ToastKind
  text: string
}

const state = reactive<{ items: ToastItem[] }>({ items: [] })
let nextID = 1

export function toast(text: string, kind: ToastKind = 'info') {
  const id = nextID++
  state.items.push({ id, kind, text })
  window.setTimeout(() => dismissToast(id), kind === 'error' ? 7000 : 4000)
}

export function dismissToast(id: number) {
  const i = state.items.findIndex((t) => t.id === id)
  if (i >= 0) state.items.splice(i, 1)
}

export { state as toastState }
