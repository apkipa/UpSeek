<script setup lang="ts">
import { computed, ref } from 'vue'
import { PopoverContent, PopoverPortal, PopoverRoot, PopoverTrigger } from 'reka-ui'
import { CircleAlert, CircleCheck, CloudUpload, RotateCcw, X } from '@lucide/vue'
import { Button } from './ui/button'
import {
  activeUploadCount,
  cancelUploadJob,
  dismissUploadJob,
  errorUploadCount,
  primaryUploadJob,
  retryUploadJob,
  uploadQueue,
} from '../uploadQueue'

defineProps<{ collapsed: boolean }>()
const emit = defineEmits<{ openVideo: [id: number] }>()

const popoverOpen = ref(false)
const RING_RADIUS = 15
const RING_CIRCUMFERENCE = 2 * Math.PI * RING_RADIUS

const visible = computed(() => uploadQueue.jobs.length > 0)
const current = computed(() => primaryUploadJob.value)
const ringOffset = computed(() => {
  const pct = current.value?.progress ?? 0
  return RING_CIRCUMFERENCE * (1 - Math.max(0, Math.min(100, pct)) / 100)
})

const summaryTitle = computed(() => {
  const c = current.value
  if (!c) return ''
  if (activeUploadCount.value > 1) {
    return `${c.title} (+${activeUploadCount.value - 1})`
  }
  return c.title
})

function openFinished(id?: number, jobId?: string) {
  if (!id) return
  popoverOpen.value = false
  if (jobId) dismissUploadJob(jobId)
  emit('openVideo', id)
}
</script>

<template>
  <template v-if="visible && current">
    <!-- Desktop Expanded Sidebar Card -->
    <div
      v-if="!collapsed"
      role="status"
      aria-live="polite"
      class="grid gap-2 rounded-[11px] border border-border-strong bg-card p-2.5 text-xs shadow-[var(--shadow-sm)] max-[760px]:hidden"
    >
      <div class="flex min-w-0 items-center justify-between gap-1.5">
        <span class="inline-flex min-w-0 items-center gap-1.5 truncate font-semibold text-foreground">
          <CircleAlert v-if="current.status === 'error'" :size="14" class="flex-none text-err" />
          <CircleCheck v-else-if="current.status === 'done'" :size="14" class="flex-none text-ok" />
          <CloudUpload v-else :size="14" class="flex-none text-brand" />
          <span class="truncate" :title="current.title">{{ summaryTitle }}</span>
        </span>
        <span
          v-if="current.status === 'uploading' || current.status === 'queued'"
          class="flex-none tabular-nums text-[11px] text-muted-foreground"
        >
          {{ current.progress }}%
        </span>
        <button
          v-else
          type="button"
          class="grid size-5 flex-none place-items-center rounded-[5px] text-muted-foreground hover:bg-hover hover:text-foreground"
          aria-label="关闭上传提示"
          @click="dismissUploadJob(current.id)"
        >
          <X :size="13" />
        </button>
      </div>

      <div
        v-if="current.status === 'uploading' || current.status === 'queued'"
        class="h-1.5 overflow-hidden rounded-full bg-[color:var(--bar-bg)]"
      >
        <span
          class="block h-full rounded-full bg-[image:linear-gradient(90deg,var(--accent-2),#9eb0ff)] transition-[width] duration-200"
          :style="{ width: current.progress + '%' }"
        />
      </div>

      <div class="flex min-w-0 items-center justify-between gap-2">
        <span
          class="truncate text-[11px]"
          :class="current.status === 'error' ? 'text-err' : 'text-muted-foreground'"
          :title="current.status === 'error' ? current.error : current.phase"
        >
          {{ current.status === 'error' ? current.error : current.phase }}
        </span>

        <div class="flex flex-none items-center gap-1">
          <Button
            v-if="current.status === 'uploading' || current.status === 'queued'"
            type="button"
            variant="ghost"
            size="xs"
            class="h-6 px-1.5 text-[11px] text-muted-foreground hover:text-err"
            @click="cancelUploadJob(current.id)"
          >
            取消
          </Button>
          <Button
            v-else-if="current.status === 'error'"
            type="button"
            variant="outline"
            size="xs"
            class="h-6 px-2 text-[11px]"
            @click="retryUploadJob(current.id)"
          >
            <RotateCcw :size="11" />重试
          </Button>
          <Button
            v-else-if="current.status === 'done' && current.videoId"
            type="button"
            variant="link"
            size="inline"
            class="text-[11px]"
            @click="openFinished(current.videoId, current.id)"
          >
            查看
          </Button>
        </div>
      </div>

      <div v-if="uploadQueue.jobs.length > 1" class="grid gap-1 border-t border-border pt-1.5">
        <div
          v-for="job in uploadQueue.jobs.filter((j) => j.id !== current?.id).slice(0, 3)"
          :key="job.id"
          class="flex min-w-0 items-center justify-between gap-1.5 text-[11px] text-muted-foreground"
        >
          <span class="truncate">{{ job.title }}</span>
          <span class="flex-none" :class="job.status === 'error' ? 'text-err' : ''">
            {{ job.status === 'queued' ? '排队中' : job.status === 'error' ? '失败' : job.status === 'done' ? '完成' : job.progress + '%' }}
          </span>
        </div>
      </div>
    </div>

    <!-- Desktop Collapsed Ring + Mobile Topbar Pill (with Portaled Popover) -->
    <PopoverRoot v-model:open="popoverOpen">
      <PopoverTrigger as-child>
        <button
          type="button"
          :aria-label="'上传队列：' + summaryTitle + ' ' + current.progress + '%'"
          :title="summaryTitle + ' · ' + current.phase"
          :class="[
            'relative inline-flex items-center justify-center outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft',
            collapsed
              ? 'min-[761px]:size-[38px] min-[761px]:rounded-[10px] min-[761px]:border min-[761px]:border-border min-[761px]:bg-card min-[761px]:hover:bg-secondary'
              : 'min-[761px]:hidden',
            'max-[760px]:h-8 max-[760px]:gap-1.5 max-[760px]:rounded-full max-[760px]:border max-[760px]:border-border-strong max-[760px]:bg-card max-[760px]:px-2.5 max-[760px]:text-xs max-[760px]:text-foreground',
          ]"
        >
          <svg
            v-if="collapsed"
            class="pointer-events-none absolute inset-0 size-full -rotate-90 max-[760px]:hidden"
            viewBox="0 0 38 38"
            aria-hidden="true"
          >
            <circle cx="19" cy="19" :r="RING_RADIUS" fill="none" stroke="var(--bar-bg)" stroke-width="2.5" />
            <circle
              cx="19"
              cy="19"
              :r="RING_RADIUS"
              fill="none"
              :stroke="current.status === 'error' ? 'var(--err)' : current.status === 'done' ? 'var(--ok)' : 'var(--accent)'"
              stroke-width="2.5"
              stroke-linecap="round"
              :stroke-dasharray="RING_CIRCUMFERENCE"
              :stroke-dashoffset="ringOffset"
            />
          </svg>
          <CircleAlert v-if="errorUploadCount > 0" :size="15" class="text-err" />
          <CircleCheck v-else-if="current.status === 'done'" :size="15" class="text-ok" />
          <CloudUpload v-else :size="15" class="text-brand" />
          <span class="tabular-nums min-[761px]:hidden">
            {{ current.status === 'error' ? '失败' : current.status === 'done' ? '完成' : current.progress + '%' }}
          </span>
        </button>
      </PopoverTrigger>

      <PopoverPortal>
        <PopoverContent
          side="right"
          :side-offset="10"
          align="end"
          :collision-padding="12"
          class="z-[80] grid w-[min(320px,calc(100vw-24px))] gap-2.5 rounded-[12px] border border-border-strong bg-card p-3 text-xs shadow-[var(--shadow)] outline-none"
        >
          <div class="flex items-center justify-between gap-2">
            <strong class="text-[12.5px] font-semibold text-foreground">
              上传队列（{{ uploadQueue.jobs.length }}）
            </strong>
            <button
              type="button"
              class="grid size-6 place-items-center rounded-[6px] text-muted-foreground hover:bg-hover hover:text-foreground"
              aria-label="关闭面板"
              @click="popoverOpen = false"
            >
              <X :size="14" />
            </button>
          </div>

          <div class="grid max-h-[240px] gap-2 overflow-y-auto">
            <div
              v-for="job in uploadQueue.jobs"
              :key="job.id"
              class="grid gap-1.5 rounded-[9px] border border-border bg-surface-subtle p-2"
            >
              <div class="flex min-w-0 items-center justify-between gap-2">
                <span class="truncate font-medium text-foreground">{{ job.title }}</span>
                <span class="flex-none tabular-nums text-[11px] text-muted-foreground">
                  {{ job.status === 'error' ? '失败' : job.status === 'done' ? '完成' : job.progress + '%' }}
                </span>
              </div>
              <div
                v-if="job.status === 'uploading' || job.status === 'queued'"
                class="h-1 overflow-hidden rounded-full bg-[color:var(--bar-bg)]"
              >
                <span
                  class="block h-full rounded-full bg-brand transition-[width] duration-200"
                  :style="{ width: job.progress + '%' }"
                />
              </div>
              <div class="flex min-w-0 items-center justify-between gap-2">
                <span class="truncate text-[11px]" :class="job.status === 'error' ? 'text-err' : 'text-muted-foreground'">
                  {{ job.status === 'error' ? job.error : job.phase }}
                </span>
                <div class="flex flex-none items-center gap-1">
                  <Button
                    v-if="job.status === 'uploading' || job.status === 'queued'"
                    type="button"
                    variant="ghost"
                    size="xs"
                    class="h-6 px-1.5 text-[11px] text-muted-foreground hover:text-err"
                    @click="cancelUploadJob(job.id)"
                  >
                    取消
                  </Button>
                  <template v-else-if="job.status === 'error'">
                    <Button type="button" variant="outline" size="xs" class="h-6 px-2 text-[11px]" @click="retryUploadJob(job.id)">
                      重试
                    </Button>
                    <Button type="button" variant="ghost" size="xs" class="h-6 px-1.5 text-[11px]" @click="dismissUploadJob(job.id)">
                      移除
                    </Button>
                  </template>
                  <Button
                    v-else-if="job.status === 'done' && job.videoId"
                    type="button"
                    variant="link"
                    size="inline"
                    class="text-[11px]"
                    @click="openFinished(job.videoId, job.id)"
                  >
                    查看
                  </Button>
                </div>
              </div>
            </div>
          </div>
        </PopoverContent>
      </PopoverPortal>
    </PopoverRoot>
  </template>
</template>
