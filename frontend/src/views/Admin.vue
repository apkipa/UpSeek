<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { ADMIN_SECTIONS, type AdminSection } from '../routes'
import type { Me } from '../api'
import { confirmDialog } from '../dialog'
import { useRefreshSpin } from '../useRefreshSpin'
import PageHeader from '../components/PageHeader.vue'
import SegmentedBar from '../components/SegmentedBar.vue'
import AdminUsers from '../components/admin/AdminUsers.vue'
import AdminAI from '../components/admin/AdminAI.vue'
import AdminSys from '../components/admin/AdminSys.vue'
import { Button } from '../components/ui/button'
import { Settings2, Users, Cpu, SlidersHorizontal, RefreshCw } from '@lucide/vue'

defineProps<{ me: Me }>()

interface SectionHandle {
  isDirty: () => boolean
  discard: () => void
  refresh: () => Promise<boolean>
  busy: boolean
}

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

const sectionBusy = computed(() => handleOf(tab.value)?.busy ?? false)
const refreshSpin = useRefreshSpin()
const refreshing = computed(() => refreshSpin.spinning.value)

function switchTab(next: AdminSection) {
  if (tab.value === next) return
  void router.push({ name: 'admin-section', params: { tab: 'admin', section: next } })
}

async function refresh() {
  const handle = handleOf(tab.value)
  if (!handle || handle.busy || refreshing.value) return
  if (handle.isDirty()) {
    const didReload = await handle.refresh()
    if (didReload) void refreshSpin.run(async () => {})
    return
  }
  await refreshSpin.run(() => handle.refresh())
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
  <div class="grid gap-4">
    <PageHeader title="管理" subtitle="账号、模型与运行配置">
      <template #icon><Settings2 :size="19" /></template>
      <template #actions>
        <SegmentedBar>
          <button
            type="button"
            class="inline-flex h-8 items-center justify-center gap-1.5 rounded-[7px] border px-3 text-[13px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft"
            :class="tab === 'users'
              ? 'border-brand/35 bg-brand-soft text-foreground'
              : 'border-transparent bg-transparent text-muted-foreground hover:text-foreground'"
            @click="switchTab('users')"
          >
            <Users :size="15" />用户
          </button>
          <button
            type="button"
            class="inline-flex h-8 items-center justify-center gap-1.5 rounded-[7px] border px-3 text-[13px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft"
            :class="tab === 'ai'
              ? 'border-brand/35 bg-brand-soft text-foreground'
              : 'border-transparent bg-transparent text-muted-foreground hover:text-foreground'"
            @click="switchTab('ai')"
          >
            <Cpu :size="15" />AI 模型
          </button>
          <button
            type="button"
            class="inline-flex h-8 items-center justify-center gap-1.5 rounded-[7px] border px-3 text-[13px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft"
            :class="tab === 'sys'
              ? 'border-brand/35 bg-brand-soft text-foreground'
              : 'border-transparent bg-transparent text-muted-foreground hover:text-foreground'"
            @click="switchTab('sys')"
          >
            <SlidersHorizontal :size="15" />运行配置
          </button>
        </SegmentedBar>
        <Button
          type="button"
          variant="outline"
          size="icon-lg"
          :disabled="sectionBusy && !refreshing"
          :aria-label="refreshing ? '正在刷新' : '刷新当前页'"
          :aria-busy="refreshing"
          title="刷新"
          @click="refresh"
        >
          <RefreshCw :size="15" :class="refreshing ? 'animate-[spin_0.6s_linear_infinite] text-brand' : ''" />
        </Button>
      </template>
    </PageHeader>

    <div v-if="visited.users" v-show="tab === 'users'" class="grid min-w-0 gap-4">
      <AdminUsers ref="usersRef" :me="me" />
    </div>
    <div v-if="visited.ai" v-show="tab === 'ai'" class="grid min-w-0 gap-4">
      <AdminAI ref="aiRef" />
    </div>
    <div v-if="visited.sys" v-show="tab === 'sys'" class="grid min-w-0 gap-4">
      <AdminSys ref="sysRef" />
    </div>
  </div>
</template>
