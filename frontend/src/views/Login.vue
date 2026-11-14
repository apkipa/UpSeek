<script setup lang="ts">
import { ref } from "vue"
import { Archive, UserRound, Lock, Eye, EyeOff, LoaderCircle } from "@lucide/vue"
import { api } from "../api"
import { friendlyError } from "../errors"
import AlertBanner from "../components/AlertBanner.vue"
import { Button } from "../components/ui/button"
import { Card } from "../components/ui/card"
import { Input } from "../components/ui/input"

defineProps<{ notice?: string }>()
const emit = defineEmits<{ done: [] }>()

const username = ref("admin")
const password = ref("")
const showPassword = ref(false)
const error = ref("")
const busy = ref(false)

async function submit() {
  error.value = ""
  busy.value = true
  try {
    await api.login(username.value, password.value)
    emit("done")
  } catch (e) {
    error.value = friendlyError(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="relative grid h-full place-items-center overflow-x-hidden overflow-y-auto p-6 before:pointer-events-none before:absolute before:-top-[260px] before:left-1/2 before:size-[640px] before:-translate-x-1/2 before:rounded-full before:bg-[radial-gradient(circle,rgba(91,124,250,.2),transparent_66%)] before:content-['']">
    <Card as="form" class="relative z-10 grid w-[min(390px,100%)] gap-4 px-7 py-[30px]" @submit.prevent="submit">
      <div class="mb-0.5 flex items-center gap-3">
        <span class="grid size-12 flex-none place-items-center rounded-[13px] bg-[image:linear-gradient(145deg,#8aa2ff,#5b7cfa_58%,#4a63dc)] text-white shadow-[0_12px_30px_rgba(74,102,235,.32),inset_0_1px_0_rgba(255,255,255,.24)]">
          <Archive :size="24" :stroke-width="1.8" />
        </span>
        <div>
          <h2 class="m-0 text-[23px] font-semibold tracking-[-0.02em]">UpSeek</h2>
          <p class="m-0 text-xs leading-normal text-muted-foreground">视频归档与多模态检索工作台</p>
        </div>
      </div>

      <AlertBanner v-if="notice" tone="warn" class="text-xs">{{ notice }}</AlertBanner>

      <label class="grid gap-1.5 text-xs font-medium text-muted-foreground">
        <span>用户名</span>
        <span class="relative min-w-0">
          <UserRound :size="15" class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground" />
          <Input v-model="username" name="username" autocomplete="username" autofocus placeholder="输入用户名" class="pl-9" />
        </span>
      </label>

      <label class="grid gap-1.5 text-xs font-medium text-muted-foreground">
        <span>密码</span>
        <span class="relative min-w-0">
          <Lock :size="15" class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground" />
          <Input
            v-model="password"
            name="password"
            :type="showPassword ? 'text' : 'password'"
            autocomplete="current-password"
            placeholder="输入密码"
            class="pr-10 pl-9"
          />
          <button
            type="button"
            class="absolute top-1 right-1 bottom-1 grid w-[30px] place-items-center rounded-[7px] text-muted-foreground transition-colors outline-none hover:bg-brand-soft hover:text-foreground focus-visible:ring-[2px] focus-visible:ring-brand-soft"
            :aria-label="showPassword ? '隐藏密码' : '显示密码'"
            :aria-pressed="showPassword"
            @click="showPassword = !showPassword"
          >
            <EyeOff v-if="showPassword" :size="16" />
            <Eye v-else :size="16" />
          </button>
        </span>
      </label>

      <AlertBanner v-if="error" tone="err" class="text-[12.5px]">{{ error }}</AlertBanner>

      <Button type="submit" class="mt-0.5 w-full text-[13.5px]" :disabled="busy">
        <LoaderCircle v-if="busy" class="animate-spin" :size="16" />
        {{ busy ? "登录中…" : "登录" }}
      </Button>
    </Card>
  </div>
</template>
