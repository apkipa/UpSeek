<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import { api, type Me, type SysUser } from '../../api'
import { friendlyError } from '../../errors'
import { toast } from '../../toast'
import { confirmDialog } from '../../dialog'
import { fmtDay } from '../../dates'
import AlertBanner from '../AlertBanner.vue'
import Pager from '../Pager.vue'
import { Badge } from '../ui/badge'
import { Button } from '../ui/button'
import { Card } from '../ui/card'
import { Input } from '../ui/input'
import { NativeSelect } from '../ui/native-select'
import { Skeleton } from '../ui/skeleton'
import { LoaderCircle, UserPlus, Users, Search as SearchIcon, X } from '@lucide/vue'

const props = defineProps<{ me: Me }>()

const users = ref<SysUser[]>([])
const usersLoading = ref(false)
const usersError = ref('')
const usersNotice = ref('')
const creating = ref(false)
const savingId = ref(0)
const usersQuery = ref('')
const usersPage = ref(1)
const usersTotal = ref(0)
const usersSize = 20
const selectedUser = ref<SysUser | null>(null)
const newPassword = ref('')
const resettingPassword = ref(false)
const revokingUser = ref(false)
const deletingUser = ref(false)
const newUser = reactive({ username: '', password: '', role: 'MEMBER' })
let usersDebounce: number | undefined
let usersSeq = 0

// Original row values drive a partial PATCH: sending an unchanged role makes the
// backend revoke that user's session for no reason.
const userSaved = reactive<Record<number, { status: string; role: string }>>({})

function isCurrent(u: SysUser) {
  return props.me.id === u.id
}

function isLocked(u: SysUser) {
  return isCurrent(u)
}

function userDirty(u: SysUser) {
  const saved = userSaved[u.id]
  if (!saved) return false
  return saved.status !== u.status || saved.role !== u.role
}

function isDirty(): boolean {
  return users.value.some((u) => userDirty(u))
}

function discard() {
  for (const u of users.value) {
    const saved = userSaved[u.id]
    if (saved) {
      u.status = saved.status
      u.role = saved.role
    }
  }
}

async function loadUsers(page = usersPage.value, force = false): Promise<boolean> {
  // Reloading the table replaces edited rows with server values; do not throw
  // away a pending role/status change without asking. Explicit actions that
  // already replaced the row (create/delete) pass force.
  if (!force && isDirty()) {
    const reload = await confirmDialog({
      title: '未保存的用户修改',
      message: '刷新会丢弃当前页尚未保存的角色与状态改动。',
      confirmText: '丢弃并刷新',
      danger: true,
    })
    if (!reload) return false
  }
  const seq = ++usersSeq
  usersLoading.value = true
  usersError.value = ''
  try {
    const list = await api.users({ q: usersQuery.value, page, size: usersSize })
    if (seq !== usersSeq) return true
    users.value = list.items
    usersTotal.value = list.total
    usersPage.value = list.page
    if (selectedUser.value) selectedUser.value = users.value.find((u) => u.id === selectedUser.value?.id) ?? null
    for (const u of users.value) userSaved[u.id] = { status: u.status, role: u.role }
    return true
  } catch (e) {
    if (seq !== usersSeq) return true
    users.value = []
    usersTotal.value = 0
    usersError.value = friendlyError(e)
    return true
  } finally {
    if (seq === usersSeq) usersLoading.value = false
  }
}

function scheduleUserSearch() {
  if (usersDebounce) window.clearTimeout(usersDebounce)
  usersDebounce = window.setTimeout(() => {
    usersPage.value = 1
    void loadUsers(1)
  }, 300)
}

function clearUserSearch() {
  if (usersDebounce) window.clearTimeout(usersDebounce)
  usersQuery.value = ''
  usersPage.value = 1
  void loadUsers(1)
}

function userPageCount() {
  return Math.max(1, Math.ceil(usersTotal.value / usersSize))
}

function gotoUsersPage(page: number) {
  const next = Math.min(userPageCount(), Math.max(1, page))
  if (next === usersPage.value) return
  void loadUsers(next)
}

function selectUser(u: SysUser) {
  selectedUser.value = u
  newPassword.value = ''
}

async function createUser() {
  usersError.value = ''
  usersNotice.value = ''
  creating.value = true
  try {
    await api.createUser({ ...newUser })
    usersNotice.value = `已创建用户 ${newUser.username}`
    toast('已创建用户 ' + newUser.username, 'ok')
    newUser.username = ''
    newUser.password = ''
    newUser.role = 'MEMBER'
    usersPage.value = 1
    await loadUsers(1, true)
  } catch (e) {
    usersError.value = friendlyError(e)
  } finally {
    creating.value = false
  }
}

async function saveUser(u: SysUser) {
  const saved = userSaved[u.id]
  if (!saved) {
    usersError.value = '原始值尚未加载，请刷新后再保存'
    return
  }
  const body: { status?: string; role?: string } = {}
  if (u.status !== saved.status) body.status = u.status
  if (u.role !== saved.role) body.role = u.role
  if (!body.status && !body.role) {
    usersNotice.value = `${u.username} 没有需要保存的改动`
    return
  }
  const what = [
    body.role ? `角色改为 ${body.role}` : '',
    body.status ? `状态改为 ${body.status}` : '',
  ].filter(Boolean).join('，')
  const apply = await confirmDialog({
    title: '确认修改用户',
    message: `确认修改 ${u.username}：${what}？角色或禁用变更会立即注销该用户的会话。`,
    confirmText: '应用修改',
    danger: body.status === 'DISABLED',
  })
  if (!apply) {
    u.status = saved.status
    u.role = saved.role
    return
  }
  usersError.value = ''
  usersNotice.value = ''
  savingId.value = u.id
  try {
    const res = await api.updateUser(u.id, body)
    // The API returns the effective row, so a partially-sent PATCH cannot leave
    // the table displaying a value the server did not accept.
    u.status = res.status || u.status
    u.role = res.role || u.role
    userSaved[u.id] = { status: u.status, role: u.role }
    usersNotice.value = `已更新 ${u.username}`
  } catch (e) {
    u.status = saved.status
    u.role = saved.role
    usersError.value = friendlyError(e)
  } finally {
    savingId.value = 0
  }
}

async function resetUserPassword() {
  const u = selectedUser.value
  if (!u || isLocked(u)) return
  if (newPassword.value.length < 8) {
    usersError.value = '新密码至少 8 位'
    return
  }
  const reset = await confirmDialog({
    title: '重置密码',
    message: '重置 ' + u.username + ' 的密码？该用户的所有会话会立即失效。',
    confirmText: '重置并注销会话',
    danger: true,
  })
  if (!reset) return
  usersError.value = ''
  resettingPassword.value = true
  try {
    await api.updateUser(u.id, { password: newPassword.value })
    newPassword.value = ''
    usersNotice.value = '已重置 ' + u.username + ' 的密码'
    toast('密码已重置，会话已失效', 'ok')
  } catch (e) {
    usersError.value = friendlyError(e)
  } finally {
    resettingPassword.value = false
  }
}

async function revokeUser() {
  const u = selectedUser.value
  if (!u || isLocked(u)) return
  const revoke = await confirmDialog({
    title: '强制下线',
    message: '强制 ' + u.username + ' 下线？该用户需要重新登录。',
    confirmText: '强制下线',
    danger: true,
  })
  if (!revoke) return
  usersError.value = ''
  revokingUser.value = true
  try {
    await api.updateUser(u.id, { revoke_sessions: true })
    usersNotice.value = '已强制 ' + u.username + ' 下线'
    toast('已强制下线', 'ok')
  } catch (e) {
    usersError.value = friendlyError(e)
  } finally {
    revokingUser.value = false
  }
}

async function deleteUser() {
  const u = selectedUser.value
  if (!u || isLocked(u)) return
  const remove = await confirmDialog({
    title: '删除用户',
    message: '永久删除用户 ' + u.username + '？已归档的视频不会删除，但该账号无法恢复。',
    confirmText: '永久删除',
    danger: true,
  })
  if (!remove) return
  usersError.value = ''
  deletingUser.value = true
  try {
    await api.deleteUser(u.id)
    selectedUser.value = null
    usersNotice.value = '已删除 ' + u.username
    toast('用户已删除', 'ok')
    const remaining = Math.max(0, usersTotal.value - 1)
    const maxPage = Math.max(1, Math.ceil(remaining / usersSize))
    await loadUsers(Math.min(usersPage.value, maxPage), true)
  } catch (e) {
    usersError.value = friendlyError(e)
  } finally {
    deletingUser.value = false
  }
}

const busy = computed(
  () =>
    usersLoading.value ||
    creating.value ||
    savingId.value !== 0 ||
    resettingPassword.value ||
    revokingUser.value ||
    deletingUser.value,
)

function refresh() {
  return loadUsers()
}

defineExpose({ isDirty, discard, refresh, busy })

onMounted(() => {
  void loadUsers()
})
onUnmounted(() => {
  if (usersDebounce) window.clearTimeout(usersDebounce)
})
</script>

<template>
  <Card class="grid gap-3.5">
    <header class="flex items-center justify-between gap-2.5">
      <h2 class="m-0 flex items-center gap-2 text-[15px] font-semibold">
        <span class="inline-grid size-7 flex-none place-items-center rounded-[8px] border border-brand/20 bg-brand-soft text-brand">
          <Users :size="15" />
        </span>
        用户
      </h2>
      <span class="text-xs text-muted-foreground tabular-nums">{{ usersTotal }} 个账号</span>
    </header>

    <AlertBanner v-if="usersError" tone="err">
      <span>{{ usersError }}</span>
      <Button type="button" variant="link" size="inline" @click="loadUsers()">重试</Button>
    </AlertBanner>
    <AlertBanner v-if="usersNotice" tone="ok">{{ usersNotice }}</AlertBanner>

    <form
      class="grid grid-cols-[1.2fr_1.2fr_148px_auto] items-end gap-2.5 max-[760px]:grid-cols-1"
      @submit.prevent="createUser"
    >
      <label class="grid gap-1 text-xs text-muted-foreground">
        <span>用户名</span>
        <Input v-model="newUser.username" autocomplete="off" required maxlength="64" />
      </label>
      <label class="grid gap-1 text-xs text-muted-foreground">
        <span>初始密码</span>
        <Input v-model="newUser.password" type="password" autocomplete="new-password" required minlength="8" />
      </label>
      <label class="grid gap-1 text-xs text-muted-foreground">
        <span>角色</span>
        <NativeSelect v-model="newUser.role">
          <option value="VIEWER">VIEWER</option>
          <option value="MEMBER">MEMBER</option>
          <option value="ADMIN">ADMIN</option>
        </NativeSelect>
      </label>
      <Button type="submit" :disabled="creating">
        <UserPlus :size="14" />{{ creating ? "创建中…" : "创建" }}
      </Button>
    </form>

    <form class="w-[min(360px,100%)]" @submit.prevent="loadUsers(1)">
      <div class="relative min-w-0">
        <SearchIcon :size="15" class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-muted-foreground" />
        <Input
          v-model="usersQuery"
          placeholder="搜索用户名"
          aria-label="搜索用户名"
          class="pr-[68px] pl-9"
          @input="scheduleUserSearch"
        />
        <div class="absolute top-1 right-1 bottom-1 flex items-center gap-0.5">
          <button
            v-if="usersQuery"
            type="button"
            class="grid size-6 cursor-pointer place-items-center rounded-[6px] border-0 bg-transparent text-muted-foreground transition-colors hover:bg-hover hover:text-foreground"
            aria-label="清空用户名搜索"
            title="清空搜索"
            @click="clearUserSearch"
          >
            <X :size="13" />
          </button>
          <Button
            type="submit"
            size="icon-sm"
            class="size-7 rounded-[7px] shadow-none"
            :disabled="usersLoading"
            :aria-label="usersLoading ? '搜索中' : '搜索用户名'"
            :aria-busy="usersLoading"
          >
            <LoaderCircle v-if="usersLoading" class="animate-spin" :size="14" />
            <SearchIcon v-else :size="14" />
          </Button>
        </div>
      </div>
    </form>

    <div v-if="usersLoading && !users.length" class="grid gap-2" aria-busy="true">
      <Skeleton v-for="i in 3" :key="i" class="h-[38px] rounded-[9px]" />
    </div>

    <div v-else class="overflow-x-auto transition-opacity" :class="{ 'opacity-65': usersLoading }">
      <table class="w-full border-collapse text-sm">
        <thead>
          <tr class="border-b border-border text-left text-xs font-medium text-muted-foreground">
            <th class="px-2 py-2 font-medium">用户名</th>
            <th class="px-2 py-2 font-medium">角色</th>
            <th class="px-2 py-2 font-medium">状态</th>
            <th class="px-2 py-2 font-medium">创建时间</th>
            <th class="px-2 py-2 font-medium" />
          </tr>
        </thead>
        <tbody class="[overflow-anchor:none]">
          <tr
            v-for="u in users"
            :key="u.id"
            class="border-b border-border transition-colors"
            :class="selectedUser?.id === u.id ? 'bg-brand/6' : 'hover:bg-hover-soft/50'"
          >
            <td class="px-2 py-2 align-middle">
              <div class="inline-flex items-center gap-1.5">
                <Button type="button" variant="link" size="inline" @click="selectUser(u)">{{ u.username }}</Button>
                <Badge v-if="isCurrent(u)">当前</Badge>
              </div>
            </td>
            <td class="w-40 px-2 py-2 align-middle">
              <NativeSelect v-model="u.role" :disabled="isLocked(u)">
                <option value="VIEWER">VIEWER</option>
                <option value="MEMBER">MEMBER</option>
                <option value="ADMIN">ADMIN</option>
              </NativeSelect>
            </td>
            <td class="w-40 px-2 py-2 align-middle">
              <NativeSelect v-model="u.status" :disabled="isLocked(u)">
                <option value="ACTIVE">ACTIVE</option>
                <option value="DISABLED">DISABLED</option>
              </NativeSelect>
            </td>
            <td class="px-2 py-2 align-middle text-xs text-muted-foreground tabular-nums">{{ fmtDay(u.created_at) }}</td>
            <td class="px-2 py-2 text-right align-middle">
              <div class="inline-flex items-center justify-end gap-2.5">
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  :disabled="isLocked(u) || savingId === u.id || !userDirty(u)"
                  @click="saveUser(u)"
                >
                  {{ savingId === u.id ? "保存中…" : userDirty(u) ? "保存" : "无改动" }}
                </Button>
                <Button type="button" variant="link" size="inline" class="text-xs" @click="selectUser(u)">管理</Button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <p v-if="!usersLoading && !users.length" class="m-0 text-[13px] text-muted-foreground">没有匹配的用户。</p>

    <Pager :page="usersPage" :page-count="userPageCount()" :disabled="usersLoading" @change="gotoUsersPage" />

    <div v-if="selectedUser" class="grid gap-2.5 rounded-[10px] border border-border bg-secondary/45 p-3.5">
      <header class="flex items-center justify-between gap-2.5">
        <strong class="text-sm font-semibold">{{ selectedUser.username }}</strong>
        <Button type="button" variant="link" size="inline" class="text-xs" @click="selectedUser = null">收起</Button>
      </header>
      <p v-if="isLocked(selectedUser)" class="m-0 text-xs text-muted-foreground">
        当前登录账号不能在这里重置密码、强制下线或删除。
      </p>
      <div v-else class="flex flex-wrap items-end gap-2">
        <label class="grid min-w-[220px] gap-1 text-xs text-muted-foreground max-[760px]:min-w-full">
          <span>新密码</span>
          <Input v-model="newPassword" type="password" autocomplete="new-password" minlength="8" placeholder="至少 8 位" />
        </label>
        <Button type="button" variant="outline" :disabled="resettingPassword || newPassword.length < 8" @click="resetUserPassword">
          {{ resettingPassword ? "重置中…" : "重置密码" }}
        </Button>
        <Button type="button" variant="outline" :disabled="revokingUser" @click="revokeUser">
          {{ revokingUser ? "处理中…" : "强制下线" }}
        </Button>
        <Button type="button" variant="danger-outline" :disabled="deletingUser" @click="deleteUser">
          {{ deletingUser ? "删除中…" : "删除用户" }}
        </Button>
      </div>
    </div>

    <p class="m-0 text-xs text-muted-foreground">
      当前登录账号的角色与状态不可在这里修改；角色变化、禁用、改密或强制下线会立即注销目标用户的 Redis 会话。
    </p>
  </Card>
</template>
