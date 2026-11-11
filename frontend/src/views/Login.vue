<script setup lang="ts">
import { ref } from 'vue'
import { Archive, UserRound, Lock, Eye, EyeOff, LoaderCircle } from '@lucide/vue'
import { api } from '../api'
import { friendlyError } from '../errors'

defineProps<{ notice?: string }>()
const emit = defineEmits<{ done: [] }>()

const username = ref('admin')
const password = ref('')
const showPassword = ref(false)
const error = ref('')
const busy = ref(false)

async function submit() {
  error.value = ''
  busy.value = true
  try {
    await api.login(username.value, password.value)
    emit('done')
  } catch (e) {
    error.value = friendlyError(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <div class="wrap">
    <form class="card login" @submit.prevent="submit">
      <div class="login-brand">
        <span class="login-mark"><Archive :size="24" :stroke-width="1.8" /></span>
        <div>
          <h2>UpSeek</h2>
          <p class="muted">视频归档与多模态检索工作台</p>
        </div>
      </div>
      <p v-if="notice" class="notice" role="status">{{ notice }}</p>
      <label>用户名
        <span class="input-wrap">
          <UserRound :size="15" />
          <input v-model="username" name="username" autocomplete="username" autofocus placeholder="输入用户名" />
        </span>
      </label>
      <label>
        密码
        <span class="input-wrap password-wrap">
          <Lock :size="15" />
          <input v-model="password" name="password" :type="showPassword ? 'text' : 'password'" autocomplete="current-password" placeholder="输入密码" />
          <button type="button" class="secret-toggle" :aria-label="showPassword ? '隐藏密码' : '显示密码'" :aria-pressed="showPassword" @click="showPassword = !showPassword">
            <EyeOff v-if="showPassword" :size="16" />
            <Eye v-else :size="16" />
          </button>
        </span>
      </label>
      <p v-if="error" class="error" role="alert">{{ error }}</p>
      <button class="primary login-submit" :disabled="busy">
        <LoaderCircle v-if="busy" class="spin" :size="16" />
        {{ busy ? '登录中…' : '登录' }}
      </button>
    </form>
  </div>
</template>

<style scoped>
.wrap {
  position: relative; overflow: hidden; min-height: 100vh;
  display: grid; place-items: center; padding: 24px; box-sizing: border-box;
}
.wrap::before {
  content: ""; position: absolute; width: 640px; height: 640px; border-radius: 50%;
  background: radial-gradient(circle, rgba(91, 124, 250, .2), transparent 66%);
  top: -260px; left: 50%; transform: translateX(-50%); pointer-events: none;
}
.login { position: relative; z-index: 1; width: min(390px, 100%); display: grid; gap: 17px; padding: 30px 28px; }
.login-brand { display: flex; align-items: center; gap: 12px; margin-bottom: 2px; }
.login-mark {
  display: grid; place-items: center; width: 48px; height: 48px; flex: 0 0 auto;
  border-radius: 13px; color: #fff;
  background: linear-gradient(145deg, #8aa2ff, #5b7cfa 58%, #4a63dc);
  box-shadow: 0 12px 30px rgba(74, 102, 235, .32), inset 0 1px 0 rgba(255, 255, 255, .24);
}
.login h2 { margin: 0; font-size: 23px; letter-spacing: -.02em; }
.login p { margin: 0; font-size: 12px; line-height: 1.5; }
label { display: grid; gap: 7px; font-size: 12px; color: var(--muted); font-weight: 500; }
.password-wrap > input { padding-right: 44px; }
.password-wrap button.secret-toggle {
  position: absolute; right: 4px; top: 4px; bottom: 4px;
  display: grid; place-items: center; width: 30px; min-height: 0; height: auto;
  padding: 0; border: 0; border-radius: 7px;
  background: transparent; color: var(--muted); cursor: pointer;
}
.password-wrap button.secret-toggle:hover:not(:disabled) {
  color: var(--text); background: var(--accent-soft);
}
.notice { color: var(--warn); font-size: 12px; }
.error { color: var(--err); font-size: 12.5px; background: rgba(255, 122, 138, .07); border: 1px solid rgba(255, 122, 138, .18); border-radius: 9px; padding: 9px 11px; }
.login-submit { height: var(--ctl-h); margin-top: 3px; font-size: 13.5px; }
</style>