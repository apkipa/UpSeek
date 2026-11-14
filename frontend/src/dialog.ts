import { reactive } from 'vue'

export interface ConfirmDialogOptions {
  title?: string
  message: string
  confirmText?: string
  cancelText?: string
  danger?: boolean
}

export interface PromptDialogOptions {
  title?: string
  message?: string
  label?: string
  value?: string
  placeholder?: string
  confirmText?: string
  cancelText?: string
  required?: boolean
  validate?: (value: string) => string | null
}

interface DialogBase {
  id: number
  open: boolean
  settled: boolean
  title: string
  confirmText: string
  cancelText: string
}

export interface ConfirmRequest extends DialogBase {
  kind: 'confirm'
  message: string
  danger: boolean
  resolve: (ok: boolean) => void
}

export interface PromptRequest extends DialogBase {
  kind: 'prompt'
  message: string
  label: string
  value: string
  placeholder: string
  required: boolean
  validate?: (value: string) => string | null
  resolve: (value: string | null) => void
}

export type DialogRequest = ConfirmRequest | PromptRequest

let nextID = 1

const EXIT_CLEANUP_MS = 220
const cleanupTimers = new Map<number, ReturnType<typeof setTimeout>>()

// Every call is its own dialog; reka-ui stacks them (layer set, ref-counted
// body lock, focus scopes), so the topmost one owns Escape and the backdrop.
const state = reactive<{ items: DialogRequest[] }>({ items: [] })

export function confirmDialog(options: string | ConfirmDialogOptions): Promise<boolean> {
  const opts = typeof options === 'string' ? { message: options } : options
  return new Promise<boolean>((resolve) => {
    state.items.push({
      id: nextID++,
      open: true,
      settled: false,
      kind: 'confirm',
      title: opts.title ?? '确认操作',
      message: opts.message,
      confirmText: opts.confirmText ?? '确认',
      cancelText: opts.cancelText ?? '取消',
      danger: Boolean(opts.danger),
      resolve,
    })
  })
}

export function promptDialog(options: string | PromptDialogOptions): Promise<string | null> {
  const opts = typeof options === 'string' ? { label: options } : options
  return new Promise<string | null>((resolve) => {
    state.items.push({
      id: nextID++,
      open: true,
      settled: false,
      kind: 'prompt',
      title: opts.title ?? '输入内容',
      message: opts.message ?? '',
      label: opts.label ?? '内容',
      value: opts.value ?? '',
      placeholder: opts.placeholder ?? '',
      confirmText: opts.confirmText ?? '确定',
      cancelText: opts.cancelText ?? '取消',
      required: opts.required !== false,
      validate: opts.validate,
      resolve,
    })
  })
}

export function finishDialog(request: DialogRequest, result: boolean | string | null) {
  const item = state.items.find((entry) => entry.id === request.id)
  if (!item || item.settled) return
  item.settled = true
  item.open = false
  if (item.kind === 'confirm') item.resolve(result === true)
  else item.resolve(typeof result === 'string' ? result : null)
  // Keep the entry mounted until reka-ui Presence finishes the 150ms exit
  // animation (@after-leave calls removeDialog early; fallback handles reduced-motion).
  cleanupTimers.set(item.id, setTimeout(() => removeDialog(item.id), EXIT_CLEANUP_MS))
}

export function removeDialog(id: number) {
  const timer = cleanupTimers.get(id)
  if (timer !== undefined) {
    clearTimeout(timer)
    cleanupTimers.delete(id)
  }
  const index = state.items.findIndex((entry) => entry.id === id)
  if (index >= 0) state.items.splice(index, 1)
}

export function hasOpenDialog(): boolean {
  return state.items.some((item) => item.open)
}

export { state as dialogState }
