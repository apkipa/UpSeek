<script setup lang="ts">
import { CircleCheck, TriangleAlert, Info, X } from '@lucide/vue'
import { dismissToast, toastState } from '../toast'
</script>

<template>
  <div class="toasts">
    <div v-for="t in toastState.items" :key="t.id" class="toast" :class="t.kind"
         :role="t.kind === 'error' ? 'alert' : 'status'" aria-atomic="true">
      <CircleCheck v-if="t.kind === 'ok'" class="toast-icon" :size="17" />
      <TriangleAlert v-else-if="t.kind === 'error'" class="toast-icon" :size="17" />
      <Info v-else class="toast-icon" :size="17" />
      <span>{{ t.text }}</span>
      <button class="close" type="button" aria-label="关闭提示" @click="dismissToast(t.id)"><X :size="14" /></button>
    </div>
  </div>
</template>

<style scoped>
.toasts {
  position: fixed; z-index: 80; right: 18px; top: 18px;
  display: grid; gap: 8px; width: min(390px, calc(100vw - 36px));
}
.toast {
  display: flex; align-items: flex-start; gap: 9px; padding: 12px;
  border-radius: 11px; border: 1px solid var(--line);
  background: var(--banner-bg);
  box-shadow: var(--shadow); font-size: 13px; line-height: 1.5;
  backdrop-filter: blur(12px);
}
.toast-icon { flex: 0 0 auto; margin-top: 1px; color: var(--accent); }
.toast.ok { border-color: rgba(76, 214, 160, .28); }
.toast.ok .toast-icon { color: var(--ok); }
.toast.error { border-color: rgba(255, 122, 138, .3); }
.toast.error .toast-icon { color: var(--err); }
.toast.info { border-color: rgba(124, 150, 255, .28); }
.toast span { flex: 1; min-width: 0; }
.toast .close {
  display: grid; place-items: center; width: 22px; height: 22px; min-height: 0;
  border: 0; background: transparent; color: var(--muted);
  padding: 0; line-height: 1; cursor: pointer; border-radius: 5px;
}
.toast .close:hover { color: var(--text); background: rgba(255, 255, 255, .06); }
</style>
