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
  title: string
  confirmText: string
  cancelText: string
  resolve: (value: never) => void
}

export interface ConfirmRequest extends Omit<DialogBase, 'resolve'> {
  kind: 'confirm'
  message: string
  danger: boolean
  resolve: (ok: boolean) => void
}

export interface PromptRequest extends Omit<DialogBase, 'resolve'> {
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

const state = reactive<{ current: DialogRequest | null; queue: DialogRequest[] }>({
  current: null,
  queue: [],
})

function enqueue(request: DialogRequest) {
  if (state.current) state.queue.push(request)
  else state.current = request
}

export function confirmDialog(options: string | ConfirmDialogOptions): Promise<boolean> {
  const opts = typeof options === 'string' ? { message: options } : options
  return new Promise<boolean>((resolve) => {
    enqueue({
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
    enqueue({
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

export function finishDialog(result: boolean | string | null) {
  const current = state.current
  if (!current) return
  state.current = state.queue.shift() ?? null
  if (current.kind === 'confirm') current.resolve(result === true)
  else current.resolve(typeof result === 'string' ? result : null)
}

export function hasOpenDialog(): boolean {
  return state.current !== null
}

export { state as dialogState }
