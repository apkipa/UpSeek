<script lang="ts">
export interface RoleOption {
  value: 'MEMBER' | 'VIEWER' | 'ADMIN'
  label: string
  badge: string
  desc: string
}

export const USER_ROLES: RoleOption[] = [
  {
    value: 'MEMBER',
    label: '成员',
    badge: '成员 · MEMBER',
    desc: '可新建归档、多模态检索、触发 AI 导读与单轨重做。',
  },
  {
    value: 'VIEWER',
    label: '只读访客',
    badge: '只读 · VIEWER',
    desc: '仅可浏览归档库、播放视频与执行多模态检索。',
  },
  {
    value: 'ADMIN',
    label: '管理员',
    badge: '管理员 · ADMIN',
    desc: '拥有全部权限，可管理用户账号、AI 模型与系统运行配置。',
  },
]
</script>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  Eye,
  EyeOff,
  LoaderCircle,
  LogOut,
  Trash2,
  UserCog,
  UserPlus,
  X,
} from '@lucide/vue'
import { api, type SysUser } from '../../api'
import { fmtDay } from '../../dates'
import { confirmDialog } from '../../dialog'
import { friendlyError } from '../../errors'
import { toast } from '../../toast'
import AlertBanner from '../AlertBanner.vue'
import { Button } from '../ui/button'
import { Input } from '../ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '../ui/select'
import { Sheet, SheetClose, SheetContent, SheetDescription, SheetTitle } from '../ui/sheet'

const STATUS_OPTIONS = [
  { value: 'ACTIVE', label: '正常启用', desc: '允许正常登录与访问系统' },
  { value: 'DISABLED', label: '禁用登录', desc: '禁止登录，保存后立即注销该账号全部会话' },
] as const

const props = defineProps<{
  open: boolean
  mode: 'create' | 'edit'
  user: SysUser | null
}>()

const emit = defineEmits<{
  close: []
  created: [username: string]
  updated: [payload: { id: number; status: string; role: string; username: string }]
  deleted: [user: SysUser]
}>()

const username = ref('')
const password = ref('')
const role = ref<string>('MEMBER')
const status = ref<string>('ACTIVE')
const pwdRevealed = ref(false)

const saving = ref(false)
const revoking = ref(false)
const deleting = ref(false)
const error = ref('')
const notice = ref('')

const busy = computed(() => saving.value || revoking.value || deleting.value)

watch(
  () => props.open,
  (open) => {
    if (!open) return
    if (props.mode === 'edit' && props.user) {
      username.value = props.user.username
      password.value = ''
      role.value = props.user.role
      status.value = props.user.status
    } else {
      username.value = ''
      password.value = ''
      role.value = 'MEMBER'
      status.value = 'ACTIVE'
    }
    pwdRevealed.value = false
    saving.value = false
    revoking.value = false
    deleting.value = false
    error.value = ''
    notice.value = ''
  },
  { immediate: true },
)

const currentRoleSpec = computed(
  () => USER_ROLES.find((r) => r.value === role.value) ?? USER_ROLES[0],
)

const currentStatusSpec = computed(
  () => STATUS_OPTIONS.find((s) => s.value === status.value) ?? STATUS_OPTIONS[0],
)

const hasEditChanges = computed(() => {
  if (props.mode !== 'edit' || !props.user) return false
  return (
    role.value !== props.user.role ||
    status.value !== props.user.status ||
    password.value.length > 0
  )
})

const willRevokeSessions = computed(() => {
  if (props.mode !== 'edit' || !props.user) return false
  return (
    role.value !== props.user.role ||
    (status.value === 'DISABLED' && props.user.status !== 'DISABLED') ||
    password.value.length > 0
  )
})

async function submitForm() {
  if (busy.value) return
  error.value = ''
  notice.value = ''

  if (props.mode === 'create') {
    const trimmed = username.value.trim()
    if (!trimmed) {
      error.value = '请填写用户名'
      return
    }
    if (trimmed.length > 64) {
      error.value = '用户名长度不能超过 64 个字符'
      return
    }
    if (password.value.length < 8) {
      error.value = '初始密码至少 8 位'
      return
    }
    saving.value = true
    try {
      await api.createUser({
        username: trimmed,
        password: password.value,
        role: role.value,
      })
      toast(`已创建用户 ${trimmed}`, 'ok')
      emit('created', trimmed)
    } catch (e) {
      error.value = friendlyError(e)
    } finally {
      saving.value = false
    }
    return
  }

  const u = props.user
  if (!u || !hasEditChanges.value) return
  if (password.value.length > 0 && password.value.length < 8) {
    error.value = '新密码至少 8 位'
    return
  }

  const body: { status?: string; role?: string; password?: string } = {}
  if (status.value !== u.status) body.status = status.value
  if (role.value !== u.role) body.role = role.value
  if (password.value.length > 0) body.password = password.value

  if (body.status === 'DISABLED') {
    const confirmed = await confirmDialog({
      title: '禁用账号',
      message: `禁用用户「${u.username}」？禁用后该用户将立即被强制下线且无法登录。`,
      confirmText: '确认禁用',
      danger: true,
    })
    if (!confirmed) return
  }

  saving.value = true
  try {
    const res = await api.updateUser(u.id, body)
    toast(`已更新用户 ${u.username}`, 'ok')
    emit('updated', {
      id: u.id,
      status: res.status || status.value,
      role: res.role || role.value,
      username: u.username,
    })
  } catch (e) {
    error.value = friendlyError(e)
  } finally {
    saving.value = false
  }
}

async function revokeSessions() {
  const u = props.user
  if (!u || busy.value) return
  const confirmed = await confirmDialog({
    title: '强制下线',
    message: `强制用户「${u.username}」下线？该账号的所有活跃会话会立即失效，需要重新登录。`,
    confirmText: '强制下线',
    danger: true,
  })
  if (!confirmed) return
  error.value = ''
  notice.value = ''
  revoking.value = true
  try {
    await api.updateUser(u.id, { revoke_sessions: true })
    notice.value = `已注销「${u.username}」的全部活跃登录会话`
    toast('已强制下线', 'ok')
  } catch (e) {
    error.value = friendlyError(e)
  } finally {
    revoking.value = false
  }
}

async function removeUser() {
  const u = props.user
  if (!u || busy.value) return
  const confirmed = await confirmDialog({
    title: '删除用户',
    message: `永久删除用户「${u.username}」？已归档的视频不会删除，但该账号无法恢复。`,
    confirmText: '永久删除',
    danger: true,
  })
  if (!confirmed) return
  error.value = ''
  deleting.value = true
  try {
    await api.deleteUser(u.id)
    toast(`已删除用户 ${u.username}`, 'ok')
    emit('deleted', u)
  } catch (e) {
    error.value = friendlyError(e)
  } finally {
    deleting.value = false
  }
}
</script>

<template>
  <Sheet :open="open" @update:open="(v: boolean) => { if (!v && !busy) emit('close') }">
    <SheetContent class="w-[min(440px,100%)]">
      <header class="flex items-center gap-2.5 border-b border-border px-4 py-3.5">
        <span class="grid size-[30px] flex-none place-items-center rounded-[9px] bg-brand-soft text-brand">
          <UserPlus v-if="mode === 'create'" :size="16" />
          <UserCog v-else :size="16" />
        </span>
        <div class="grid min-w-0 flex-1 gap-0.5">
          <SheetTitle class="m-0 text-[14px] font-semibold text-foreground">
            {{ mode === 'create' ? '新建用户' : `编辑用户 · ${user?.username ?? ''}` }}
          </SheetTitle>
          <SheetDescription class="m-0 text-[11.5px] text-muted-foreground">
            {{ mode === 'create' ? '创建系统登录账号并分配初始角色' : `创建于 ${user ? fmtDay(user.created_at) : '-'}` }}
          </SheetDescription>
        </div>
        <SheetClose as-child>
          <Button type="button" variant="ghost" size="icon-sm" :disabled="busy" aria-label="关闭抽屉">
            <X :size="16" />
          </Button>
        </SheetClose>
      </header>

      <form
        id="admin-user-drawer-form"
        class="grid content-start gap-3.5 overflow-y-auto px-4 py-4 [scrollbar-gutter:stable]"
        @submit.prevent="submitForm"
      >
        <!-- Username -->
        <div v-if="mode === 'create'" class="grid gap-1.5">
          <span class="text-xs font-medium text-foreground-soft">用户名</span>
          <Input
            v-model="username"
            maxlength="64"
            placeholder="输入登录用户名（最长 64 字符）"
            aria-label="用户名"
            autocomplete="off"
            spellcheck="false"
            @input="error = ''"
          />
        </div>

        <!-- Role Select -->
        <div class="grid gap-1.5">
          <span class="text-xs font-medium text-foreground-soft">角色权限</span>
          <Select
            :model-value="role"
            @update:model-value="(v) => { role = String(v); error = ''; notice = '' }"
          >
            <SelectTrigger aria-label="角色权限">
              <SelectValue placeholder="选择角色权限">
                {{ currentRoleSpec.badge }}
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem v-for="opt in USER_ROLES" :key="opt.value" :value="opt.value">
                <span>{{ opt.label }}</span>
                <template #meta>
                  <span class="ml-auto font-mono text-[11px] text-muted-foreground">{{ opt.value }}</span>
                </template>
              </SelectItem>
            </SelectContent>
          </Select>
          <span class="text-[11.5px] leading-snug text-muted-foreground">
            {{ currentRoleSpec.desc }}
          </span>
        </div>

        <!-- Status Select (Edit mode only) -->
        <div v-if="mode === 'edit'" class="grid gap-1.5">
          <span class="text-xs font-medium text-foreground-soft">账号状态</span>
          <Select
            :model-value="status"
            @update:model-value="(v) => { status = String(v); error = ''; notice = '' }"
          >
            <SelectTrigger aria-label="账号状态">
              <SelectValue placeholder="选择账号状态">
                {{ currentStatusSpec.label }}
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem v-for="st in STATUS_OPTIONS" :key="st.value" :value="st.value">
                <span>{{ st.label }}</span>
                <template #meta>
                  <span class="ml-auto font-mono text-[11px] text-muted-foreground">{{ st.value }}</span>
                </template>
              </SelectItem>
            </SelectContent>
          </Select>
        </div>

        <!-- Password (required in create mode, optional reset in edit mode) -->
        <div class="grid gap-1.5">
          <span class="text-xs font-medium text-foreground-soft">
            {{ mode === 'create' ? '初始密码' : '重置登录密码（可选）' }}
          </span>
          <div class="relative">
            <Input
              v-model="password"
              :type="pwdRevealed ? 'text' : 'password'"
              :placeholder="mode === 'create' ? '至少 8 位字符' : '留空保持原密码不变；填写则至少 8 位'"
              :aria-label="mode === 'create' ? '初始密码' : '新密码'"
              autocomplete="new-password"
              spellcheck="false"
              class="pr-9"
              @input="error = ''; notice = ''"
            />
            <button
              v-if="password"
              type="button"
              class="absolute top-1/2 right-1.5 grid size-6 -translate-y-1/2 place-items-center rounded-[6px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
              :aria-label="pwdRevealed ? '隐藏密码' : '显示密码'"
              @click="pwdRevealed = !pwdRevealed"
            >
              <EyeOff v-if="pwdRevealed" :size="13" />
              <Eye v-else :size="13" />
            </button>
          </div>
        </div>

        <!-- Session Revoke Action (Edit mode only) -->
        <div
          v-if="mode === 'edit'"
          class="flex items-center justify-between gap-3 rounded-[9px] border border-border/80 bg-secondary/25 px-3 py-2.5"
        >
          <div class="grid gap-0.5">
            <span class="text-[13px] font-medium text-foreground">活跃登录会话</span>
            <span class="text-xs text-muted-foreground">不改密、仅强制注销该用户全部已登录设备</span>
          </div>
          <Button
            type="button"
            variant="outline"
            size="xs"
            class="flex-none"
            :disabled="busy"
            @click="revokeSessions"
          >
            <LoaderCircle v-if="revoking" :size="12" class="animate-spin" />
            <LogOut v-else :size="12" />
            {{ revoking ? '处理中…' : '强制下线' }}
          </Button>
        </div>

        <p
          v-if="willRevokeSessions"
          class="m-0 rounded-[8px] border border-warn/25 bg-warn/8 px-3 py-2 text-xs text-foreground-soft"
        >
          保存本次修改后，该用户现有的 Redis 登录会话将立即失效。
        </p>

        <AlertBanner v-if="error" tone="err">{{ error }}</AlertBanner>
        <p v-else-if="notice" class="m-0 text-xs text-ok">{{ notice }}</p>
      </form>

      <footer class="flex flex-wrap items-center gap-2 border-t border-border bg-[color:var(--modal-foot-bg)] px-4 py-3">
        <Button
          v-if="mode === 'edit'"
          type="button"
          variant="danger-outline"
          size="sm"
          :disabled="busy"
          @click="removeUser"
        >
          <LoaderCircle v-if="deleting" :size="13" class="animate-spin" />
          <Trash2 v-else :size="13" />
          {{ deleting ? '删除中…' : '删除用户' }}
        </Button>

        <div class="ml-auto flex items-center gap-2">
          <Button type="button" variant="outline" size="sm" :disabled="busy" @click="emit('close')">
            取消
          </Button>
          <Button
            type="submit"
            form="admin-user-drawer-form"
            size="sm"
            :disabled="busy || (mode === 'edit' && !hasEditChanges)"
          >
            <LoaderCircle v-if="saving" :size="13" class="animate-spin" />
            {{ mode === 'create' ? (saving ? '创建中…' : '创建用户') : (saving ? '保存中…' : '保存修改') }}
          </Button>
        </div>
      </footer>
    </SheetContent>
  </Sheet>
</template>
