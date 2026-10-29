<script setup lang="ts">
import { computed, ref, type Component } from 'vue'
import { CircleCheck, History, KeyRound, LoaderCircle, LogOut, Monitor, Moon, ShieldCheck, Sun, UserRound } from '@lucide/vue'
import { api, type Me } from '../api'
import { friendlyError } from '../errors'
import { setTheme, themeLabel, themeMode, type ThemeMode } from '../theme'

const props = defineProps<{ me: Me }>()

const themeOptions: { value: ThemeMode; label: string; icon: Component }[] = [
  { value: 'system', label: themeLabel('system'), icon: Monitor },
  { value: 'light', label: themeLabel('light'), icon: Sun },
  { value: 'dark', label: themeLabel('dark'), icon: Moon },
]

const current = ref('')
const next = ref('')
const confirm = ref('')
const busy = ref(false)
const revoking = ref(false)
const passwordError = ref('')
const passwordNotice = ref('')
const sessionError = ref('')
const sessionNotice = ref('')

const initial = computed(() => props.me.username.slice(0, 1).toUpperCase())
const roleText = computed(() => {
  switch (props.me.role) {
    case 'ADMIN': return '管理员'
    case 'MEMBER': return '成员'
    case 'VIEWER': return '访客'
    default: return props.me.role
  }
})
const statusText = computed(() => {
  switch (props.me.status) {
    case 'ACTIVE': return '正常'
    case 'DISABLED': return '已禁用'
    default: return props.me.status || '未知'
  }
})
const statusClass = computed(() => (props.me.status === 'ACTIVE' ? 'ok' : 'err'))

function fmtDate(value: string): string {
  const d = new Date(value)
  if (Number.isNaN(d.getTime())) return '—'
  return d.toLocaleString('zh-CN', {
    year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', hour12: false,
  })
}

async function changePassword() {
  passwordError.value = ''
  passwordNotice.value = ''
  if (next.value.length < 8) {
    passwordError.value = '新密码至少 8 位'
    return
  }
  if (next.value !== confirm.value) {
    passwordError.value = '两次输入的新密码不一致'
    return
  }
  if (next.value === current.value) {
    passwordError.value = '新密码不能与当前密码相同'
    return
  }
  busy.value = true
  try {
    const res = await api.changePassword(current.value, next.value)
    passwordNotice.value = res.revoked_sessions > 0
      ? `密码已更新，已退出 ${res.revoked_sessions} 个其他会话。`
      : '密码已更新。'
    current.value = ''
    next.value = ''
    confirm.value = ''
  } catch (e) {
    passwordError.value = friendlyError(e)
  } finally {
    busy.value = false
  }
}

async function revokeOthers() {
  sessionError.value = ''
  sessionNotice.value = ''
  revoking.value = true
  try {
    const res = await api.revokeOtherSessions()
    sessionNotice.value = res.revoked_sessions > 0
      ? `已退出 ${res.revoked_sessions} 个其他会话。`
      : '没有其他登录会话。'
  } catch (e) {
    sessionError.value = friendlyError(e)
  } finally {
    revoking.value = false
  }
}
</script>

<template>
  <div class="account-page">
    <header class="page-head">
      <div class="title">
        <span class="icon-tile"><UserRound :size="19" /></span>
        <div>
          <h2>我的账号</h2>
          <p>管理个人信息、密码与登录会话</p>
        </div>
      </div>
      <span class="count-pill"><ShieldCheck :size="14" />{{ statusText }}</span>
    </header>

    <section class="card profile-card">
      <div class="profile-main">
        <span class="avatar-lg">{{ initial }}</span>
        <div>
          <h3>{{ me.username }}</h3>
          <p class="muted">{{ roleText }} · 加入于 {{ fmtDate(me.created_at) }}</p>
        </div>
      </div>
      <div class="fact-grid">
        <div><span>用户名</span><strong>{{ me.username }}</strong></div>
        <div><span>角色</span><strong>{{ roleText }}</strong></div>
        <div>
          <span>账号状态</span>
          <strong><span class="badge" :class="statusClass"><CircleCheck :size="13" />{{ statusText }}</span></strong>
        </div>
        <div><span>注册时间</span><strong>{{ fmtDate(me.created_at) }}</strong></div>
      </div>
    </section>

    <div class="account-grid">
      <section class="card">
        <header class="section-head">
          <div class="sec-title"><KeyRound :size="16" /><h3>修改密码</h3></div>
          <span class="muted small">至少 8 位</span>
        </header>
        <form class="password-form" @submit.prevent="changePassword">
          <label>当前密码
            <input v-model="current" type="password" autocomplete="current-password" required />
          </label>
          <label>新密码
            <input v-model="next" type="password" autocomplete="new-password" minlength="8" required placeholder="至少 8 位" />
          </label>
          <label>确认新密码
            <input v-model="confirm" type="password" autocomplete="new-password" minlength="8" required />
          </label>
          <p v-if="passwordError" class="error" role="alert">{{ passwordError }}</p>
          <p v-if="passwordNotice" class="ok" role="status">{{ passwordNotice }}</p>
          <button class="primary" :disabled="busy">
            <LoaderCircle v-if="busy" class="spin" :size="15" />
            {{ busy ? '更新中…' : '更新密码' }}
          </button>
        </form>
      </section>

      <section class="card">
        <header class="section-head">
          <div class="sec-title"><History :size="16" /><h3>登录会话</h3></div>
        </header>
        <p class="muted small session-copy">修改密码会自动退出其他设备。也可以立即撤销其他浏览器上的登录。</p>
        <p v-if="sessionError" class="error" role="alert">{{ sessionError }}</p>
        <p v-if="sessionNotice" class="ok" role="status">{{ sessionNotice }}</p>
        <button :disabled="revoking" @click="revokeOthers">
          <LogOut :size="15" />{{ revoking ? '处理中…' : '退出其他设备' }}
        </button>
        <p class="muted small session-note">当前浏览器会保持登录。</p>
      </section>

      <section class="card">
        <header class="section-head">
          <div class="sec-title"><Sun :size="16" /><h3>外观</h3></div>
        </header>
        <div class="theme-row">
          <span>主题</span>
          <div class="theme-options" role="group" aria-label="主题">
            <button
              v-for="opt in themeOptions"
              :key="opt.value"
              class="theme-choice"
              :class="{ active: themeMode === opt.value }"
              type="button"
              :aria-pressed="themeMode === opt.value"
              @click="setTheme(opt.value)"
            >
              <component :is="opt.icon" :size="15" />{{ opt.label }}
            </button>
          </div>
        </div>
        <p class="muted small">“跟随设备”会随系统外观自动切换；手动选择会覆盖系统设置。</p>
      </section>
    </div>
  </div>
</template>

<style scoped>
.account-page { display: grid; gap: 18px; max-width: 980px; }
.profile-card {
  display: grid; gap: 20px;
  background:
    radial-gradient(700px 220px at 0% 0%, var(--accent-soft), transparent 70%),
    linear-gradient(180deg, var(--panel), var(--panel-2));
}
.profile-main { display: flex; align-items: center; gap: 14px; }
.avatar-lg {
  display: grid; place-items: center; width: 56px; height: 56px; flex: 0 0 auto;
  border-radius: 16px; font-size: 22px; font-weight: 650; color: var(--avatar-text);
  background: linear-gradient(145deg, var(--accent-soft), rgba(124, 150, 255, .04));
  border: 1px solid rgba(124, 150, 255, .22);
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, .12);
}
.profile-main h3 { margin: 0; font-size: 19px; font-weight: 650; }
.profile-main p { margin: 4px 0 0; font-size: 13px; }
.fact-grid {
  display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 1px;
  border: 1px solid var(--line); border-radius: 11px; overflow: hidden; background: var(--line);
}
.fact-grid > div { display: grid; gap: 5px; padding: 12px 14px; background: var(--panel-2); min-width: 0; }
.fact-grid span { font-size: 11px; color: var(--muted); }
.fact-grid strong { font-size: 13px; font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.account-grid { display: grid; grid-template-columns: minmax(0, 1.15fr) minmax(0, .85fr); gap: 18px; align-items: start; }
.account-grid section { display: grid; gap: 12px; align-content: start; }
.sec-title { display: flex; align-items: center; gap: 7px; }
.sec-title svg { color: var(--accent); }
.sec-title h3 { margin: 0; }
.password-form { display: grid; gap: 12px; }
.password-form label { display: grid; gap: 6px; font-size: 12px; color: var(--muted); }
.password-form button { width: 100%; margin-top: 2px; }
.error { margin: 0; color: var(--err); font-size: 12px; background: rgba(255, 122, 138, .08); border: 1px solid rgba(255, 122, 138, .22); border-radius: 8px; padding: 8px 10px; }
.ok { margin: 0; color: var(--ok); font-size: 12px; background: rgba(76, 214, 160, .07); border: 1px solid rgba(76, 214, 160, .22); border-radius: 8px; padding: 8px 10px; }
.session-copy { line-height: 1.65; margin: 0; }
.session-note { margin: 0; }
.theme-row { display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap; font-size: 13px; }
.theme-options {
  display: flex; align-items: center; gap: 3px; padding: 3px;
  border: 1px solid var(--line); border-radius: 10px; background: var(--panel);
}
.theme-choice {
  padding: 4px 9px; border-color: transparent; background: transparent;
  color: var(--muted); box-shadow: none; font-size: 12px;
}
.theme-choice:hover:not(:disabled) { color: var(--text); background: var(--hover); border-color: transparent; }
.theme-choice.active {
  color: var(--text); background: var(--panel-3); border-color: var(--line-strong);
  box-shadow: 0 1px 2px rgba(0, 0, 0, .12);
}
.theme-choice svg { color: var(--accent); }
@media (max-width: 900px) {
  .account-grid { grid-template-columns: 1fr; }
  .fact-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
@media (max-width: 560px) {
  .fact-grid { grid-template-columns: 1fr; }
  .profile-main h3 { font-size: 17px; }
  .theme-row { align-items: flex-start; }
  .theme-options { width: 100%; display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); }
  .theme-choice { justify-content: center; padding: 5px 6px; font-size: 11.5px; }
}
</style>
