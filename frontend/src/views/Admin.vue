<script setup lang="ts">
import { computed, defineAsyncComponent, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ADMIN_SECTIONS, type AdminSection } from '../routes'
import type { Me } from '../api'
import { confirmDialog } from '../dialog'
import { Settings2, Users, Cpu, SlidersHorizontal, RefreshCw, LoaderCircle } from '@lucide/vue'

defineProps<{ me: Me }>()

interface SectionHandle {
  isDirty: () => boolean
  discard: () => void
  refresh: () => Promise<void>
  busy: boolean
}

const AdminUsers = defineAsyncComponent(() => import('../components/admin/AdminUsers.vue'))
const AdminAI = defineAsyncComponent(() => import('../components/admin/AdminAI.vue'))
const AdminSys = defineAsyncComponent(() => import('../components/admin/AdminSys.vue'))

// 子页在路由里（/admin/users|ai|sys）：刷新、回退和分享链接都落回同一块内容。
const route = useRoute()
const router = useRouter()
const tab = computed<AdminSection>(() => {
  const section = route.params.section as AdminSection | undefined
  return section && ADMIN_SECTIONS.includes(section) ? section : 'users'
})

// Mount each section only once it has been visited so deep-linking to /admin/sys
// never fires /api/v1/users or /api/v1/config/ai, while v-show preserves state
// across tab switches within the same session.
const visited = reactive<Record<AdminSection, boolean>>({
  users: false,
  ai: false,
  sys: false,
})
watch(
  tab,
  (sec) => {
    visited[sec] = true
  },
  { immediate: true },
)

const usersRef = ref<SectionHandle | null>(null)
const aiRef = ref<SectionHandle | null>(null)
const sysRef = ref<SectionHandle | null>(null)

function handleOf(section: AdminSection): SectionHandle | null {
  if (section === 'users') return usersRef.value
  if (section === 'ai') return aiRef.value
  return sysRef.value
}

function sectionDirty(section: AdminSection): boolean {
  return handleOf(section)?.isDirty() ?? false
}

function anyDirty(): boolean {
  return ADMIN_SECTIONS.some((s) => sectionDirty(s))
}

const refreshBusy = computed(() => handleOf(tab.value)?.busy ?? false)

function switchTab(next: AdminSection) {
  if (tab.value === next) return
  void router.push({ name: 'admin-section', params: { tab: 'admin', section: next } })
}

function refresh() {
  void handleOf(tab.value)?.refresh()
}

function onBeforeUnload(ev: BeforeUnloadEvent) {
  if (!anyDirty()) return
  ev.preventDefault()
  ev.returnValue = ''
}

// Admin is rendered under a layout outlet rather than <RouterView>, so router
// guard hooks (onBeforeRouteLeave/Update) never fire here; register a router
// beforeEach guard while mounted so leaving /admin or switching sections asks
// before discarding unsaved work.
let removeRouteGuard: (() => void) | undefined

onMounted(() => {
  window.addEventListener('beforeunload', onBeforeUnload)
  removeRouteGuard = router.beforeEach(async (to, from) => {
    if (from.params.tab !== 'admin') return true
    if (to.params.tab === 'admin') {
      const fromSec = (from.params.section as AdminSection | undefined) ?? 'users'
      const toSec = (to.params.section as AdminSection | undefined) ?? 'users'
      if (fromSec === toSec || !sectionDirty(fromSec)) return true
      const leave = await confirmDialog({
        title: '未保存的修改',
        message: '当前子页还有尚未保存的改动，切换会丢弃这些修改。',
        confirmText: '丢弃并切换',
        danger: true,
      })
      if (!leave) return false
      handleOf(fromSec)?.discard()
      return true
    }
    if (!anyDirty()) return true
    return await confirmDialog({
      title: '未保存的管理修改',
      message: '当前页面还有尚未保存的改动，离开会丢失这些修改。',
      confirmText: '丢弃并离开',
      danger: true,
    })
  })
})

onUnmounted(() => {
  removeRouteGuard?.()
  window.removeEventListener('beforeunload', onBeforeUnload)
})
</script>

<template>
  <div class="admin">
    <header class="page-head">
      <div class="title">
        <span class="icon-tile"><Settings2 :size="19" /></span>
        <div>
          <h2>管理</h2>
          <p>账号、模型与运行配置</p>
        </div>
      </div>
      <div class="head-actions">
        <div class="seg">
          <button type="button" :class="{ active: tab === 'users' }" @click="switchTab('users')"><Users :size="15" />用户</button>
          <button type="button" :class="{ active: tab === 'ai' }" @click="switchTab('ai')"><Cpu :size="15" />AI 模型</button>
          <button type="button" :class="{ active: tab === 'sys' }" @click="switchTab('sys')"><SlidersHorizontal :size="15" />运行配置</button>
        </div>
        <button type="button" :disabled="refreshBusy" @click="refresh">
          <LoaderCircle v-if="refreshBusy" class="spin" :size="15" />
          <RefreshCw v-else :size="15" />
          {{ refreshBusy ? '刷新中…' : '刷新' }}
        </button>
      </div>
    </header>

    <div v-if="visited.users" v-show="tab === 'users'" class="admin-panel">
      <AdminUsers ref="usersRef" :me="me" />
    </div>
    <div v-if="visited.ai" v-show="tab === 'ai'" class="admin-panel">
      <AdminAI ref="aiRef" />
    </div>
    <div v-if="visited.sys" v-show="tab === 'sys'" class="admin-panel">
      <AdminSys ref="sysRef" />
    </div>
  </div>
</template>

<style scoped>
.admin { display: grid; gap: 16px; }
.admin-panel { display: grid; gap: 16px; min-width: 0; }
.head-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; justify-content: flex-end; }

@media (max-width: 760px) {
  .head-actions { width: 100%; justify-content: space-between; }
}
</style>
