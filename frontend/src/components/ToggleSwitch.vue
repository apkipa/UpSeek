<script setup lang="ts">
const props = defineProps<{
  modelValue: boolean
  disabled?: boolean
  ariaLabel?: string
  ariaControls?: string
}>()
const emit = defineEmits<{ 'update:modelValue': [value: boolean] }>()

function toggle() {
  if (props.disabled) return
  emit('update:modelValue', !props.modelValue)
}
</script>

<template>
  <button
    type="button"
    class="switch-control"
    role="switch"
    :aria-checked="modelValue"
    :aria-label="ariaLabel"
    :aria-controls="ariaControls"
    :disabled="disabled"
    @click="toggle"
  >
    <span class="switch-track" aria-hidden="true"><span class="switch-thumb"></span></span>
    <span v-if="$slots.default" class="switch-label"><slot /></span>
  </button>
</template>

<style scoped>
.switch-control {
  display: inline-flex; align-items: center; gap: 9px;
  min-height: 0; padding: 0; border: 0; background: none;
  color: inherit; font: inherit; line-height: 1.45; text-align: left;
  cursor: pointer; user-select: none;
}
.switch-control:disabled { opacity: .46; cursor: not-allowed; }
.switch-track {
  position: relative; width: 36px; height: 20px; flex: 0 0 auto;
  border: 1px solid var(--line-strong); border-radius: 999px;
  background: var(--line); transition: background .18s ease, border-color .18s ease;
}
.switch-thumb {
  position: absolute; left: 2px; top: 2px; width: 14px; height: 14px;
  border-radius: 50%; background: #fff;
  box-shadow: 0 1px 3px rgba(0, 0, 0, .3);
  transition: transform .18s ease;
}
.switch-control:hover:not(:disabled) .switch-track { border-color: var(--accent); }
.switch-control[aria-checked="true"] .switch-track {
  background: var(--accent); border-color: var(--accent);
}
.switch-control[aria-checked="true"] .switch-thumb { transform: translateX(16px); }
.switch-control:focus-visible { outline: none; }
.switch-control:focus-visible .switch-track {
  outline: 2px solid var(--accent); outline-offset: 2px;
}
.switch-label { min-width: 0; }
</style>
