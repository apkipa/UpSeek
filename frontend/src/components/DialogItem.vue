<script setup lang="ts">
import { computed, nextTick, ref } from 'vue'
import { TriangleAlert, X } from '@lucide/vue'
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from './ui/dialog'
import { Button } from './ui/button'
import { Input } from './ui/input'
import { finishDialog, type DialogRequest } from '../dialog'

const props = defineProps<{ req: DialogRequest }>()

const prompt = computed(() => (props.req.kind === 'prompt' ? props.req : null))
const danger = computed(() => props.req.kind === 'confirm' && props.req.danger)

const input = ref(props.req.kind === 'prompt' ? props.req.value : '')
const error = ref('')

const inputEl = ref<InstanceType<typeof Input> | null>(null)
const cancelEl = ref<InstanceType<typeof Button> | null>(null)
const confirmEl = ref<InstanceType<typeof Button> | null>(null)

// reka-ui focuses the first focusable node, which is the close button. A
// destructive confirmation must start on the safe action and a prompt on the
// field it asks for, so its focus step is cancelled and the choice made here.
function onOpenAutoFocus(ev: Event) {
  ev.preventDefault()
  void nextTick(() => {
    const el = prompt.value
      ? inputEl.value?.$el
      : danger.value
        ? cancelEl.value?.$el
        : confirmEl.value?.$el
    if (!(el instanceof HTMLElement)) return
    el.focus()
    if (el instanceof HTMLInputElement) el.select()
  })
}

function accept() {
  if (props.req.kind === 'prompt') {
    if (props.req.required && !input.value.trim()) {
      error.value = '请输入' + props.req.label
      return
    }
    try {
      const message = props.req.validate?.(input.value) ?? ''
      if (message) {
        error.value = message
        return
      }
    } catch {
      error.value = '输入无效，请重试'
      return
    }
    finishDialog(props.req, input.value)
    return
  }
  finishDialog(props.req, true)
}

function cancel() {
  finishDialog(props.req, props.req.kind === 'prompt' ? null : false)
}
</script>

<template>
  <Dialog :open="true" @update:open="(open: boolean) => { if (!open) cancel() }">
    <DialogContent
      :show-close-button="false"
      class="max-h-[calc(100vh-32px)] w-[min(460px,100%)] max-w-[460px] gap-0 overflow-auto p-[18px]"
      @open-auto-focus="onOpenAutoFocus"
    >
      <form class="grid gap-3" @submit.prevent="accept">
        <DialogHeader class="flex-row items-center gap-2.5 text-left">
          <span
            class="grid size-[34px] flex-none place-items-center rounded-[10px] border"
            :class="danger
              ? 'border-[color:rgba(255,122,138,.26)] bg-[color:rgba(255,122,138,.1)] text-destructive'
              : 'border-[color:rgba(124,150,255,.24)] bg-[color:var(--accent-soft)] text-primary'"
            aria-hidden="true"
          >
            <TriangleAlert v-if="danger" :size="17" />
            <span v-else class="text-[17px] font-bold leading-none">?</span>
          </span>
          <DialogTitle class="min-w-0 flex-1 text-base font-semibold">{{ req.title }}</DialogTitle>
          <DialogClose as-child>
            <button
              type="button"
              class="grid size-[30px] flex-none place-items-center rounded-md border-0 bg-transparent text-muted-foreground hover:bg-accent hover:text-foreground"
              aria-label="关闭对话框"
            >
              <X :size="16" />
            </button>
          </DialogClose>
        </DialogHeader>

        <DialogDescription
          v-if="req.message"
          class="whitespace-pre-wrap text-[13px] leading-[1.65] text-foreground"
        >
          {{ req.message }}
        </DialogDescription>
        <DialogDescription v-else class="sr-only">{{ req.title }}</DialogDescription>

        <label v-if="prompt" class="grid gap-1.5 text-xs text-muted-foreground">
          <span>{{ prompt.label }}</span>
          <Input
            ref="inputEl"
            v-model="input"
            :placeholder="prompt.placeholder"
            autocomplete="off"
            spellcheck="false"
          />
        </label>

        <p v-if="error" role="alert" class="rounded-lg border border-destructive/30 bg-destructive/10 px-2.5 py-2 text-xs text-destructive">
          {{ error }}
        </p>

        <DialogFooter class="flex-row flex-wrap justify-end gap-2 pt-0.5">
          <Button ref="cancelEl" type="button" @click="cancel">
            {{ req.cancelText }}
          </Button>
          <Button ref="confirmEl" type="submit" :class="danger ? 'danger' : 'primary'">
            {{ req.confirmText }}
          </Button>
        </DialogFooter>
      </form>
    </DialogContent>
  </Dialog>
</template>
