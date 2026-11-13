<script setup lang="ts">
defineProps<{
  title: string
  subtitle?: string
  titleId?: string
}>()
</script>

<template>
  <header class="mb-[18px] flex flex-wrap items-center justify-between gap-4">
    <div class="flex min-w-0 items-center gap-3">
      <span
        v-if="$slots.icon"
        class="grid size-10 flex-none place-items-center rounded-[11px] border border-brand/25 bg-[image:linear-gradient(145deg,rgba(124,150,255,.26),rgba(91,124,250,.08))] text-[color:var(--avatar-text)] shadow-[inset_0_1px_0_rgba(255,255,255,.08)] [[data-theme=light]_&]:border-brand/20 [[data-theme=light]_&]:bg-brand-soft [[data-theme=light]_&]:bg-none [[data-theme=light]_&]:text-brand [[data-theme=light]_&]:shadow-[inset_0_1px_0_rgba(255,255,255,.6)]"
      >
        <slot name="icon" />
      </span>
      <div class="min-w-0">
        <h2 :id="titleId" class="m-0 text-[23px] leading-[1.2] font-semibold tracking-[-0.01em] text-foreground">
          {{ title }}
        </h2>
        <p v-if="subtitle" class="mt-[3px] mb-0 text-[13px] text-muted-foreground">
          {{ subtitle }}
        </p>
      </div>
    </div>
    <div v-if="$slots.actions" class="flex flex-wrap items-center justify-end gap-2 max-[760px]:w-full max-[760px]:justify-between">
      <slot name="actions" />
    </div>
  </header>
</template>
