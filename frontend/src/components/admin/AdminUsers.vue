<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import { api, type Me, type SysUser } from '../../api'
import { friendlyError } from '../../errors'
import { toast } from '../../toast'
import { confirmDialog } from '../../dialog'
import { fmtDay } from '../../dates'
import Pager from '../Pager.vue'
import { LoaderCircle, UserPlus, Search as SearchIcon } from '@lucide/vue'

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

async function loadUsers(page = usersPage.value, force = false) {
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
    if (!reload) return
  }
  const seq = ++usersSeq
  usersLoading.value = true
  usersError.value = ''
  try {
    const list = await api.users({ q: usersQuery.value, page, size: usersSize })
    if (seq !== usersSeq) return
    users.value = list.items
    usersTotal.value = list.total
    usersPage.value = list.page
    if (selectedUser.value) selectedUser.value = users.value.find((u) => u.id === selectedUser.value?.id) ?? null
    for (const u of users.value) userSaved[u.id] = { status: u.status, role: u.role }
  } catch (e) {
    if (seq !== usersSeq) return
    users.value = []
    usersTotal.value = 0
    usersError.value = friendlyError(e)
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
  <section class="card">
    <header class="sec-head">
      <h3>用户</h3>
      <span class="muted">{{ usersTotal }} 个账号</span>
    </header>
    <p v-if="usersError" class="error" role="alert">{{ usersError }}</p>
    <p v-if="usersNotice" class="ok">{{ usersNotice }}</p>
    <form class="user-form" @submit.prevent="createUser">
      <label><span>用户名</span><input v-model="newUser.username" autocomplete="off" required maxlength="64" /></label>
      <label><span>初始密码</span><input v-model="newUser.password" type="password" autocomplete="new-password" required minlength="8" /></label>
      <label><span>角色</span>
        <select v-model="newUser.role">
          <option value="VIEWER">VIEWER</option>
          <option value="MEMBER">MEMBER</option>
          <option value="ADMIN">ADMIN</option>
        </select>
      </label>
      <button class="primary" :disabled="creating"><UserPlus :size="14" />{{ creating ? '创建中…' : '创建' }}</button>
    </form>

    <form class="user-tools" @submit.prevent="loadUsers(1)">
      <div class="input-wrap user-search">
        <SearchIcon :size="15" />
        <input v-model="usersQuery" placeholder="搜索用户名" aria-label="搜索用户名" @input="scheduleUserSearch" />
        <button
          type="submit"
          class="search-submit"
          :disabled="usersLoading"
          :aria-label="usersLoading ? '搜索中' : '搜索用户名'"
          :aria-busy="usersLoading"
        >
          <LoaderCircle v-if="usersLoading" class="spin" :size="14" />
          <SearchIcon v-else :size="14" />
        </button>
      </div>
    </form>

    <div v-if="usersLoading" class="skeleton-list" aria-busy="true">
      <div v-for="i in 3" :key="i" class="skeleton"></div>
    </div>
    <div v-else class="table-wrap">
      <table>
        <thead><tr><th>用户名</th><th>角色</th><th>状态</th><th>创建时间</th><th></th></tr></thead>
        <tbody>
          <tr v-for="u in users" :key="u.id" :class="{ selected: selectedUser?.id === u.id }">
            <td>
              <button class="link" @click="selectUser(u)">{{ u.username }}</button>
              <span v-if="isCurrent(u)" class="badge">当前</span>
            </td>
            <td>
              <select v-model="u.role" :disabled="isLocked(u)">
                <option value="VIEWER">VIEWER</option>
                <option value="MEMBER">MEMBER</option>
                <option value="ADMIN">ADMIN</option>
              </select>
            </td>
            <td>
              <select v-model="u.status" :disabled="isLocked(u)">
                <option value="ACTIVE">ACTIVE</option>
                <option value="DISABLED">DISABLED</option>
              </select>
            </td>
            <td class="muted">{{ fmtDay(u.created_at) }}</td>
            <td class="right">
              <button :disabled="isLocked(u) || savingId === u.id || !userDirty(u)" @click="saveUser(u)">
                {{ savingId === u.id ? '保存中…' : userDirty(u) ? '保存' : '无改动' }}
              </button>
              <button class="link" @click="selectUser(u)">管理</button>
            </td>
          </tr>
        </tbody>
      </table>
    </div>
    <p v-if="!usersLoading && !users.length" class="muted">没有匹配的用户。</p>

    <Pager :page="usersPage" :page-count="userPageCount()" :disabled="usersLoading" @change="gotoUsersPage" />

    <div v-if="selectedUser" class="user-detail">
      <header>
        <strong>{{ selectedUser.username }}</strong>
        <button class="link" @click="selectedUser = null">收起</button>
      </header>
      <p v-if="isLocked(selectedUser)" class="muted small">当前登录账号不能在这里重置密码、强制下线或删除。</p>
      <div v-else class="user-actions">
        <label>新密码
          <input v-model="newPassword" type="password" autocomplete="new-password" minlength="8" placeholder="至少 8 位" />
        </label>
        <button :disabled="resettingPassword || newPassword.length < 8" @click="resetUserPassword">
          {{ resettingPassword ? '重置中…' : '重置密码' }}
        </button>
        <button :disabled="revokingUser" @click="revokeUser">{{ revokingUser ? '处理中…' : '强制下线' }}</button>
        <button class="danger" :disabled="deletingUser" @click="deleteUser">{{ deletingUser ? '删除中…' : '删除用户' }}</button>
      </div>
    </div>
    <p class="muted small">当前登录账号的角色与状态不可在这里修改；角色变化、禁用、改密或强制下线会立即注销目标用户的 Redis 会话。</p>
  </section>
</template>

<style scoped>
.sec-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
.sec-head h3 { margin: 0; font-size: 16px; }
.user-form { display: grid; grid-template-columns: 1.2fr 1.2fr 140px auto; gap: 10px; align-items: end; margin: 14px 0 18px; }
.user-form label { display: grid; gap: 4px; font-size: 12px; color: var(--muted); }
.user-form input { font-size: 14px; }
.user-tools { margin: 4px 0 12px; }
.user-search { width: min(360px, 100%); }
.user-search > input { padding-right: 46px; }
.user-search button.search-submit {
  position: absolute; right: 4px; top: 4px; bottom: 4px;
  width: 34px; min-height: 0; height: auto; padding: 0; border-radius: 7px;
  display: grid; place-items: center; border: 0; box-shadow: none;
  background: var(--accent-soft); color: var(--accent);
}
.user-search button.search-submit:hover:not(:disabled) {
  background: rgba(124, 150, 255, .2); color: var(--accent);
}
.table-wrap { overflow-x: auto; }
.user-detail { border: 1px solid var(--line); border-radius: 9px; padding: 12px; margin-top: 12px; display: grid; gap: 10px; }
.user-detail header { display: flex; justify-content: space-between; gap: 10px; }
.user-actions { display: flex; gap: 8px; align-items: end; flex-wrap: wrap; }
.user-actions label { display: grid; gap: 4px; font-size: 12px; color: var(--muted); min-width: 220px; }
tr.selected td { background: rgba(94, 178, 255, .06); }
.link { background: none; border: none; color: var(--accent); cursor: pointer; padding: 0 4px; }
.skeleton-list { display: grid; gap: 8px; }
.skeleton { height: 38px; border-radius: 9px; }
/* A page flip rebuilds every row, so the element the browser had chosen as its
   scroll anchor is destroyed and anchoring is skipped for that frame. Excluding
   the rows leaves the pager as the only eligible anchor, which keeps it in place
   when the next page is a different height. */
table { width: 100%; border-collapse: collapse; font-size: 14px; }
tbody { overflow-anchor: none; }
th, td { text-align: left; padding: 8px 6px; border-bottom: 1px solid var(--line); vertical-align: middle; }
th { color: var(--muted); font-weight: 500; font-size: 12px; }
td.right { text-align: right; }
td .badge { margin-left: 6px; }
.error { color: var(--err); }
.ok { color: var(--ok); }
.danger { border-color: rgba(226, 86, 79, .55); color: var(--err); }

@media (max-width: 760px) {
  .user-form { grid-template-columns: 1fr; }
  .user-actions label { min-width: 100%; }
}
</style>
