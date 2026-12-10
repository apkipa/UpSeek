<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from "vue"
import { useRoute, useRouter } from "vue-router"
import { useMediaQuery } from "@vueuse/core"
import type { Tab } from "./routes"
import Login from "./views/Login.vue"
import Library from "./views/Library.vue"
import CreatorDetail from "./views/CreatorDetail.vue"
import Tasks from "./views/Tasks.vue"
import VideoDetail from "./views/VideoDetail.vue"
import Admin from "./views/Admin.vue"
import Account from "./views/Account.vue"
import Upload from "./views/Upload.vue"
import SidebarUploadCard from "./components/SidebarUploadCard.vue"
import ToastHost from "./components/ToastHost.vue"
import DialogHost from "./components/DialogHost.vue"
import { Button } from "./components/ui/button"
import { api, type Me } from "./api"
import { toast } from "./toast"
import { cancelAllUploads, onUploadCompleted } from "./uploadQueue"
import { clearSpriteManifestCache } from "./spritePreview"
import { themeMode, cycleTheme, themeLabel } from "./theme"
import {
  Archive, LibraryBig, ListTodo, Settings2, Plus, LogOut,
  WifiOff, LoaderCircle, Monitor, Sun, Moon, PanelLeftClose, PanelLeftOpen,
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
const isMobile = useMediaQuery("(max-width: 760px)")
const desktopCollapsed = computed(() => sidebarCollapsed.value && !isMobile.value)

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
  if (creatorId.value) {
    void router.push({ name: "new", query: { creatorId: String(creatorId.value) } })
    return
  }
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
  cancelAllUploads()
  clearSpriteManifestCache()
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
  cancelAllUploads()
  clearSpriteManifestCache()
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

function onUploadDone(result: { id: number; count: number; existing?: boolean; stay?: boolean; queuedFile?: boolean; partial?: boolean }) {
  if (result.partial) {
    libraryDirty = true
    if (libraryVisible.value) void reloadLibrary()
    return
  }
  if (result.existing && result.id) {
    void router.replace({ name: "video", params: { tab: activeTab.value, id: result.id } })
    return
  }
  if (result.queuedFile) {
    if (!result.stay) closeCreate()
    return
  }
  libraryDirty = true
  if (libraryVisible.value) void reloadLibrary()
  const msg = result.count > 1
    ? "已提交 " + result.count + " 条归档任务，后台正在拉取与处理。"
    : "归档已提交，后台正在拉取与处理。"
  toast(msg, "ok", {
    label: "查看任务",
    onClick: () => void navigate("tasks"),
  })
  if (!result.stay) {
    closeCreate()
  }
}

let offUploadCompleted: (() => void) | null = null

function onVideoDeleted() {
  libraryDirty = true
}

function navItemClass(active: boolean): string {
  return [
    "flex h-[38px] w-full min-w-0 items-center justify-start gap-0 overflow-hidden rounded-[9px] border p-0 text-left text-[13px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft max-[760px]:h-auto max-[760px]:min-h-[30px] max-[760px]:w-auto max-[760px]:gap-1.5 max-[760px]:px-2 max-[760px]:py-1.5 max-[760px]:text-xs",
    active
      ? "border-brand/20 bg-brand-soft text-foreground shadow-[inset_2px_0_0_var(--accent)] [&_svg]:text-brand"
      : "border-transparent bg-transparent text-muted-foreground hover:bg-hover hover:text-foreground",
  ].join(" ")
}

onMounted(() => {
  window.addEventListener("upseek:unauthorized", onUnauthorized)
  window.addEventListener("online", onOnline)
  window.addEventListener("offline", onOffline)
  offUploadCompleted = onUploadCompleted((ev) => {
    if (ev.existing && ev.id) {
      openVideo(ev.id)
      return
    }
    libraryDirty = true
    if (libraryVisible.value) void reloadLibrary()
    toast("已上传《" + ev.title + "》，正在等待媒体处理。", "ok", {
      label: "查看详情",
      onClick: () => openVideo(ev.id),
    })
  })
  void refresh()
})
onUnmounted(() => {
  window.removeEventListener("upseek:unauthorized", onUnauthorized)
  window.removeEventListener("online", onOnline)
  window.removeEventListener("offline", onOffline)
  offUploadCompleted?.()
  offUploadCompleted = null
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
    class="grid h-full overflow-hidden transition-[grid-template-columns] duration-200 ease-[cubic-bezier(0.22,1,0.36,1)] max-[760px]:grid-cols-1 max-[760px]:grid-rows-[auto_minmax(0,1fr)] min-[761px]:grid-rows-[minmax(0,1fr)]"
    :class="sidebarCollapsed ? 'min-[761px]:grid-cols-[73px_minmax(0,1fr)]' : 'min-[761px]:grid-cols-[244px_minmax(0,1fr)]'"
  >
    <aside
      id="app-sidebar"
      class="flex h-full min-h-0 flex-col gap-2.5 overflow-x-clip overflow-y-auto border-r border-border bg-[image:var(--aside-bg)] px-[17px] pt-[20px] pb-[18px] whitespace-nowrap max-[760px]:z-40 max-[760px]:h-auto max-[760px]:flex-row max-[760px]:flex-wrap max-[760px]:items-center max-[760px]:gap-1.5 max-[760px]:border-r-0 max-[760px]:border-b max-[760px]:bg-[color:var(--aside-mobile-bg)] max-[760px]:bg-none max-[760px]:px-3 max-[760px]:py-2.5 max-[760px]:backdrop-blur-[18px]"
    >
      <div class="pb-3 max-[760px]:mr-0.5 max-[760px]:p-0">
        <div class="flex items-center max-[760px]:gap-2.5">
          <span class="grid size-[38px] flex-none place-items-center rounded-[11px] bg-[image:linear-gradient(145deg,#8aa2ff,#5b7cfa_58%,#4a63dc)] text-white shadow-[0_8px_22px_rgba(74,102,235,.3),inset_0_1px_0_rgba(255,255,255,.24)] max-[760px]:size-[30px] max-[760px]:rounded-[9px]">
            <Archive :size="20" :stroke-width="1.8" />
          </span>
          <div
            class="flex min-w-0 flex-1 items-center overflow-hidden transition-[margin,opacity] duration-150 max-[760px]:ml-0 max-[760px]:overflow-visible"
            :class="sidebarCollapsed ? 'min-[761px]:pointer-events-none min-[761px]:ml-0 min-[761px]:opacity-0' : 'min-[761px]:ml-2.5 opacity-100'"
          >
            <span class="grid min-w-0 gap-px">
              <strong class="text-[18px] font-bold tracking-[-0.02em] max-[760px]:text-[15px]">UpSeek</strong>
              <small class="text-[9px] tracking-[0.18em] text-muted-foreground max-[760px]:hidden">ARCHIVE STUDIO</small>
            </span>
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              class="ml-auto flex-none max-[760px]:hidden"
              :tabindex="desktopCollapsed ? -1 : 0"
              :aria-hidden="desktopCollapsed || undefined"
              aria-controls="app-sidebar"
              :aria-expanded="!sidebarCollapsed"
              aria-label="收起侧边栏"
              title="收起侧边栏"
              @click="toggleSidebar"
            >
              <PanelLeftClose :size="16" />
            </Button>
          </div>
        </div>

        <div
          class="grid transition-[grid-template-rows,opacity,margin] duration-200 ease-[cubic-bezier(0.22,1,0.36,1)] max-[760px]:hidden"
          :class="sidebarCollapsed ? 'mt-2 grid-rows-[1fr] opacity-100' : 'pointer-events-none mt-0 grid-rows-[0fr] opacity-0'"
        >
          <div class="min-h-0 overflow-hidden">
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              class="flex h-[34px] w-full items-center justify-start overflow-hidden rounded-[9px] p-0 text-muted-foreground hover:bg-hover hover:text-foreground"
              :tabindex="desktopCollapsed ? 0 : -1"
              :aria-hidden="!desktopCollapsed || undefined"
              aria-controls="app-sidebar"
              :aria-expanded="!sidebarCollapsed"
              aria-label="展开侧边栏"
              title="展开侧边栏"
              @click="toggleSidebar"
            >
              <span class="grid w-[36px] flex-none place-items-center">
                <PanelLeftOpen :size="16" />
              </span>
            </Button>
          </div>
        </div>
      </div>

      <nav
        aria-label="主导航"
        class="grid gap-[5px] max-[760px]:flex max-[760px]:flex-wrap max-[760px]:gap-0.5"
      >
        <button
          type="button"
          :class="navItemClass(activeTab === 'library' && !isDetail && !creating)"
          :aria-current="activeTab === 'library' && !isDetail && !creating ? 'page' : undefined"
          :aria-label="sidebarCollapsed ? '归档库' : undefined"
          :title="sidebarCollapsed ? '归档库' : undefined"
          @click="openLibrary"
        >
          <span class="grid size-[36px] flex-none place-items-center max-[760px]:size-auto">
            <LibraryBig :size="17" class="flex-none max-[760px]:size-[15px]" />
          </span>
          <span
            class="truncate pr-3 transition-opacity duration-150 max-[760px]:pr-0"
            :class="sidebarCollapsed ? 'min-[761px]:pointer-events-none min-[761px]:opacity-0' : 'opacity-100'"
          >
            归档库
          </span>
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
          <span class="grid size-[36px] flex-none place-items-center max-[760px]:size-auto">
            <ListTodo :size="17" class="flex-none max-[760px]:size-[15px]" />
          </span>
          <span
            class="truncate pr-3 transition-opacity duration-150 max-[760px]:pr-0"
            :class="sidebarCollapsed ? 'min-[761px]:pointer-events-none min-[761px]:opacity-0' : 'opacity-100'"
          >
            任务
          </span>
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
          <span class="grid size-[36px] flex-none place-items-center max-[760px]:size-auto">
            <Settings2 :size="17" class="flex-none max-[760px]:size-[15px]" />
          </span>
          <span
            class="truncate pr-3 transition-opacity duration-150 max-[760px]:pr-0"
            :class="sidebarCollapsed ? 'min-[761px]:pointer-events-none min-[761px]:opacity-0' : 'opacity-100'"
          >
            管理
          </span>
        </button>
      </nav>

      <div class="flex-1 max-[760px]:hidden" />

      <SidebarUploadCard v-if="canWrite" :collapsed="sidebarCollapsed" @open-video="openVideo" />

      <Button
        v-if="canWrite"
        type="button"
        class="mt-1 h-[38px] w-full justify-center gap-0 overflow-hidden px-0 max-[760px]:mt-0 max-[760px]:h-8 max-[760px]:w-auto max-[760px]:gap-1.5 max-[760px]:px-2.5 max-[760px]:text-xs"
        :aria-label="sidebarCollapsed ? '新建归档' : undefined"
        :title="sidebarCollapsed ? '新建归档' : undefined"
        :aria-current="creating ? 'page' : undefined"
        @click="openCreate"
      >
        <span class="grid size-4 flex-none place-items-center">
          <Plus :size="16" />
        </span>
        <span
          class="overflow-hidden transition-[max-width,opacity,margin] duration-200 ease-[cubic-bezier(0.22,1,0.36,1)] max-[760px]:ml-0 max-[760px]:max-w-none max-[760px]:opacity-100"
          :class="sidebarCollapsed ? 'min-[761px]:ml-0 min-[761px]:max-w-0 min-[761px]:opacity-0' : 'min-[761px]:ml-1.5 min-[761px]:max-w-[80px] min-[761px]:opacity-100'"
        >
          新建归档
        </span>
      </Button>

      <div class="mt-1.5 flex w-full flex-col gap-1.5 border-t border-border pt-3 max-[760px]:mt-0 max-[760px]:ml-auto max-[760px]:w-auto max-[760px]:flex-row max-[760px]:flex-nowrap max-[760px]:items-center max-[760px]:gap-1.5 max-[760px]:border-t-0 max-[760px]:p-0">
        <button
          type="button"
          class="group flex h-[38px] w-full min-w-0 items-center justify-start gap-0 overflow-hidden rounded-[9px] p-0 text-left outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft max-[760px]:h-auto max-[760px]:w-auto max-[760px]:flex-none max-[760px]:gap-2"
          aria-label="我的账号"
          :title="sidebarCollapsed ? '我的账号' : undefined"
          @click="openAccount"
        >
          <span class="grid size-[38px] flex-none place-items-center max-[760px]:size-auto">
            <span
              class="grid size-[30px] flex-none place-items-center rounded-full border bg-[image:linear-gradient(145deg,rgba(124,150,255,.28),rgba(124,150,255,.08))] text-xs font-semibold text-[color:var(--avatar-text)] transition-shadow max-[760px]:size-[27px]"
              :class="activeTab === 'account' && !isDetail ? 'border-brand/55 ring-[3px] ring-brand-soft' : 'border-brand/25'"
            >
              {{ me.username.slice(0, 1).toUpperCase() }}
            </span>
          </span>
          <span
            class="grid min-w-0 flex-1 gap-px pl-1.5 transition-opacity duration-150 max-[760px]:hidden"
            :class="sidebarCollapsed ? 'min-[761px]:pointer-events-none min-[761px]:opacity-0' : 'opacity-100'"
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

        <div class="w-full max-[760px]:ml-auto max-[760px]:w-auto">
          <div class="flex w-full items-center max-[760px]:w-auto max-[760px]:gap-1.5">
            <Button
              type="button"
              variant="outline"
              size="sm"
              class="h-[34px] min-w-0 flex-1 justify-start gap-0 overflow-hidden bg-card bg-none px-0 text-[11px] text-muted-foreground hover:bg-secondary hover:text-foreground max-[760px]:h-8 max-[760px]:flex-none max-[760px]:gap-1.5 max-[760px]:px-2.5"
              :aria-label="'切换主题，当前：' + themeLabel(themeMode)"
              :title="'切换主题，当前：' + themeLabel(themeMode)"
              @click="cycleTheme"
            >
              <span class="grid w-[36px] flex-none place-items-center max-[760px]:w-auto">
                <Monitor v-if="themeMode === 'system'" :size="15" />
                <Sun v-else-if="themeMode === 'light'" :size="15" />
                <Moon v-else :size="15" />
              </span>
              <span
                class="truncate pr-2.5 transition-opacity duration-150 max-[760px]:pr-0"
                :class="sidebarCollapsed ? 'min-[761px]:pointer-events-none min-[761px]:opacity-0' : 'opacity-100'"
              >
                {{ themeLabel(themeMode) }}
              </span>
            </Button>

            <div
              class="overflow-hidden transition-[width,margin,opacity] duration-200 ease-[cubic-bezier(0.22,1,0.36,1)] max-[760px]:ml-0 max-[760px]:w-8 max-[760px]:opacity-100"
              :class="sidebarCollapsed ? 'min-[761px]:pointer-events-none min-[761px]:ml-0 min-[761px]:w-0 min-[761px]:opacity-0' : 'min-[761px]:ml-1.5 min-[761px]:w-[34px] min-[761px]:opacity-100'"
            >
              <Button
                type="button"
                variant="outline"
                size="icon-sm"
                class="size-[34px] bg-card bg-none text-muted-foreground hover:bg-secondary hover:text-foreground max-[760px]:size-8"
                :tabindex="desktopCollapsed ? -1 : 0"
                :aria-hidden="desktopCollapsed || undefined"
                aria-label="退出登录"
                title="退出登录"
                @click="logout"
              >
                <LogOut :size="15" />
              </Button>
            </div>
          </div>

          <div
            class="grid transition-[grid-template-rows,opacity,margin] duration-200 ease-[cubic-bezier(0.22,1,0.36,1)] max-[760px]:hidden"
            :class="sidebarCollapsed ? 'mt-1.5 grid-rows-[1fr] opacity-100' : 'pointer-events-none mt-0 grid-rows-[0fr] opacity-0'"
          >
            <div class="min-h-0 overflow-hidden">
              <Button
                type="button"
                variant="outline"
                size="icon-sm"
                class="flex h-[34px] w-full items-center justify-start overflow-hidden bg-card bg-none p-0 text-muted-foreground hover:bg-secondary hover:text-foreground"
                :tabindex="desktopCollapsed ? 0 : -1"
                :aria-hidden="!desktopCollapsed || undefined"
                aria-label="退出登录"
                title="退出登录"
                @click="logout"
              >
                <span class="grid w-[36px] flex-none place-items-center">
                  <LogOut :size="15" />
                </span>
              </Button>
            </div>
          </div>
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
</template>
