<script setup lang="ts">
import { onBeforeUnmount, watch } from 'vue'
import { lockBodyScroll, unlockBodyScroll } from '../scrollLock'
import { SlidersHorizontal, X } from '@lucide/vue'

// Shared chrome for the right-hand filter drawers: overlay, header, scrolling
// body and the reset/cancel/apply footer. A drawer only supplies its body.
const props = defineProps<{ open: boolean; title: string; subtitle: string; activeCount: number }>()
const emit = defineEmits<{ close: []; reset: []; apply: [] }>()

function onKeydown(e: KeyboardEvent) {
  if (e.key === 'Escape' && props.open) emit('close')
}

// The drawer covers the page, so the list behind it must not keep scrolling.
// Only a drawer that took the lock releases it: an unconditional unlock on mount
// would decrement a count another layer is holding.
//
// Escape is bound to the document rather than to the panel, because focus stays
// on the button behind the drawer until the body focuses a field of its own;
// binding it to the panel made the key work only for drawers that did.
let holdsLock = false
watch(
  () => props.open,
  (open) => {
    if (open === holdsLock) return
    holdsLock = open
    if (open) {
      lockBodyScroll()
      document.addEventListener('keydown', onKeydown)
    } else {
      unlockBodyScroll()
      document.removeEventListener('keydown', onKeydown)
    }
  },
  { immediate: true },
)

// Unmounting while open (tab switch, route change) must not strand the lock.
onBeforeUnmount(() => {
  document.removeEventListener('keydown', onKeydown)
  if (holdsLock) unlockBodyScroll()
})
</script>

<template>
  <Teleport to="body">
    <Transition name="drawer">
      <div v-if="open" class="overlay" @click.self="emit('close')">
        <div class="panel" role="dialog" aria-modal="true" :aria-label="title">
          <header class="head">
            <span class="head-icon"><slot name="icon"><SlidersHorizontal :size="16" /></slot></span>
            <div class="head-copy">
              <strong>{{ title }}</strong>
              <small>{{ subtitle }}</small>
            </div>
            <button type="button" class="icon-btn" aria-label="关闭" @click="emit('close')"><X :size="16" /></button>
          </header>

          <div class="body"><slot /></div>

          <footer class="foot">
            <button type="button" class="ghost" @click="emit('reset')">清空</button>
            <span class="muted small">{{ activeCount }} 项条件</span>
            <div class="foot-actions">
              <button type="button" class="ghost" @click="emit('close')">取消</button>
              <button type="button" class="primary" @click="emit('apply')">应用筛选</button>
            </div>
          </footer>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<style scoped>
.overlay {
  position: fixed; inset: 0; z-index: 60; display: flex; justify-content: flex-end;
  background: var(--overlay); backdrop-filter: blur(3px);
}
/* Full-height drawer: the page stays visible on the left while conditions are
   edited on the right. */
.panel {
  width: min(440px, 100%); height: 100%; display: grid;
  grid-template-rows: auto minmax(0, 1fr) auto;
  border-left: 1px solid var(--line);
  background: var(--panel); box-shadow: var(--shadow); overflow: hidden;
}
.drawer-enter-active, .drawer-leave-active { transition: opacity .18s ease; }
.drawer-enter-active .panel, .drawer-leave-active .panel { transition: transform .18s ease; }
.drawer-enter-from, .drawer-leave-to { opacity: 0; }
.drawer-enter-from .panel, .drawer-leave-to .panel { transform: translateX(100%); }
.head { display: flex; align-items: center; gap: 10px; padding: 14px 16px; border-bottom: 1px solid var(--line); }
.head-icon { display: grid; place-items: center; width: 30px; height: 30px; border-radius: 9px; background: var(--accent-soft); color: var(--accent); }
.head-copy { display: grid; gap: 1px; flex: 1; min-width: 0; }
.head-copy strong { font-size: 14px; }
.head-copy small { font-size: 11px; color: var(--muted); }
.icon-btn { display: grid; place-items: center; width: 28px; height: 28px; border-radius: 8px; padding: 0; }
.body { display: grid; align-content: start; gap: 14px; padding: 14px 16px; overflow: auto; }
.foot { display: flex; align-items: center; gap: 8px; padding: 12px 16px; border-top: 1px solid var(--line); }
.foot .ghost { padding: 6px 10px; }
.foot-actions { display: flex; align-items: center; gap: 8px; margin-left: auto; }
.small { font-size: 11px; }
</style>
