<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from "vue"
import { useRoute, useRouter } from "vue-router"
import type { Tab } from "./routes"
import Login from "./views/Login.vue"
import Library from "./views/Library.vue"
import CreatorDetail from "./views/CreatorDetail.vue"
import Tasks from "./views/Tasks.vue"
import VideoDetail from "./views/VideoDetail.vue"
import Admin from "./views/Admin.vue"
import Account from "./views/Account.vue"
import Upload from "./views/Upload.vue"
import ToastHost from "./components/ToastHost.vue"
import DialogHost from "./components/DialogHost.vue"
import { Button } from "./components/ui/button"
import { api, type Me } from "./api"
import { toast } from "./toast"
import { uploadState } from "./uploadState"
import { themeMode, cycleTheme, themeLabel } from "./theme"
import {
  Archive, LibraryBig, ListTodo, Settings2, Plus, LogOut,
  CloudUpload, WifiOff, LoaderCircle, Monitor, Sun, Moon, PanelLeftClose, PanelLeftOpen,
} from "@lucide/vue"

const me = ref<Me | null>(null)
const loading = ref(true)
const route = useRoute()
const router = useRouter()
// URL state lives in the router; the shell reads it instead of keeping copies.
const tab = computed<Tab>(() => (route.params.tab as Tab | undefined) ?? "library")
const videoId = computed<number | null>(() => (route.name === "video" ? Number(route.params.id) : null))
const creatorId = computed<number | null>(() => (route.name === "creator" ? Number(route.params.id) : null))
const isAdmin = computed(() => me.value?.role === "ADMIN")
const canWrite = computed(() => Boolean(me.value && me.value.role !== "VIEWER"))
const SIDEBAR_KEY = "upseek.sidebar.collapsed"

function readSidebarCollapsed(): boolean {
  try {
    return localStorage.getItem(SIDEBAR_KEY) === "1"
  } catch {
    return false
  }
}

const sidebarCollapsed = ref(readSidebarCollapsed())
function toggleSidebar() {
  sidebarCollapsed.value = !sidebarCollapsed.value
  try {
    localStorage.setItem(SIDEBAR_KEY, sidebarCollapsed.value ? "1" : "0")
  } catch {
    // Persistence is best-effort; keep the current session usable.
  }
}

const creating = computed(() => route.name === "new")
const isDetail = computed(() => videoId.value !== null || creatorId.value !== null)
const online = ref(typeof navigator === "undefined" ? true : navigator.onLine)
const sessionNotice = ref("")
const uploadBanner = computed(() => uploadState.busy && !creating.value)
const libraryRef = ref<{ reload: () => Promise<void> } | null>(null)
let libraryDirty = false

async function reloadLibrary() {
  libraryDirty = false
  await libraryRef.value?.reload()
}

const activeTab = computed<Tab>(() => {
  if (tab.value === "admin" && !isAdmin.value) return "library"
  if (tab.value === "tasks" && !canWrite.value) return "library"
  return tab.value
})

const libraryVisible = computed(() => !isDetail.value && !creating.value && activeTab.value === "library")
const mainScrollEl = ref<HTMLElement | null>(null)
let libraryScrollTop = 0

function onMainScroll() {
  if (libraryVisible.value && mainScrollEl.value) {
    libraryScrollTop = mainScrollEl.value.scrollTop
  }
}

watch(
  libraryVisible,
  (now, was) => {
    if (was && !now && mainScrollEl.value) {
      libraryScrollTop = mainScrollEl.value.scrollTop
    }
  },
  { flush: "sync" },
)

watch(
  () => `${activeTab.value}:${String(route.params.section ?? "")}:${videoId.value ?? ""}:${creatorId.value ?? ""}:${creating.value ? "1" : "0"}`,
  (nextKey, prevKey) => {
    if (nextKey === prevKey) return
    const el = mainScrollEl.value
    if (!el) return
    el.scrollTop = libraryVisible.value ? libraryScrollTop : 0
  },
  { flush: "post" },
)

watch(
  libraryVisible,
  (visible) => {
    if (visible && libraryDirty) {
      nextTick(() => void reloadLibrary())
    }
  },
)

async function navigate(next: Tab) {
  sessionNotice.value = ""
  const failure = await router.push({ name: "tab", params: { tab: next } })
  if (failure) return
  if (next === "library" && libraryDirty) void reloadLibrary()
}

function openLibrary() {
  if (libraryVisible.value) {
    libraryScrollTop = 0
    if (mainScrollEl.value) mainScrollEl.value.scrollTop = 0
  }
  void navigate("library")
}
function openTasks() { void navigate("tasks") }
function openAdmin() { void navigate("admin") }
function openAccount() { void navigate("account") }

function openCreate() {
  if (creating.value) return
  void router.push({ name: "new" })
}

function popOrTab(fallback: Tab) {
  if (window.history.state?.back) router.back()
  else void router.replace({ name: "tab", params: { tab: fallback } })
}

function closeCreate() {
  popOrTab("library")
}

function openVideo(id: number) {
  void router.push({ name: "video", params: { tab: activeTab.value, id } })
}

function openCreator(id: number) {
  void router.push({ name: "creator", params: { tab: activeTab.value, id } })
}

function backFromVideo() {
  popOrTab(activeTab.value)
}

function backFromCreator() {
  popOrTab(activeTab.value)
}

function openFromTasks(id: number) {
  void router.push({ name: "video", params: { tab: "tasks", id } })
}

async function refresh() {
  try {
    me.value = await api.me()
    sessionNotice.value = ""
    if (
      (me.value.role !== "ADMIN" && tab.value === "admin") ||
      (me.value.role === "VIEWER" && (tab.value === "tasks" || creating.value))
    ) {
      void router.replace({ name: "tab", params: { tab: "library" } })
    }
  } catch {
    me.value = null
  } finally {
    loading.value = false
  }
}

async function logout() {
  try {
    await api.logout()
  } finally {
    me.value = null
    void router.replace({ name: "tab", params: { tab: "library" } })
  }
}

function onUnauthorized() {
  if (!me.value) return
  me.value = null
  if (creating.value) void router.replace({ name: "tab", params: { tab: "library" } })
  uploadState.cancel?.()
  sessionNotice.value = "登录已过期，请重新登录。"
  toast("登录已过期，请重新登录。", "error")
  void router.replace({ name: "tab", params: { tab: "library" } })
}

function onOnline() {
  online.value = true
}
function onOffline() {
  online.value = false
  toast("网络已断开，恢复后请重试当前操作。", "error")
}

function onUploadDone(result: { id: number; count: number; background?: boolean; existing?: boolean }) {
  if (result.existing && result.id) {
    void router.replace({ name: "video", params: { tab: activeTab.value, id: result.id } })
    return
  }
  if (result.background) {
    if (creating.value) void router.replace({ name: "tab", params: { tab: "library" } })
    if (result.count > 1) toast("已在后台提交 " + result.count + " 条归档任务，可在归档库或任务中心查看。", "ok")
    else toast("已在后台提交归档，可在归档库或任务中心查看。", "ok")
    libraryDirty = true
    if (activeTab.value === "library" && !isDetail.value) void reloadLibrary()
    return
  }
  if (result.count > 1) toast("已提交 " + result.count + " 条归档任务，正在等待媒体处理。", "ok")
  else toast("归档已创建，正在等待媒体处理。", "ok")
  libraryDirty = true
  if (result.id) void router.replace({ name: "video", params: { tab: activeTab.value, id: result.id } })
  else void router.replace({ name: "tab", params: { tab: "library" } })
}

function onVideoDeleted() {
  libraryDirty = true
}

function navItemClass(active: boolean): string {
  return [
    "flex w-full min-w-0 items-center justify-start gap-2.5 rounded-[9px] border px-[11px] py-[9px] text-left text-[13px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft max-[760px]:min-h-[30px] max-[760px]:w-auto max-[760px]:gap-1.5 max-[760px]:px-2 max-[760px]:py-1.5 max-[760px]:text-xs",
    sidebarCollapsed.value ? "min-[761px]:size-[38px] min-[761px]:justify-center min-[761px]:p-0" : "",
    active
      ? "border-brand/20 bg-brand-soft text-foreground shadow-[inset_2px_0_0_var(--accent)] [&_svg]:text-brand"
      : "border-transparent bg-transparent text-muted-foreground hover:bg-hover hover:text-foreground",
  ].join(" ")
}

onMounted(() => {
  window.addEventListener("upseek:unauthorized", onUnauthorized)
  window.addEventListener("online", onOnline)
  window.addEventListener("offline", onOffline)
  void refresh()
})
onUnmounted(() => {
  window.removeEventListener("upseek:unauthorized", onUnauthorized)
  window.removeEventListener("online", onOnline)
  window.removeEventListener("offline", onOffline)
})
</script>

<template>
  <Button
    v-if="!loading && !me"
    type="button"
    variant="outline"
    class="fixed top-[18px] right-[18px] z-[70] h-9 rounded-full bg-card bg-none px-3.5 text-xs text-muted-foreground shadow-[var(--shadow)] hover:bg-secondary hover:text-foreground"
    :aria-label="'切换主题，当前：' + themeLabel(themeMode)"
    :title="'切换主题，当前：' + themeLabel(themeMode)"
    @click="cycleTheme"
  >
    <Monitor v-if="themeMode === 'system'" :size="16" />
    <Sun v-else-if="themeMode === 'light'" :size="16" />
    <Moon v-else :size="16" />
    <span>{{ themeLabel(themeMode) }}</span>
  </Button>

  <div v-if="loading" class="flex h-full items-center justify-center gap-2.5 text-[13px] text-muted-foreground">
    <LoaderCircle class="animate-spin" :size="20" />加载中…
  </div>

  <Login v-else-if="!me" :notice="sessionNotice" @done="refresh" />

  <div
    v-else
    class="grid h-full overflow-hidden transition-[grid-template-columns] duration-200 max-[760px]:grid-cols-1 max-[760px]:grid-rows-[auto_minmax(0,1fr)] min-[761px]:grid-rows-[minmax(0,1fr)]"
    :class="sidebarCollapsed ? 'min-[761px]:grid-cols-[72px_minmax(0,1fr)]' : 'min-[761px]:grid-cols-[244px_minmax(0,1fr)]'"
  >
    <aside
      id="app-sidebar"
      class="flex h-full min-h-0 flex-col gap-2.5 overflow-x-clip overflow-y-auto border-r border-border bg-[image:var(--aside-bg)] px-3.5 pt-[22px] pb-[18px] whitespace-nowrap max-[760px]:z-40 max-[760px]:h-auto max-[760px]:flex-row max-[760px]:flex-wrap max-[760px]:items-center max-[760px]:gap-1.5 max-[760px]:border-r-0 max-[760px]:border-b max-[760px]:bg-[color:var(--aside-mobile-bg)] max-[760px]:bg-none max-[760px]:px-3 max-[760px]:py-2.5 max-[760px]:backdrop-blur-[18px]"
      :class="sidebarCollapsed ? 'min-[761px]:items-center min-[761px]:px-2 min-[761px]:pt-4 min-[761px]:pb-3.5' : ''"
    >
      <div
        class="flex items-center gap-2.5 pt-0.5 pb-[18px] max-[760px]:mr-0.5 max-[760px]:p-0"
        :class="sidebarCollapsed ? 'min-[761px]:flex-col min-[761px]:gap-2 min-[761px]:pb-3' : ''"
      >
        <span class="grid size-[38px] flex-none place-items-center rounded-[11px] bg-[image:linear-gradient(145deg,#8aa2ff,#5b7cfa_58%,#4a63dc)] text-white shadow-[0_8px_22px_rgba(74,102,235,.3),inset_0_1px_0_rgba(255,255,255,.24)] max-[760px]:size-[30px] max-[760px]:rounded-[9px]">
          <Archive :size="20" :stroke-width="1.8" />
        </span>
        <span
          class="grid min-w-0 gap-px"
          :class="sidebarCollapsed ? 'min-[761px]:hidden' : ''"
        >
          <strong class="text-[18px] font-bold tracking-[-0.02em] max-[760px]:text-[15px]">UpSeek</strong>
          <small class="text-[9px] tracking-[0.18em] text-muted-foreground max-[760px]:hidden">ARCHIVE STUDIO</small>
        </span>
        <Button
          type="button"
          variant="ghost"
          size="icon-sm"
          class="ml-auto flex-none max-[760px]:hidden"
          :class="sidebarCollapsed ? 'min-[761px]:ml-0' : ''"
          aria-controls="app-sidebar"
          :aria-expanded="!sidebarCollapsed"
          :aria-label="sidebarCollapsed ? '展开侧边栏' : '收起侧边栏'"
          :title="sidebarCollapsed ? '展开侧边栏' : '收起侧边栏'"
          @click="toggleSidebar"
        >
          <PanelLeftOpen v-if="sidebarCollapsed" :size="16" />
          <PanelLeftClose v-else :size="16" />
        </Button>
      </div>

      <nav
        aria-label="主导航"
        class="grid gap-[5px] max-[760px]:flex max-[760px]:flex-wrap max-[760px]:gap-0.5"
        :class="sidebarCollapsed ? 'min-[761px]:w-full min-[761px]:max-w-[56px] min-[761px]:justify-items-center' : ''"
      >
        <button
          type="button"
          :class="navItemClass(activeTab === 'library' && !isDetail && !creating)"
          :aria-current="activeTab === 'library' && !isDetail && !creating ? 'page' : undefined"
          :aria-label="sidebarCollapsed ? '归档库' : undefined"
          :title="sidebarCollapsed ? '归档库' : undefined"
          @click="openLibrary"
        >
          <LibraryBig :size="17" class="flex-none max-[760px]:size-[15px]" />
          <span :class="sidebarCollapsed ? 'min-[761px]:hidden' : ''">归档库</span>
        </button>
        <button
          v-if="canWrite"
          type="button"
          :class="navItemClass(activeTab === 'tasks' && !isDetail)"
          :aria-current="activeTab === 'tasks' && !isDetail ? 'page' : undefined"
          :aria-label="sidebarCollapsed ? '任务' : undefined"
          :title="sidebarCollapsed ? '任务' : undefined"
          @click="openTasks"
        >
          <ListTodo :size="17" class="flex-none max-[760px]:size-[15px]" />
          <span :class="sidebarCollapsed ? 'min-[761px]:hidden' : ''">任务</span>
        </button>
        <button
          v-if="isAdmin"
          type="button"
          :class="navItemClass(activeTab === 'admin' && !isDetail)"
          :aria-current="activeTab === 'admin' && !isDetail ? 'page' : undefined"
          :aria-label="sidebarCollapsed ? '管理' : undefined"
          :title="sidebarCollapsed ? '管理' : undefined"
          @click="openAdmin"
        >
          <Settings2 :size="17" class="flex-none max-[760px]:size-[15px]" />
          <span :class="sidebarCollapsed ? 'min-[761px]:hidden' : ''">管理</span>
        </button>
      </nav>

      <div class="flex-1 max-[760px]:hidden" />

      <Button
        v-if="canWrite"
        type="button"
        class="mt-1 w-full justify-center max-[760px]:mt-0 max-[760px]:h-8 max-[760px]:w-auto max-[760px]:px-2.5 max-[760px]:text-xs"
        :class="sidebarCollapsed ? 'min-[761px]:size-[38px] min-[761px]:p-0' : ''"
        :aria-label="sidebarCollapsed ? '新建归档' : undefined"
        :title="sidebarCollapsed ? '新建归档' : undefined"
        :aria-current="creating ? 'page' : undefined"
        @click="openCreate"
      >
        <Plus :size="16" />
        <span :class="sidebarCollapsed ? 'min-[761px]:hidden' : ''">新建归档</span>
      </Button>

      <div
        class="mt-1.5 flex flex-wrap items-center gap-2 border-t border-border pt-3 max-[760px]:mt-0 max-[760px]:ml-auto max-[760px]:flex-nowrap max-[760px]:gap-1.5 max-[760px]:border-t-0 max-[760px]:p-0"
        :class="sidebarCollapsed ? 'min-[761px]:w-full min-[761px]:flex-col min-[761px]:items-center min-[761px]:gap-2' : ''"
      >
        <button
          type="button"
          class="group flex min-w-0 flex-[1_1_100%] items-center gap-2 rounded-[8px] text-left outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft max-[760px]:flex-none"
          :class="sidebarCollapsed ? 'min-[761px]:w-full min-[761px]:flex-none min-[761px]:justify-center' : ''"
          aria-label="我的账号"
          :title="sidebarCollapsed ? '我的账号' : undefined"
          @click="openAccount"
        >
          <span
            class="grid size-[30px] flex-none place-items-center rounded-full border bg-[image:linear-gradient(145deg,rgba(124,150,255,.28),rgba(124,150,255,.08))] text-xs font-semibold text-[color:var(--avatar-text)] transition-shadow max-[760px]:size-[27px]"
            :class="activeTab === 'account' && !isDetail ? 'border-brand/55 ring-[3px] ring-brand-soft' : 'border-brand/25'"
          >
            {{ me.username.slice(0, 1).toUpperCase() }}
          </span>
          <span
            class="grid min-w-0 flex-1 gap-px max-[760px]:hidden"
            :class="sidebarCollapsed ? 'min-[761px]:hidden' : ''"
          >
            <strong
              class="truncate text-xs font-semibold transition-colors group-hover:text-brand"
              :class="activeTab === 'account' && !isDetail ? 'text-brand' : 'text-foreground'"
            >
              {{ me.username }}
            </strong>
            <small class="text-[9px] tracking-[0.12em] text-muted-foreground">{{ me.role }}</small>
          </span>
        </button>

        <div
          class="flex w-full items-center gap-1.5 max-[760px]:ml-auto max-[760px]:w-auto"
          :class="sidebarCollapsed ? 'min-[761px]:flex-col min-[761px]:items-center min-[761px]:gap-1' : ''"
        >
          <Button
            type="button"
            variant="outline"
            size="sm"
            class="min-w-0 flex-1 justify-start gap-1.5 bg-card bg-none px-2.5 text-[11px] text-muted-foreground hover:bg-secondary hover:text-foreground max-[760px]:flex-none"
            :class="sidebarCollapsed ? 'min-[761px]:size-[30px] min-[761px]:flex-none min-[761px]:justify-center min-[761px]:p-0' : ''"
            :aria-label="'切换主题，当前：' + themeLabel(themeMode)"
            :title="'切换主题，当前：' + themeLabel(themeMode)"
            @click="cycleTheme"
          >
            <Monitor v-if="themeMode === 'system'" :size="15" />
            <Sun v-else-if="themeMode === 'light'" :size="15" />
            <Moon v-else :size="15" />
            <span :class="sidebarCollapsed ? 'min-[761px]:hidden' : ''">{{ themeLabel(themeMode) }}</span>
          </Button>
          <Button
            type="button"
            variant="outline"
            size="icon-sm"
            class="size-8 bg-card bg-none text-muted-foreground hover:bg-secondary hover:text-foreground"
            aria-label="退出登录"
            title="退出登录"
            @click="logout"
          >
            <LogOut :size="15" />
          </Button>
        </div>
      </div>
    </aside>

    <div
      ref="mainScrollEl"
      class="h-full min-h-0 min-w-0 overflow-x-hidden overflow-y-scroll"
      @scroll.passive="onMainScroll"
    >
      <main class="mx-auto box-border w-full max-w-[1440px] px-10 pt-[34px] pb-[100px] max-[760px]:px-3.5 max-[760px]:pt-[18px] max-[760px]:pb-20">
        <!-- Keep Library mounted outside the detail v-if branch so opening a
             video/creator and navigating back preserves active mode, filters,
             results, and DOM height for synchronous pre-paint scroll restore. -->
        <Library
          ref="libraryRef"
          v-show="libraryVisible"
          @open="openVideo"
          @open-creator="openCreator"
        />
        <CreatorDetail v-if="creatorId" :id="creatorId" @back="backFromCreator" @open="openVideo" />
        <VideoDetail v-else-if="videoId" :id="videoId" :role="me.role" @back="backFromVideo" @deleted="onVideoDeleted" @open-creator="openCreator" />
        <template v-else-if="!creating">
          <Account v-if="activeTab === 'account'" :me="me" />
          <Tasks v-else-if="activeTab === 'tasks' && canWrite" @open="openFromTasks" />
          <Admin v-else-if="activeTab === 'admin' && isAdmin" :me="me" />
        </template>
        <!-- Always mounted: an in-flight upload keeps running while the user is
             elsewhere; the component renders nothing unless the route is /new. -->
        <Upload v-if="canWrite" :active="creating" @close="closeCreate" @done="onUploadDone" />
      </main>
    </div>
  </div>

  <!-- Global hosts and fixed overlays stay outside the 2-cell app-shell grid so
       their root nodes (e.g. vue-sonner's <section>) never create implicit grid rows. -->
  <ToastHost />
  <DialogHost />

  <div
    v-if="me && !online"
    role="status"
    class="fixed top-0 right-0 left-0 z-[60] flex items-center justify-center gap-2 bg-warn/95 px-3 py-1.5 text-xs font-semibold text-[#221708]"
  >
    <WifiOff :size="14" />网络已断开，部分操作会失败。
  </div>

  <div
    v-if="me && uploadBanner"
    role="status"
    class="fixed right-5 bottom-5 z-[55] grid w-[min(390px,calc(100%-40px))] gap-2.5 rounded-[13px] border border-border-strong bg-[image:var(--banner-bg)] p-3.5 shadow-[var(--shadow)] backdrop-blur-[16px] max-[760px]:right-3 max-[760px]:bottom-3 max-[760px]:w-[min(360px,calc(100%-24px))]"
  >
    <div class="flex items-baseline justify-between gap-2.5">
      <strong class="inline-flex min-w-0 items-center gap-1.5 truncate text-[13px] font-semibold">
        <CloudUpload :size="14" class="flex-none text-brand" />正在上传：{{ uploadState.title }}
      </strong>
      <span class="text-xs whitespace-nowrap text-muted-foreground">{{ uploadState.phase }} · {{ uploadState.progress }}%</span>
    </div>
    <div class="h-1 overflow-hidden rounded-full bg-[color:var(--bar-bg)]">
      <span
        class="block h-full bg-[image:linear-gradient(90deg,var(--accent-2),#9eb0ff)] transition-[width] duration-200"
        :style="{ width: uploadState.progress + '%' }"
      />
    </div>
    <div class="flex justify-end gap-2">
      <Button type="button" variant="outline" size="sm" @click="openCreate">查看进度</Button>
      <Button
        v-if="uploadState.cancel"
        type="button"
        variant="danger-outline"
        size="sm"
        @click="uploadState.cancel?.()"
      >
        取消上传
      </Button>
    </div>
  </div>
</template>
