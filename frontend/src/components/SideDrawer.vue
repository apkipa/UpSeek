<script setup lang="ts">
import { SlidersHorizontal, X } from "@lucide/vue"
import { Button } from "./ui/button"
import { Sheet, SheetClose, SheetContent, SheetDescription, SheetTitle } from "./ui/sheet"

// Shared chrome for the right-hand filter drawers: overlay, header, scrolling
// body and the reset/cancel/apply footer. Built on reka-ui Dialog primitives so
// focus trapping, Escape dismissal, and scroll locking work identically to modals.
defineProps<{ open: boolean; title: string; subtitle: string; activeCount: number }>()
const emit = defineEmits<{ close: []; reset: []; apply: [] }>()
</script>

<template>
  <Sheet :open="open" @update:open="(v: boolean) => { if (!v) emit('close') }">
    <SheetContent>
      <header class="flex items-center gap-2.5 border-b border-border px-4 py-3.5">
        <span class="grid size-[30px] flex-none place-items-center rounded-[9px] bg-brand-soft text-brand">
          <slot name="icon"><SlidersHorizontal :size="16" /></slot>
        </span>
        <div class="grid min-w-0 flex-1 gap-0.5">
          <SheetTitle class="m-0 text-[14px] font-semibold text-foreground">{{ title }}</SheetTitle>
          <SheetDescription class="m-0 text-[11px] text-muted-foreground">{{ subtitle }}</SheetDescription>
        </div>
        <SheetClose as-child>
          <Button type="button" variant="ghost" size="icon-sm" aria-label="关闭">
            <X :size="16" />
          </Button>
        </SheetClose>
      </header>

      <div class="grid content-start gap-3.5 overflow-y-auto px-4 py-3.5 [scrollbar-gutter:stable]">
        <slot />
      </div>

      <footer class="flex items-center gap-2 border-t border-border bg-[color:var(--modal-foot-bg)] px-4 py-3">
        <Button type="button" variant="ghost" size="sm" @click="emit('reset')">清空</Button>
        <span class="text-[11px] text-muted-foreground">{{ activeCount }} 项条件</span>
        <div class="ml-auto flex items-center gap-2">
          <Button type="button" variant="outline" size="sm" @click="emit('close')">取消</Button>
          <Button type="button" size="sm" @click="emit('apply')">应用筛选</Button>
        </div>
      </footer>
    </SheetContent>
  </Sheet>
</template>
