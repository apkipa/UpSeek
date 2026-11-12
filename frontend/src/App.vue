<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import type { Tab } from './routes'
import Login from './views/Login.vue'
import Library from './views/Library.vue'
import CreatorDetail from './views/CreatorDetail.vue'
import Search from './views/Search.vue'
import Tasks from './views/Tasks.vue'
import VideoDetail from './views/VideoDetail.vue'
import Admin from './views/Admin.vue'
import Account from './views/Account.vue'
import Upload from './views/Upload.vue'
import ToastHost from './components/ToastHost.vue'
import DialogHost from './components/DialogHost.vue'
import { api, type Me } from './api'
import { toast } from './toast'
import { uploadState } from './uploadState'
import { themeMode, cycleTheme, themeLabel } from './theme'
import { Archive, LibraryBig, Search as SearchIcon, ListTodo, Settings2, Plus, LogOut, CloudUpload, WifiOff, LoaderCircle, Monitor, Sun, Moon, PanelLeftClose, PanelLeftOpen } from '@lucide/vue'

const me = ref<Me | null>(null)
const loading = ref(true)
const route = useRoute()
const router = useRouter()
// URL state lives in the router; the shell reads it instead of keeping copies.
const tab = computed<Tab>(() => (route.params.tab as Tab | undefined) ?? 'library')
const videoId = computed<number | null>(() => (route.name === 'video' ? Number(route.params.id) : null))
const creatorId = computed<number | null>(() => (route.name === 'creator' ? Number(route.params.id) : null))
const isAdmin = computed(() => me.value?.role === 'ADMIN')
const canWrite = computed(() => Boolean(me.value && me.value.role !== 'VIEWER'))
const SIDEBAR_KEY = 'upseek.sidebar.collapsed'

function readSidebarCollapsed(): boolean {
  try {
    return localStorage.getItem(SIDEBAR_KEY) === '1'
  } catch {
    // Private-mode storage can throw; the in-memory toggle still works.
    return false
  }
}

const sidebarCollapsed = ref(readSidebarCollapsed())
function toggleSidebar() {
  sidebarCollapsed.value = !sidebarCollapsed.value
  try {
    localStorage.setItem(SIDEBAR_KEY, sidebarCollapsed.value ? '1' : '0')
  } catch {
    // Persistence is best-effort; keep the current session usable.
  }
}

// The ingest form is a route, not a modal: the component stays mounted with
// v-show so an in-flight upload survives navigation, and the route decides
// visibility.
const creating = computed(() => route.name === 'new')
const online = ref(typeof navigator === 'undefined' ? true : navigator.onLine)
const sessionNotice = ref('')
const uploadBanner = computed(() => uploadState.busy && !creating.value)
const listScroll = ref(0)
const libraryRef = ref<{ reload: () => Promise<void> } | null>(null)
// Library stays mounted behind v-show, so mutations elsewhere need to mark it
// stale and reload lazily instead of hitting the list on every tab switch.
let libraryDirty = false

async function reloadLibrary() {
  libraryDirty = false
  await libraryRef.value?.reload()
}

const activeTab = computed<Tab>(() => (tab.value === 'admin' && !isAdmin.value ? 'library' : tab.value))

// The library stays mounted behind v-show, so the scroll handoff after leaving
// a detail view belongs to the route change: one scrollTo would clamp to the
// short list DOM that is still being swapped back in.
let wasDetail = false
// A tab click starts at the top; only returning from a detail view keeps the
// saved offset, and the two are indistinguishable once the route has changed.
let suppressListRestore = false
// The ingest page is a peer of the detail views for scroll purposes: leaving it
// returns to the list offset captured when it was opened.
let wasCreate = false

function applyRoute() {
  const cameFromCreate = wasCreate
  wasCreate = false
  if (creating.value) {
    wasDetail = false
    wasCreate = true
    nextTick(() => window.scrollTo({ top: 0 }))
    return
  }
  const detail = videoId.value !== null || creatorId.value !== null
  // Opening a video from the form must not overwrite the offset saved when the
  // form was opened; the list never scrolled in between.
  if (detail && !wasDetail && !cameFromCreate) listScroll.value = window.scrollY
  const cameFromDetail = wasDetail
  wasDetail = detail
  if (detail) {
    suppressListRestore = false
    nextTick(() => window.scrollTo({ top: 0 }))
    return
  }
  if ((cameFromDetail || cameFromCreate) && !suppressListRestore) nextTick(restoreListScroll)
  suppressListRestore = false
  if (tab.value === 'library' && libraryDirty) nextTick(() => void reloadLibrary())
}

watch(() => route.fullPath, applyRoute, { immediate: true })

// The list is briefly short while v-show flips back from the detail view, so a
// single scrollTo would clamp to the current document height and be lost.
function restoreListScroll() {
  let tries = 0
  const apply = () => {
    window.scrollTo({ top: listScroll.value })
    if (Math.abs(window.scrollY - listScroll.value) > 2 && tries++ < 12) requestAnimationFrame(apply)
  }
  requestAnimationFrame(apply)
}

async function navigate(next: Tab) {
  sessionNotice.value = ''
  suppressListRestore = true
  const failure = await router.push({ name: 'tab', params: { tab: next } })
  if (failure) {
    suppressListRestore = false
    return
  }
  if (next === 'library' && libraryDirty) void reloadLibrary()
  nextTick(() => window.scrollTo({ top: 0, behavior: 'smooth' }))
}

function openLibrary() {
  navigate('library')
}
function openSearch() {
  navigate('search')
}
function openTasks() {
  navigate('tasks')
}
function openAdmin() {
  navigate('admin')
}
function openAccount() {
  navigate('account')
}

function openCreate() {
  if (creating.value) return
  // Keep the list offset like a detail view does, so leaving the form returns
  // to the same place in the library instead of its top.
  if (videoId.value === null && creatorId.value === null) listScroll.value = window.scrollY
  void router.push({ name: 'new' })
}

// Return to wherever the form was opened from; a cold load on /new has no
// previous entry, so fall back to the library.
function closeCreate() {
  if (window.history.state?.back) router.back()
  else void router.push({ name: 'tab', params: { tab: 'library' } })
}

function openVideo(id: number) {
  if (videoId.value === null && creatorId.value === null) listScroll.value = window.scrollY
  void router.push({ name: 'video', params: { tab: activeTab.value, id } })
}

function openCreator(id: number) {
  if (videoId.value === null && creatorId.value === null) listScroll.value = window.scrollY
  void router.push({ name: 'creator', params: { tab: 'library', id } })
}

function backFromVideo() {
  if (activeTab.value === 'library' && libraryDirty) void reloadLibrary()
  void router.replace({ name: 'tab', params: { tab: activeTab.value } })
}

function backFromCreator() {
  void router.replace({ name: 'tab', params: { tab: activeTab.value } })
}

function openFromTasks(id: number) {
  void router.push({ name: 'video', params: { tab: 'tasks', id } })
}

async function refresh() {
  try {
    me.value = await api.me()
    sessionNotice.value = ''
    if (me.value.role !== 'ADMIN' && tab.value === 'admin') {
      void router.replace({ name: 'tab', params: { tab: 'library' } })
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
    void router.replace({ name: 'tab', params: { tab: 'library' } })
  }
}

function onUnauthorized() {
  if (!me.value) return
  me.value = null
  if (creating.value) void router.replace({ name: 'tab', params: { tab: 'library' } })
  uploadState.cancel?.()
  sessionNotice.value = '登录已过期，请重新登录。'
  toast('登录已过期，请重新登录。', 'error')
  void router.replace({ name: 'tab', params: { tab: 'library' } })
}

function onOnline() {
  online.value = true
}
function onOffline() {
  online.value = false
  toast('网络已断开，恢复后请重试当前操作。', 'error')
}

function onUploadDone(result: { id: number; count: number; background?: boolean }) {
  if (result.background) {
    // The page was left while the transfer continued; refresh the visible
    // library but never yank the user into a detail page.
    if (creating.value) void router.replace({ name: 'tab', params: { tab: 'library' } })
    if (result.count > 1) toast('已在后台提交 ' + result.count + ' 条归档任务，可在归档库或任务中心查看。', 'ok')
    else toast('已在后台提交归档，可在归档库或任务中心查看。', 'ok')
    libraryDirty = true
    if (activeTab.value === 'library' && videoId.value === null) void reloadLibrary()
    return
  }
  if (result.count > 1) toast('已提交 ' + result.count + ' 条归档任务，正在等待媒体处理。', 'ok')
  else toast('归档已创建，正在等待媒体处理。', 'ok')
  libraryDirty = true
  if (result.id) openVideo(result.id)
  else void router.replace({ name: 'tab', params: { tab: 'library' } })
}

function onVideoDeleted() {
  libraryDirty = true
}

onMounted(() => {
  // Keep the browser's own scroll restoration out of the way: it would race the
  // position applyRoute sets after a detail view closes.
  if ('scrollRestoration' in history) history.scrollRestoration = 'manual'
  window.addEventListener('upseek:unauthorized', onUnauthorized)
  window.addEventListener('online', onOnline)
  window.addEventListener('offline', onOffline)
  void refresh()
})
onUnmounted(() => {
  window.removeEventListener('upseek:unauthorized', onUnauthorized)
  window.removeEventListener('online', onOnline)
  window.removeEventListener('offline', onOffline)
})
</script>

<template>
  <button
    v-if="!loading && !me"
    class="theme-fab"
    type="button"
    :aria-label="'切换主题，当前：' + themeLabel(themeMode)"
    :title="'切换主题，当前：' + themeLabel(themeMode)"
    @click="cycleTheme"
  >
    <Monitor v-if="themeMode === 'system'" :size="16" />
    <Sun v-else-if="themeMode === 'light'" :size="16" />
    <Moon v-else :size="16" />
    <span>{{ themeLabel(themeMode) }}</span>
  </button>
  <div v-if="loading" class="boot muted"><LoaderCircle class="spin" :size="20" />加载中…</div>
  <Login v-else-if="!me" :notice="sessionNotice" @done="refresh" />
  <div v-else class="shell" :class="{ 'is-collapsed': sidebarCollapsed }">
    <aside id="app-sidebar">
      <div class="brand">
        <span class="brand-mark"><Archive :size="20" :stroke-width="1.8" /></span>
        <span class="brand-copy">
          <strong>UpSeek</strong>
          <small>ARCHIVE STUDIO</small>
        </span>
        <button
          class="collapse-btn"
          type="button"
          aria-controls="app-sidebar"
          :aria-expanded="!sidebarCollapsed"
          :aria-label="sidebarCollapsed ? '展开侧边栏' : '收起侧边栏'"
          :title="sidebarCollapsed ? '展开侧边栏' : '收起侧边栏'"
          @click="toggleSidebar"
        >
          <PanelLeftOpen v-if="sidebarCollapsed" :size="16" />
          <PanelLeftClose v-else :size="16" />
        </button>
      </div>
      <nav aria-label="主导航">
        <button
          type="button"
          :class="{ active: activeTab === 'library' && !videoId && !creating }"
          :aria-current="activeTab === 'library' && !videoId && !creating ? 'page' : undefined"
          :aria-label="sidebarCollapsed ? '归档库' : undefined"
          :title="sidebarCollapsed ? '归档库' : undefined"
          @click="openLibrary"
        >
          <LibraryBig :size="17" /><span>归档库</span>
        </button>
        <button
          type="button"
          :class="{ active: activeTab === 'search' }"
          :aria-current="activeTab === 'search' ? 'page' : undefined"
          :aria-label="sidebarCollapsed ? '多模态检索' : undefined"
          :title="sidebarCollapsed ? '多模态检索' : undefined"
          @click="openSearch"
        >
          <SearchIcon :size="17" /><span>多模态检索</span>
        </button>
        <button
          type="button"
          :class="{ active: activeTab === 'tasks' }"
          :aria-current="activeTab === 'tasks' ? 'page' : undefined"
          :aria-label="sidebarCollapsed ? '任务' : undefined"
          :title="sidebarCollapsed ? '任务' : undefined"
          @click="openTasks"
        >
          <ListTodo :size="17" /><span>任务</span>
        </button>
        <button
          v-if="isAdmin"
          type="button"
          :class="{ active: activeTab === 'admin' && !videoId }"
          :aria-current="activeTab === 'admin' ? 'page' : undefined"
          :aria-label="sidebarCollapsed ? '管理' : undefined"
          :title="sidebarCollapsed ? '管理' : undefined"
          @click="openAdmin"
        >
          <Settings2 :size="17" /><span>管理</span>
        </button>
      </nav>
      <div class="spacer"></div>
      <button
        v-if="canWrite"
        class="primary upload"
        type="button"
        :aria-label="sidebarCollapsed ? '新建归档' : undefined"
        :title="sidebarCollapsed ? '新建归档' : undefined"
        :aria-current="creating ? 'page' : undefined"
        @click="openCreate"
      >
        <Plus :size="16" /><span>新建归档</span>
      </button>
      <div class="account">
        <button
          class="account-link"
          :class="{ active: activeTab === 'account' && !videoId }"
          type="button"
          aria-label="我的账号"
          :title="sidebarCollapsed ? '我的账号' : undefined"
          @click="openAccount"
        >
          <span class="avatar">{{ me.username.slice(0, 1).toUpperCase() }}</span>
          <span class="account-copy">
            <strong>{{ me.username }}</strong>
            <small>{{ me.role }}</small>
          </span>
        </button>
        <div class="account-actions">
          <button
            class="theme-btn"
            type="button"
            :aria-label="'切换主题，当前：' + themeLabel(themeMode)"
            :title="'切换主题，当前：' + themeLabel(themeMode)"
            @click="cycleTheme"
          >
            <Monitor v-if="themeMode === 'system'" :size="15" />
            <Sun v-else-if="themeMode === 'light'" :size="15" />
            <Moon v-else :size="15" />
            <span>{{ themeLabel(themeMode) }}</span>
          </button>
          <button class="icon-btn" type="button" aria-label="退出登录" title="退出登录" @click="logout">
            <LogOut :size="16" />
          </button>
        </div>
      </div>
    </aside>
    <main>
      <CreatorDetail v-if="creatorId" :id="creatorId" @back="backFromCreator" @open="openVideo" />
      <VideoDetail v-else-if="videoId" :id="videoId" :role="me.role" @back="backFromVideo" @deleted="onVideoDeleted" @open-creator="openCreator" />
      <template v-else>
        <Account v-if="activeTab === 'account' && !creating" :me="me" />
        <Library
          ref="libraryRef"
          v-show="activeTab === 'library' && !creating"
          @open="openVideo"
          @open-creator="openCreator"
        />
        <Search v-show="activeTab === 'search' && !creating" @open-creator="openCreator" @open="openVideo" />
        <Tasks v-if="activeTab === 'tasks' && !creating" @open="openFromTasks" />
        <Admin v-if="activeTab === 'admin' && isAdmin && !creating" :me="me" />
      </template>
      <!-- Always mounted: an in-flight upload keeps running while the user is
           elsewhere; the component renders nothing unless the route is /new. -->
      <Upload :active="creating" @close="closeCreate" @done="onUploadDone" />
    </main>
    <ToastHost />
    <DialogHost />

    <div v-if="!online" class="offline" role="status"><WifiOff :size="14" />网络已断开，部分操作会失败。</div>
    <div v-if="uploadBanner" class="upload-banner" role="status">
      <div class="upload-copy">
        <strong><CloudUpload :size="14" />正在上传：{{ uploadState.title }}</strong>
        <span class="muted">{{ uploadState.phase }} · {{ uploadState.progress }}%</span>
      </div>
      <div class="bar"><span :style="{ width: uploadState.progress + '%' }"></span></div>
      <div class="upload-actions">
        <button @click="openCreate">查看进度</button>
        <button v-if="uploadState.cancel" class="ghost" @click="uploadState.cancel?.()">取消上传</button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.boot { display: flex; align-items: center; justify-content: center; gap: 10px; min-height: 100vh; font-size: 13px; }
.theme-fab {
  position: fixed; top: 18px; right: 18px; z-index: 70;
  height: var(--ctl-h); min-height: var(--ctl-h); padding: 0 13px; border-radius: 999px; gap: 6px;
  background: var(--panel); color: var(--muted); box-shadow: var(--shadow); font-size: 12px;
}
.theme-fab:hover:not(:disabled) { color: var(--text); background: var(--panel-2); }
.shell {
  display: grid; grid-template-columns: 244px minmax(0, 1fr); min-height: 100vh;
  transition: grid-template-columns .18s ease;
}
aside {
  border-right: 1px solid var(--line); padding: 22px 14px 18px;
  overflow-x: clip; overflow-y: auto; white-space: nowrap;
  display: flex; flex-direction: column; gap: 10px;
  background: var(--aside-bg);
  position: sticky; top: 0; height: 100vh; box-sizing: border-box;
}
.brand { display: flex; align-items: center; gap: 10px; padding: 2px 0 18px; }
.brand-mark {
  display: grid; place-items: center; width: 38px; height: 38px; flex: 0 0 auto;
  border-radius: 11px; color: #fff;
  background: linear-gradient(145deg, #8aa2ff, #5b7cfa 58%, #4a63dc);
  box-shadow: 0 8px 22px rgba(74, 102, 235, .3), inset 0 1px 0 rgba(255, 255, 255, .24);
}
.brand-copy { display: grid; gap: 1px; min-width: 0; }
.brand-copy strong { font-size: 18px; font-weight: 700; letter-spacing: -.02em; }
.brand-copy small { font-size: 9px; letter-spacing: .18em; color: var(--muted); }
.collapse-btn {
  flex: 0 0 auto; width: var(--ctl-h-sm); min-height: var(--ctl-h-sm); margin-left: auto; padding: 0;
  border-color: transparent; background: transparent; color: var(--muted);
}
.collapse-btn:hover:not(:disabled) { color: var(--text); background: var(--hover); border-color: transparent; }
nav { display: grid; gap: 5px; }
aside nav button {
  width: 100%; min-width: 0; justify-content: flex-start; gap: 10px; text-align: left;
  border-color: transparent; background: transparent; color: var(--muted);
  padding: 9px 11px; font-weight: 500;
}
aside nav button span { transition: opacity .16s ease; }
aside nav button:hover:not(:disabled) { background: var(--hover); border-color: transparent; color: var(--text); }
aside nav button.active {
  background: var(--accent-soft); border-color: rgba(124, 150, 255, .18); color: var(--text);
  box-shadow: inset 2px 0 0 var(--accent);
}
aside nav button.active svg { color: var(--accent); }
aside nav button svg { flex: 0 0 auto; }
aside .upload { justify-content: center; width: 100%; margin-top: 4px; }
.spacer { flex: 1; }
.account {
  display: flex; flex-wrap: wrap; align-items: center; gap: 8px; padding: 12px 0 0;
  border-top: 1px solid var(--line); margin-top: 6px;
}
.account-link {
  display: flex; align-items: center; gap: 9px; flex: 1 1 100%; min-width: 0;
  padding: 0; border: 0; border-radius: 8px; background: transparent; text-align: left;
}
.account-actions { display: flex; align-items: center; gap: 6px; width: 100%; }
.account-link:hover:not(:disabled) { background: transparent; border-color: transparent; }
.account-link:hover:not(:disabled) .account-copy strong { color: var(--accent); }
.account-link.active .account-copy strong { color: var(--accent); }
.account-link.active .avatar { border-color: rgba(124, 150, 255, .52); box-shadow: 0 0 0 3px var(--accent-soft); }
.avatar {
  display: grid; place-items: center; width: 30px; height: 30px; flex: 0 0 auto;
  border-radius: 50%; font-size: 12px; font-weight: 650; color: var(--avatar-text);
  background: linear-gradient(145deg, rgba(124, 150, 255, .28), rgba(124, 150, 255, .08));
  border: 1px solid rgba(124, 150, 255, .24);
}
.account-copy { display: grid; gap: 1px; min-width: 0; flex: 1; }
.account-copy strong { font-size: 12px; font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.account-copy small { font-size: 9px; letter-spacing: .12em; color: var(--muted); }
.theme-btn {
  flex: 1; min-width: 0; justify-content: flex-start;
  width: auto; padding: 0 9px; gap: 5px; font-size: 11px;
  border-color: var(--line); background: var(--panel); color: var(--muted);
}
.theme-btn:hover:not(:disabled) { color: var(--text); border-color: var(--line-strong); background: var(--panel-2); }
main { padding: 34px 40px 100px; max-width: 1440px; width: 100%; margin: 0 auto; box-sizing: border-box; }
.offline {
  position: fixed; left: 0; right: 0; top: 0; z-index: 60;
  display: flex; align-items: center; justify-content: center; gap: 8px;
  background: rgba(242, 193, 92, .96); color: #221708; padding: 7px 12px; font-size: 12px; font-weight: 600;
}
.upload-banner {
  position: fixed; right: 20px; bottom: 20px; z-index: 55;
  width: min(390px, calc(100vw - 40px));
  background: var(--banner-bg);
  border: 1px solid var(--line-strong); border-radius: 13px; padding: 13px 14px;
  display: grid; gap: 9px; box-shadow: var(--shadow);
  backdrop-filter: blur(16px);
}
.upload-copy { display: flex; justify-content: space-between; gap: 10px; align-items: baseline; }
.upload-copy strong { display: inline-flex; align-items: center; gap: 6px; font-size: 13px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.upload-copy strong svg { color: var(--accent); flex: 0 0 auto; }
.upload-copy span { font-size: 12px; white-space: nowrap; }
.upload-actions { display: flex; justify-content: flex-end; gap: 8px; }
.upload-actions .ghost { color: var(--err); border-color: rgba(240, 110, 110, .4); }
.bar { height: 4px; background: var(--bar-bg); border-radius: 99px; overflow: hidden; }
.bar span { display: block; height: 100%; background: linear-gradient(90deg, var(--accent-2), #9eb0ff); transition: width .2s; }
@media (min-width: 761px) {
  .shell.is-collapsed { grid-template-columns: 72px minmax(0, 1fr); }
  .shell.is-collapsed aside { padding: 16px 8px 14px; align-items: center; }
  .shell.is-collapsed .brand { flex-direction: column; gap: 8px; padding: 2px 0 12px; }
  .shell.is-collapsed .brand-copy,
  .shell.is-collapsed aside .upload span,
  .shell.is-collapsed .account-copy,
  .shell.is-collapsed .theme-btn span { display: none; }
  .shell.is-collapsed .collapse-btn { margin-left: 0; }
  .shell.is-collapsed aside nav { width: 100%; max-width: 56px; align-self: flex-start; justify-items: center; }
  .shell.is-collapsed aside nav button { width: 38px; height: 38px; padding: 0 0 0 9.5px; }
  .shell.is-collapsed aside nav button span { opacity: 0; }
  .shell.is-collapsed aside .upload { width: 38px; height: 38px; padding: 0; align-self: flex-start; margin-left: 8.5px; }
  .shell.is-collapsed .account { flex-direction: column; align-items: center; gap: 7px; padding: 12px 0 0; }
  .shell.is-collapsed .account-link { flex: 0 0 auto; width: 100%; justify-content: center; }
  .shell.is-collapsed .account-actions { flex-direction: column; align-items: center; width: 100%; gap: 4px; }
  .shell.is-collapsed .theme-btn { flex: 0 0 auto; width: 30px; min-height: 30px; padding: 0; justify-content: center; }
}
@media (max-width: 760px) {
  .shell, .shell.is-collapsed { grid-template-columns: 1fr; }
  .collapse-btn { display: none; }
  aside {
    position: sticky; top: 0; height: auto; z-index: 40;
    flex-direction: row; align-items: center; flex-wrap: wrap; gap: 6px;
    border-right: none; border-bottom: 1px solid var(--line); padding: 9px 12px;
    backdrop-filter: blur(18px); background: var(--aside-mobile-bg);
  }
  .brand { padding: 0; margin-right: 2px; }
  .brand-mark { width: 30px; height: 30px; border-radius: 9px; }
  .brand-copy strong { font-size: 15px; }
  .brand-copy small { display: none; }
  nav { display: flex; flex-wrap: wrap; gap: 2px; }
  aside nav button { width: auto; min-height: 30px; padding: 6px 8px; font-size: 12px; gap: 6px; }
  aside nav button svg { width: 15px; height: 15px; }
  aside .upload { width: auto; margin: 0; padding: 6px 10px; }
  .spacer { display: none; }
  .account { flex-wrap: nowrap; border-top: 0; margin: 0 0 0 auto; padding: 0; gap: 5px; }
  .account-link { flex: 0 0 auto; }
  .account-actions { width: auto; margin-left: auto; }
  .theme-btn { flex: 0 0 auto; }
  .account-copy { display: none; }
  .avatar { width: 27px; height: 27px; }
  main { padding: 18px 14px 80px; }
  .upload-banner { right: 12px; bottom: 12px; width: min(360px, calc(100vw - 24px)); }
}
</style>