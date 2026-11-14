<script setup lang="ts">
import { ref, watch } from "vue"
import { Button } from "./ui/button"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "./ui/dialog"
import { Crop, RotateCcw } from "@lucide/vue"

/** Normalized [0..1] crop coordinates relative to natural image dimensions. */
export interface CropBox {
  x: number
  y: number
  w: number
  h: number
}

const props = defineProps<{
  open: boolean
  imageSrc: string
  initialBox: CropBox | null
}>()

const emit = defineEmits<{
  close: []
  apply: [payload: { box: CropBox | null; croppedDataUrl: string }]
}>()

const imgEl = ref<HTMLImageElement | null>(null)
const draftBox = ref<CropBox | null>(null)
let dragStart: { x: number; y: number } | null = null

watch(
  () => props.open,
  (open) => {
    if (!open) {
      dragStart = null
      return
    }
    draftBox.value = props.initialBox ? { ...props.initialBox } : null
  },
  { immediate: true },
)

function normalizedPoint(event: PointerEvent): { x: number; y: number } | null {
  const img = imgEl.value
  if (!img) return null
  const rect = img.getBoundingClientRect()
  if (rect.width <= 0 || rect.height <= 0) return null
  const x = Math.min(1, Math.max(0, (event.clientX - rect.left) / rect.width))
  const y = Math.min(1, Math.max(0, (event.clientY - rect.top) / rect.height))
  return { x, y }
}

function onPointerDown(event: PointerEvent) {
  const pt = normalizedPoint(event)
  if (!pt) return
  dragStart = pt
  draftBox.value = { x: pt.x, y: pt.y, w: 0, h: 0 }
  ;(event.currentTarget as HTMLElement).setPointerCapture(event.pointerId)
}

function onPointerMove(event: PointerEvent) {
  if (!dragStart) return
  const pt = normalizedPoint(event)
  if (!pt) return
  draftBox.value = {
    x: Math.min(dragStart.x, pt.x),
    y: Math.min(dragStart.y, pt.y),
    w: Math.abs(pt.x - dragStart.x),
    h: Math.abs(pt.y - dragStart.y),
  }
}

function onPointerUp() {
  dragStart = null
  const img = imgEl.value
  const b = draftBox.value
  if (!b || !img) return
  const pxW = b.w * (img.clientWidth || 1)
  const pxH = b.h * (img.clientHeight || 1)
  if (pxW < 8 || pxH < 8) draftBox.value = null
}

function resetFullImage() {
  draftBox.value = null
}

function confirmCrop() {
  const b = draftBox.value
  const img = imgEl.value
  if (!b || !img || !img.naturalWidth || !img.naturalHeight) {
    emit("apply", { box: null, croppedDataUrl: "" })
    return
  }
  const sx = Math.round(b.x * img.naturalWidth)
  const sy = Math.round(b.y * img.naturalHeight)
  const sw = Math.max(1, Math.min(img.naturalWidth - sx, Math.round(b.w * img.naturalWidth)))
  const sh = Math.max(1, Math.min(img.naturalHeight - sy, Math.round(b.h * img.naturalHeight)))
  const canvas = document.createElement("canvas")
  canvas.width = sw
  canvas.height = sh
  const ctx = canvas.getContext("2d")
  if (!ctx) {
    emit("apply", { box: null, croppedDataUrl: "" })
    return
  }
  ctx.drawImage(img, sx, sy, sw, sh, 0, 0, sw, sh)
  emit("apply", { box: { ...b }, croppedDataUrl: canvas.toDataURL("image/png") })
}
</script>

<template>
  <Dialog :open="open" @update:open="(v: boolean) => { if (!v) emit('close') }">
    <DialogContent class="sm:max-w-[680px]">
      <DialogHeader>
        <DialogTitle class="flex items-center gap-2 text-[15px]">
          <Crop :size="16" class="text-brand" />裁剪查询区域
        </DialogTitle>
        <DialogDescription class="text-xs text-muted-foreground">
          在图片上按住拖拽框选需要检索的局部区域；未框选时默认使用整张图片检索。
        </DialogDescription>
      </DialogHeader>

      <div class="grid place-items-center overflow-hidden rounded-[10px] border border-border bg-surface-empty p-3">
        <div
          v-if="imageSrc"
          class="relative inline-block max-h-[62vh] max-w-full cursor-crosshair touch-none select-none"
          @pointerdown.prevent="onPointerDown"
          @pointermove.prevent="onPointerMove"
          @pointerup="onPointerUp"
          @pointercancel="onPointerUp"
        >
          <img
            ref="imgEl"
            :src="imageSrc"
            alt="待裁剪查询图片"
            draggable="false"
            class="block max-h-[60vh] max-w-full rounded-[6px] select-none"
          >
          <div
            v-if="draftBox"
            class="pointer-events-none absolute rounded-[2px] border-2 border-brand bg-brand/20 shadow-[0_0_0_9999px_rgba(0,0,0,0.32)]"
            :style="{
              left: draftBox.x * 100 + '%',
              top: draftBox.y * 100 + '%',
              width: draftBox.w * 100 + '%',
              height: draftBox.h * 100 + '%',
            }"
          />
        </div>
      </div>

      <DialogFooter class="flex flex-wrap items-center justify-between gap-2 sm:justify-between">
        <Button type="button" variant="ghost" size="sm" :disabled="!draftBox" @click="resetFullImage">
          <RotateCcw :size="14" />重置整图
        </Button>
        <div class="flex items-center gap-2">
          <Button type="button" variant="outline" size="sm" @click="emit('close')">取消</Button>
          <Button type="button" size="sm" @click="confirmCrop">
            {{ draftBox ? "应用裁剪" : "使用整图" }}
          </Button>
        </div>
      </DialogFooter>
    </DialogContent>
  </Dialog>
</template>
