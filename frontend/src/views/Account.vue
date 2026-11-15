<script setup lang="ts">
import { computed, ref, type Component } from "vue"
import { CircleCheck, History, KeyRound, LoaderCircle, LogOut, Monitor, Moon, ShieldCheck, Sun, UserRound } from "@lucide/vue"
import { api, type Me } from "../api"
import { friendlyError } from "../errors"
import { setTheme, themeLabel, themeMode, type ThemeMode } from "../theme"
import AlertBanner from "../components/AlertBanner.vue"
import PageHeader from "../components/PageHeader.vue"
import SegmentedBar from "../components/SegmentedBar.vue"
import SegmentedItem from "../components/SegmentedItem.vue"
import { Badge } from "../components/ui/badge"
import { Button } from "../components/ui/button"
import { Card } from "../components/ui/card"
import { Input } from "../components/ui/input"

const props = defineProps<{ me: Me }>()

const themeOptions: { value: ThemeMode; label: string; icon: Component }[] = [
  { value: "system", label: themeLabel("system"), icon: Monitor },
  { value: "light", label: themeLabel("light"), icon: Sun },
  { value: "dark", label: themeLabel("dark"), icon: Moon },
]

const current = ref("")
const next = ref("")
const confirm = ref("")
const busy = ref(false)
const revoking = ref(false)
const passwordError = ref("")
const passwordNotice = ref("")
const sessionError = ref("")
const sessionNotice = ref("")

const initial = computed(() => props.me.username.slice(0, 1).toUpperCase())
const roleText = computed(() => {
  switch (props.me.role) {
    case "ADMIN": return "管理员"
    case "MEMBER": return "成员"
    case "VIEWER": return "访客"
    default: return props.me.role
  }
})
const statusText = computed(() => {
  switch (props.me.status) {
    case "ACTIVE": return "正常"
    case "DISABLED": return "已禁用"
    default: return props.me.status || "未知"
  }
})
const statusVariant = computed<"ok" | "err">(() => (props.me.status === "ACTIVE" ? "ok" : "err"))

function fmtDate(value: string): string {
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return "—"
  return d.toLocaleString("zh-CN", {
    year: "numeric", month: "2-digit", day: "2-digit",
    hour: "2-digit", minute: "2-digit", hour12: false,
  })
}

async function changePassword() {
  passwordError.value = ""
  passwordNotice.value = ""
  if (next.value.length < 8) {
    passwordError.value = "新密码至少 8 位"
    return
  }
  if (next.value !== confirm.value) {
    passwordError.value = "两次输入的新密码不一致"
    return
  }
  if (next.value === current.value) {
    passwordError.value = "新密码不能与当前密码相同"
    return
  }
  busy.value = true
  try {
    const res = await api.changePassword(current.value, next.value)
    passwordNotice.value = res.revoked_sessions > 0
      ? `密码已更新，已退出 ${res.revoked_sessions} 个其他会话。`
      : "密码已更新。"
    current.value = ""
    next.value = ""
    confirm.value = ""
  } catch (e) {
    passwordError.value = friendlyError(e)
  } finally {
    busy.value = false
  }
}

async function revokeOthers() {
  sessionError.value = ""
  sessionNotice.value = ""
  revoking.value = true
  try {
    const res = await api.revokeOtherSessions()
    sessionNotice.value = res.revoked_sessions > 0
      ? `已退出 ${res.revoked_sessions} 个其他会话。`
      : "没有其他登录会话。"
  } catch (e) {
    sessionError.value = friendlyError(e)
  } finally {
    revoking.value = false
  }
}
</script>

<template>
  <section class="grid min-w-0 gap-4">
    <PageHeader title="我的账号" subtitle="管理个人信息、密码与登录会话">
      <template #icon><UserRound :size="19" /></template>
      <template #actions>
        <span class="inline-flex h-7 items-center gap-1.5 rounded-full border border-border bg-card px-2.5 text-xs text-muted-foreground">
          <ShieldCheck :size="14" />{{ statusText }}
        </span>
      </template>
    </PageHeader>

    <Card class="grid gap-5 bg-[image:radial-gradient(700px_220px_at_0%_0%,var(--accent-soft),transparent_70%),linear-gradient(180deg,var(--panel),var(--panel-2))]">
      <div class="flex items-center gap-3.5">
        <span class="grid size-14 flex-none place-items-center rounded-[16px] border border-brand/22 bg-[image:linear-gradient(145deg,var(--accent-soft),transparent)] text-[22px] font-semibold text-[color:var(--avatar-text)] shadow-[inset_0_1px_0_rgba(255,255,255,.12)]">
          {{ initial }}
        </span>
        <div>
          <h2 class="m-0 text-[19px] font-semibold max-[560px]:text-[17px]">{{ me.username }}</h2>
          <p class="mt-1 mb-0 text-[13px] text-muted-foreground">{{ roleText }} · 加入于 {{ fmtDate(me.created_at) }}</p>
        </div>
      </div>

      <div class="grid grid-cols-4 gap-px overflow-hidden rounded-[11px] border border-border bg-border max-[900px]:grid-cols-2 max-[560px]:grid-cols-1">
        <div class="grid min-w-0 gap-[5px] bg-secondary px-3.5 py-3">
          <span class="text-[11px] text-muted-foreground">用户名</span>
          <strong class="truncate text-[13px] font-semibold">{{ me.username }}</strong>
        </div>
        <div class="grid min-w-0 gap-[5px] bg-secondary px-3.5 py-3">
          <span class="text-[11px] text-muted-foreground">角色</span>
          <strong class="truncate text-[13px] font-semibold">{{ roleText }}</strong>
        </div>
        <div class="grid min-w-0 gap-[5px] bg-secondary px-3.5 py-3">
          <span class="text-[11px] text-muted-foreground">账号状态</span>
          <div>
            <Badge :variant="statusVariant"><CircleCheck :size="12" />{{ statusText }}</Badge>
          </div>
        </div>
        <div class="grid min-w-0 gap-[5px] bg-secondary px-3.5 py-3">
          <span class="text-[11px] text-muted-foreground">注册时间</span>
          <strong class="truncate text-[13px] font-semibold">{{ fmtDate(me.created_at) }}</strong>
        </div>
      </div>
    </Card>

    <div class="grid grid-cols-[minmax(0,1.15fr)_minmax(0,0.85fr)] items-start gap-4 max-[900px]:grid-cols-1">
      <Card class="grid content-start gap-3">
        <header class="flex items-center justify-between gap-2.5">
          <h2 class="m-0 flex items-center gap-2 text-[15px] font-semibold">
            <span class="inline-grid size-7 flex-none place-items-center rounded-[8px] border border-brand/20 bg-brand-soft text-brand">
              <KeyRound :size="15" />
            </span>
            修改密码
          </h2>
          <span class="text-xs text-muted-foreground">至少 8 位</span>
        </header>
        <form class="grid gap-3" @submit.prevent="changePassword">
          <label class="grid gap-1.5 text-xs text-muted-foreground">
            <span>当前密码</span>
            <Input v-model="current" type="password" autocomplete="current-password" required />
          </label>
          <label class="grid gap-1.5 text-xs text-muted-foreground">
            <span>新密码</span>
            <Input v-model="next" type="password" autocomplete="new-password" minlength="8" required placeholder="至少 8 位" />
          </label>
          <label class="grid gap-1.5 text-xs text-muted-foreground">
            <span>确认新密码</span>
            <Input v-model="confirm" type="password" autocomplete="new-password" minlength="8" required />
          </label>
          <AlertBanner v-if="passwordError" tone="err">{{ passwordError }}</AlertBanner>
          <AlertBanner v-if="passwordNotice" tone="ok">{{ passwordNotice }}</AlertBanner>
          <Button type="submit" class="mt-0.5 w-full" :disabled="busy">
            <LoaderCircle v-if="busy" class="animate-spin" :size="15" />
            {{ busy ? "更新中…" : "更新密码" }}
          </Button>
        </form>
      </Card>

      <div class="grid gap-4">
        <Card class="grid content-start gap-3">
          <header class="flex items-center justify-between gap-2.5">
            <h2 class="m-0 flex items-center gap-2 text-[15px] font-semibold">
              <span class="inline-grid size-7 flex-none place-items-center rounded-[8px] border border-brand/20 bg-brand-soft text-brand">
                <History :size="15" />
              </span>
              登录会话
            </h2>
          </header>
          <p class="m-0 text-xs leading-[1.65] text-muted-foreground">
            修改密码会自动退出其他设备。也可以立即撤销其他浏览器上的登录。
          </p>
          <AlertBanner v-if="sessionError" tone="err">{{ sessionError }}</AlertBanner>
          <AlertBanner v-if="sessionNotice" tone="ok">{{ sessionNotice }}</AlertBanner>
          <Button type="button" variant="outline" class="justify-self-start" :disabled="revoking" @click="revokeOthers">
            <LogOut :size="15" />{{ revoking ? "处理中…" : "退出其他设备" }}
          </Button>
          <p class="m-0 text-xs text-muted-foreground">当前浏览器会保持登录。</p>
        </Card>

        <Card class="grid content-start gap-3">
          <header class="flex items-center justify-between gap-2.5">
            <h2 class="m-0 flex items-center gap-2 text-[15px] font-semibold">
              <span class="inline-grid size-7 flex-none place-items-center rounded-[8px] border border-brand/20 bg-brand-soft text-brand">
                <Sun :size="15" />
              </span>
              外观
            </h2>
          </header>
          <div class="flex flex-wrap items-center justify-between gap-3 text-[13px] max-[560px]:items-start">
            <span>主题</span>
            <SegmentedBar role="group" aria-label="主题" class="max-[560px]:grid max-[560px]:w-full max-[560px]:grid-cols-3">
              <SegmentedItem
                v-for="opt in themeOptions"
                :key="opt.value"
                size="sm"
                :active="themeMode === opt.value"
                @click="setTheme(opt.value)"
              >
                <component :is="opt.icon" :size="15" />{{ opt.label }}
              </SegmentedItem>
            </SegmentedBar>
          </div>
          <p class="m-0 text-xs text-muted-foreground">“跟随设备”会随系统外观自动切换；手动选择会覆盖系统设置。</p>
        </Card>
      </div>
    </div>
  </section>
</template>
