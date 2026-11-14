<script setup lang="ts">
import { computed, nextTick, ref } from 'vue'
import { CircleAlert, Info, TextCursorInput, TriangleAlert, X } from '@lucide/vue'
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
import { finishDialog, removeDialog, type DialogRequest } from '../dialog'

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

function onInput() {
  if (error.value) error.value = ''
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
  <Dialog :open="req.open" @update:open="(open: boolean) => { if (!open) cancel() }">
    <DialogContent
      :show-close-button="false"
      class="max-h-[calc(100vh-32px)] w-[min(440px,calc(100%-32px))] max-w-[440px] gap-0 overflow-hidden p-0"
      @open-auto-focus="onOpenAutoFocus"
      @after-leave="removeDialog(req.id)"
    >
      <form class="grid" @submit.prevent="accept">
        <div class="grid gap-4 overflow-auto px-6 pt-5 pb-5">
          <DialogHeader class="gap-2.5 space-y-0 text-left">
            <div class="flex items-center gap-3">
              <span
                class="grid size-9 flex-none place-items-center rounded-[10px] border shadow-[inset_0_1px_0_rgba(255,255,255,.08)]"
                :class="danger
                  ? 'border-[color:rgba(255,122,138,.28)] bg-[image:linear-gradient(145deg,rgba(255,122,138,.2),rgba(255,122,138,.06))] text-destructive'
                  : 'border-[color:rgba(124,150,255,.26)] bg-[image:linear-gradient(145deg,rgba(124,150,255,.22),rgba(124,150,255,.06))] text-[color:var(--accent)]'"
                aria-hidden="true"
              >
                <TriangleAlert v-if="danger" :size="17" :stroke-width="2" />
                <TextCursorInput v-else-if="prompt" :size="17" :stroke-width="2" />
                <Info v-else :size="17" :stroke-width="2" />
              </span>
              <DialogTitle class="min-w-0 flex-1 text-[15.5px] leading-[1.35] font-semibold tracking-[-0.01em] text-foreground">
                {{ req.title }}
              </DialogTitle>
              <DialogClose as-child>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  class="-mr-1.5 flex-none"
                  aria-label="关闭对话框"
                >
                  <X :size="15" />
                </Button>
              </DialogClose>
            </div>

            <DialogDescription
              v-if="req.message"
              class="pl-12 whitespace-pre-wrap text-[13px] leading-[1.62] text-muted-foreground"
            >
              {{ req.message }}
            </DialogDescription>
            <DialogDescription v-else class="sr-only">{{ req.title }}</DialogDescription>
          </DialogHeader>

          <div v-if="prompt" class="grid gap-2 pt-0.5">
            <label class="grid gap-1.5">
              <span class="text-[12.5px] font-medium text-[color:var(--text-soft)]">{{ prompt.label }}</span>
              <Input
                ref="inputEl"
                v-model="input"
                :placeholder="prompt.placeholder"
                :aria-invalid="Boolean(error)"
                autocomplete="off"
                spellcheck="false"
                @input="onInput"
              />
            </label>
            <p
              v-if="error"
              role="alert"
              class="flex items-center gap-1.5 text-[12px] leading-[1.4] text-destructive"
            >
              <CircleAlert :size="13" class="flex-none" />
              <span>{{ error }}</span>
            </p>
          </div>
        </div>

        <DialogFooter class="flex-row flex-wrap items-center justify-end gap-2.5 border-t border-border bg-[color:var(--modal-foot-bg)] px-6 py-3.5">
          <Button ref="cancelEl" type="button" variant="outline" class="min-w-[76px]" @click="cancel">
            {{ req.cancelText }}
          </Button>
          <Button ref="confirmEl" type="submit" :variant="danger ? 'destructive' : 'default'" class="min-w-[84px]">
            {{ req.confirmText }}
          </Button>
        </DialogFooter>
      </form>
    </DialogContent>
  </Dialog>
</template>
