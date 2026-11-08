<script setup lang="ts">
import { computed, nextTick, onUnmounted, ref, watch } from 'vue'
import { TriangleAlert, X } from '@lucide/vue'
import { dialogState, finishDialog } from '../dialog'
import { lockBodyScroll, unlockBodyScroll } from '../scrollLock'

const req = computed(() => dialogState.current)
const prompt = computed(() => (req.value?.kind === 'prompt' ? req.value : null))
const danger = computed(() => req.value?.kind === 'confirm' && req.value.danger)
const input = ref('')
const error = ref('')
const panel = ref<HTMLElement | null>(null)
const inputEl = ref<HTMLInputElement | null>(null)
const confirmEl = ref<HTMLButtonElement | null>(null)
const cancelEl = ref<HTMLButtonElement | null>(null)
let lastFocused: HTMLElement | null = null
let locked = false
let inerted = false
let appWasInert = false

function lockApp() {
  if (inerted) return
  const app = document.getElementById('app')
  if (!app) return
  appWasInert = app.hasAttribute('inert')
  app.setAttribute('inert', '')
  inerted = true
}

function unlockApp() {
  if (!inerted) return
  const app = document.getElementById('app')
  if (app && !appWasInert) app.removeAttribute('inert')
  inerted = false
}

function focusInput() {
  void nextTick(() => {
    inputEl.value?.focus()
    inputEl.value?.select()
  })
}

watch(
  req,
  async (value) => {
    if (!value) {
      if (locked) {
        unlockBodyScroll()
        unlockApp()
        locked = false
      }
      await nextTick()
      if (lastFocused?.isConnected) lastFocused.focus()
      lastFocused = null
      return
    }
    if (!locked) {
      lastFocused = document.activeElement instanceof HTMLElement ? document.activeElement : null
      lockBodyScroll()
      lockApp()
      locked = true
    }
    input.value = value.kind === 'prompt' ? value.value : ''
    error.value = ''
    await nextTick()
    if (value.kind === 'prompt') {
      inputEl.value?.focus()
      inputEl.value?.select()
    } else if (value.danger) {
      // Destructive confirmations start on the safe action so a stray Enter
      // cannot delete data.
      cancelEl.value?.focus()
    } else {
      confirmEl.value?.focus()
    }
  },
  { immediate: true },
)

function focusable(): HTMLElement[] {
  const root = panel.value
  if (!root) return []
  return Array.from(
    root.querySelectorAll<HTMLElement>(
      'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
    ),
  ).filter((el) => el.getClientRects().length > 0)
}

function onKeydown(ev: KeyboardEvent) {
  if (!req.value) return
  if (ev.key === 'Escape') {
    ev.preventDefault()
    ev.stopImmediatePropagation()
    cancel()
    return
  }
  if (ev.key !== 'Tab') return
  ev.stopImmediatePropagation()
  const nodes = focusable()
  if (!nodes.length) {
    ev.preventDefault()
    panel.value?.focus()
    return
  }
  const first = nodes[0]
  const last = nodes[nodes.length - 1]
  const active = document.activeElement
  if (ev.shiftKey) {
    if (active === first || !panel.value?.contains(active)) {
      ev.preventDefault()
      last.focus()
    }
  } else if (active === last || !panel.value?.contains(active)) {
    ev.preventDefault()
    first.focus()
  }
}

function accept() {
  const value = req.value
  if (!value) return
  if (value.kind === 'prompt') {
    if (value.required && !input.value.trim()) {
      error.value = '请输入' + value.label
      focusInput()
      return
    }
    try {
      const message = value.validate?.(input.value) ?? ''
      if (message) {
        error.value = message
        focusInput()
        return
      }
    } catch {
      error.value = '输入无效，请重试'
      focusInput()
      return
    }
    finishDialog(input.value)
    return
  }
  finishDialog(true)
}

function cancel() {
  const value = req.value
  if (!value) return
  finishDialog(value.kind === 'prompt' ? null : false)
}

onUnmounted(() => {
  window.removeEventListener('keydown', onKeydown, true)
  if (locked) {
    unlockBodyScroll()
    unlockApp()
    locked = false
  }
})
// Capture on window so Escape and Tab are consumed before any view-level
// handler can act on them; the upload drawer also listens on window.
window.addEventListener('keydown', onKeydown, true)
</script>

<template>
  <Teleport to="body">
    <div v-if="req" class="dialog-mask" @click.self="cancel">
      <form
        ref="panel"
        class="dialog-panel"
        role="dialog"
        aria-modal="true"
        aria-labelledby="dialog-title"
        :aria-describedby="req.message ? 'dialog-message' : undefined"
        tabindex="-1"
        @submit.prevent="accept"
      >
        <header>
          <span class="dialog-icon" :class="{ danger }">
            <TriangleAlert v-if="danger" :size="17" />
            <span v-else class="dialog-dot" aria-hidden="true">?</span>
          </span>
          <h2 id="dialog-title">{{ req.title }}</h2>
          <button type="button" class="plain" aria-label="关闭对话框" @click="cancel">
            <X :size="16" />
          </button>
        </header>

        <p v-if="req.message" id="dialog-message" class="dialog-message">{{ req.message }}</p>

        <label v-if="prompt" class="dialog-field">
          <span>{{ prompt.label }}</span>
          <input
            ref="inputEl"
            v-model="input"
            :placeholder="prompt.placeholder"
            autocomplete="off"
            spellcheck="false"
          />
        </label>

        <p v-if="error" class="dialog-error" role="alert">{{ error }}</p>

        <footer>
          <button ref="cancelEl" type="button" @click="cancel">{{ req.cancelText }}</button>
          <button ref="confirmEl" type="submit" :class="danger ? 'danger' : 'primary'">
            {{ req.confirmText }}
          </button>
        </footer>
      </form>
    </div>
  </Teleport>
</template>

<style scoped>
.dialog-mask {
  position: fixed; inset: 0; z-index: 90; padding: 16px;
  background: var(--overlay); backdrop-filter: blur(6px);
  display: grid; place-items: center;
}
.dialog-panel {
  width: min(460px, 100%); max-height: calc(100vh - 32px); overflow: auto;
  display: grid; gap: 13px; padding: 18px;
  color: var(--text); background: var(--card-bg);
  border: 1px solid var(--line); border-radius: 14px;
  box-shadow: var(--shadow);
}
.dialog-panel header { display: flex; align-items: center; gap: 10px; }
.dialog-panel h2 { flex: 1; min-width: 0; margin: 0; font-size: 16px; font-weight: 650; }
.dialog-icon {
  display: grid; place-items: center; width: 34px; height: 34px; flex: 0 0 auto;
  border-radius: 10px; color: var(--accent);
  background: var(--accent-soft); border: 1px solid rgba(124, 150, 255, .24);
}
.dialog-icon.danger {
  color: var(--err); background: rgba(255, 122, 138, .1);
  border-color: rgba(255, 122, 138, .26);
}
.dialog-dot { font-size: 17px; font-weight: 700; line-height: 1; }
.dialog-panel header .plain {
  width: 30px; min-height: 30px; padding: 0; border: 0; flex: 0 0 auto;
}
.dialog-message { margin: 0; font-size: 13px; line-height: 1.65; color: var(--text); white-space: pre-wrap; }
.dialog-field { display: grid; gap: 6px; font-size: 12px; color: var(--muted); }
.dialog-field input { width: 100%; }
.dialog-error {
  margin: 0; font-size: 12px; color: var(--err);
  background: rgba(255, 122, 138, .07); border: 1px solid rgba(255, 122, 138, .18);
  border-radius: 8px; padding: 8px 10px;
}
.dialog-panel footer { display: flex; justify-content: flex-end; gap: 8px; flex-wrap: wrap; padding-top: 2px; }
@media (max-width: 520px) {
  .dialog-panel { padding: 15px; }
  .dialog-panel footer button { flex: 1; }
}
</style>
