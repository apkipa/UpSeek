<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import {
  LoaderCircle,
  Pencil,
  Search as SearchIcon,
  Trash2,
  UserPlus,
  Users,
  X,
} from '@lucide/vue'
import { api, type Me, type SysUser } from '../../api'
import { fmtDay } from '../../dates'
import { confirmDialog } from '../../dialog'
import { friendlyError } from '../../errors'
import { toast } from '../../toast'
import AlertBanner from '../AlertBanner.vue'
import Pager from '../Pager.vue'
import AdminUserDrawer, { USER_ROLES } from './AdminUserDrawer.vue'
import { Badge } from '../ui/badge'
import { Button } from '../ui/button'
import { Card } from '../ui/card'
import { Input } from '../ui/input'
import { Skeleton } from '../ui/skeleton'

const props = defineProps<{ me: Me }>()

const users = ref<SysUser[]>([])
const usersLoading = ref(false)
const usersError = ref('')
const deletingId = ref(0)
const usersQuery = ref('')
const usersPage = ref(1)
const usersTotal = ref(0)
const usersSize = 20

let usersDebounce: number | undefined
let usersSeq = 0

const drawer = reactive<{
  open: boolean
  mode: 'create' | 'edit'
  user: SysUser | null
}>({
  open: false,
  mode: 'create',
  user: null,
})

function isCurrent(u: SysUser): boolean {
  return props.me.id === u.id
}

function roleBadgeLabel(role: string): string {
  return USER_ROLES.find((r) => r.value === role)?.badge ?? role
}

function isDirty(): boolean {
  return false
}

function discard() {
  drawer.open = false
}

async function loadUsers(page = usersPage.value): Promise<boolean> {
  const seq = ++usersSeq
  usersLoading.value = true
  usersError.value = ''
  try {
    const list = await api.users({ q: usersQuery.value, page, size: usersSize })
    if (seq !== usersSeq) return true
    users.value = list.items
    usersTotal.value = list.total
    usersPage.value = list.page
    if (drawer.open && drawer.mode === 'edit' && drawer.user) {
      const refreshed = users.value.find((u) => u.id === drawer.user?.id) ?? null
      drawer.user = refreshed
      if (!refreshed) drawer.open = false
    }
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

function userPageCount(): number {
  return Math.max(1, Math.ceil(usersTotal.value / usersSize))
}

function gotoUsersPage(page: number) {
  const next = Math.min(userPageCount(), Math.max(1, page))
  if (next === usersPage.value) return
  void loadUsers(next)
}

function openCreateDrawer() {
  drawer.mode = 'create'
  drawer.user = null
  drawer.open = true
}

function openEditDrawer(u: SysUser) {
  if (isCurrent(u)) return
  drawer.mode = 'edit'
  drawer.user = u
  drawer.open = true
}

async function onUserCreated() {
  drawer.open = false
  usersPage.value = 1
  await loadUsers(1)
}

function onUserUpdated(payload: { id: number; status: string; role: string }) {
  const target = users.value.find((u) => u.id === payload.id)
  if (target) {
    target.status = payload.status
    target.role = payload.role
  }
  drawer.open = false
}

async function onUserDeleted() {
  drawer.open = false
  const remaining = Math.max(0, usersTotal.value - 1)
  const maxPage = Math.max(1, Math.ceil(remaining / usersSize))
  await loadUsers(Math.min(usersPage.value, maxPage))
}

async function confirmDeleteUser(u: SysUser) {
  if (isCurrent(u) || deletingId.value !== 0) return
  const confirmed = await confirmDialog({
    title: '删除用户',
    message: `永久删除用户「${u.username}」？已归档的视频不会删除，但该账号无法恢复。`,
    confirmText: '永久删除',
    danger: true,
  })
  if (!confirmed) return
  usersError.value = ''
  deletingId.value = u.id
  try {
    await api.deleteUser(u.id)
    toast(`已删除用户 ${u.username}`, 'ok')
    const remaining = Math.max(0, usersTotal.value - 1)
    const maxPage = Math.max(1, Math.ceil(remaining / usersSize))
    await loadUsers(Math.min(usersPage.value, maxPage))
  } catch (e) {
    usersError.value = friendlyError(e)
  } finally {
    deletingId.value = 0
  }
}

const busy = computed(() => usersLoading.value || deletingId.value !== 0)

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
  <Card class="grid min-w-0 gap-3.5 px-5 py-[18px] max-[760px]:p-4">
    <header class="grid gap-1">
      <div class="flex flex-wrap items-center gap-2">
        <span class="inline-grid size-7 flex-none place-items-center rounded-[8px] border border-brand/20 bg-brand-soft text-brand">
          <Users :size="15" />
        </span>
        <h2 class="m-0 text-[15px] leading-[1.3] font-semibold">用户账号</h2>
        <Badge class="tabular-nums">{{ usersTotal }} 个账号</Badge>
      </div>
      <p class="m-0 text-[12.5px] leading-relaxed text-muted-foreground">
        管理系统登录账号、角色权限与活跃会话。当前登录账号请在侧栏「我的账号」中自助改密；修改他人角色、禁用或改密会立即注销其 Redis 会话。
      </p>
    </header>

    <AlertBanner v-if="usersError" tone="err">
      <span>{{ usersError }}</span>
      <Button type="button" variant="link" size="inline" @click="loadUsers()">重试</Button>
    </AlertBanner>

    <div class="flex flex-wrap items-center justify-between gap-2.5">
      <form class="w-[min(320px,100%)]" @submit.prevent="loadUsers(1)">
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

      <Button type="button" size="sm" @click="openCreateDrawer">
        <UserPlus :size="14" />新建用户
      </Button>
    </div>

    <div v-if="usersLoading && !users.length" class="grid gap-2" aria-busy="true">
      <Skeleton v-for="i in 3" :key="i" class="h-[42px] rounded-[9px]" />
    </div>

    <div
      v-else
      class="overflow-x-auto rounded-[10px] border border-border transition-opacity"
      :class="{ 'opacity-65': usersLoading }"
    >
      <div
        v-if="!users.length"
        class="flex flex-wrap items-center justify-between gap-2 bg-secondary/20 px-3.5 py-3 text-xs text-muted-foreground"
      >
        <span>{{ usersQuery ? `没有匹配「${usersQuery}」的用户。` : '暂无用户记录。' }}</span>
        <Button v-if="usersQuery" type="button" variant="link" size="inline" class="text-xs" @click="clearUserSearch">
          清空搜索
        </Button>
      </div>

      <table v-else class="w-full border-collapse text-[13px]">
        <thead>
          <tr class="border-b border-border bg-secondary/35 text-left text-xs font-medium text-muted-foreground">
            <th class="px-3 py-2 font-medium">用户名</th>
            <th class="px-3 py-2 font-medium">角色权限</th>
            <th class="px-3 py-2 font-medium">状态</th>
            <th class="px-3 py-2 font-medium">创建时间</th>
            <th class="w-32 px-3 py-2 text-right font-medium">操作</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-border [overflow-anchor:none]">
          <tr
            v-for="u in users"
            :key="u.id"
            class="transition-colors hover:bg-hover-soft/50"
          >
            <td class="px-3 py-2.5 align-middle">
              <div class="inline-flex items-center gap-2">
                <span
                  class="grid size-[25px] flex-none place-items-center rounded-full border border-brand/25 bg-brand-soft/65 text-[11px] font-semibold text-brand"
                >
                  {{ u.username.slice(0, 1).toUpperCase() }}
                </span>
                <span class="font-medium text-foreground">{{ u.username }}</span>
                <Badge v-if="isCurrent(u)" variant="brand">当前登录</Badge>
              </div>
            </td>

            <td class="px-3 py-2.5 align-middle">
              <Badge :variant="u.role === 'ADMIN' ? 'brand' : 'default'">
                {{ roleBadgeLabel(u.role) }}
              </Badge>
            </td>

            <td class="px-3 py-2.5 align-middle">
              <Badge :variant="u.status === 'ACTIVE' ? 'ok' : 'err'">
                {{ u.status === 'ACTIVE' ? '正常' : '已禁用' }}
              </Badge>
            </td>

            <td class="px-3 py-2.5 align-middle text-xs text-muted-foreground tabular-nums">
              {{ fmtDay(u.created_at) }}
            </td>

            <td class="px-3 py-2.5 text-right align-middle">
              <span v-if="isCurrent(u)" class="text-xs text-muted-foreground">当前账号</span>
              <div v-else class="inline-flex items-center justify-end gap-1">
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  :aria-label="'编辑 ' + u.username"
                  @click="openEditDrawer(u)"
                >
                  <Pencil :size="12" />编辑
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="xs"
                  class="text-muted-foreground hover:bg-err/10 hover:text-err"
                  :disabled="deletingId === u.id"
                  :aria-label="'删除 ' + u.username"
                  @click="confirmDeleteUser(u)"
                >
                  <LoaderCircle v-if="deletingId === u.id" :size="12" class="animate-spin" />
                  <Trash2 v-else :size="12" />
                  删除
                </Button>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <Pager
      v-if="userPageCount() > 1"
      :page="usersPage"
      :page-count="userPageCount()"
      :disabled="usersLoading"
      @change="gotoUsersPage"
    />

    <AdminUserDrawer
      :open="drawer.open"
      :mode="drawer.mode"
      :user="drawer.user"
      @close="drawer.open = false"
      @created="onUserCreated"
      @updated="onUserUpdated"
      @deleted="onUserDeleted"
    />
  </Card>
</template>
