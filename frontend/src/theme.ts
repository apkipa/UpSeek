import { ref } from 'vue'

export type ThemeMode = 'system' | 'light' | 'dark'
export type ResolvedTheme = 'light' | 'dark'

const STORAGE_KEY = 'upseek:theme'

const media = typeof window === 'undefined' ? null : window.matchMedia('(prefers-color-scheme: dark)')

function storedMode(): ThemeMode {
  try {
    const saved = localStorage.getItem(STORAGE_KEY)
    if (saved === 'light' || saved === 'dark' || saved === 'system') return saved
  } catch {
    // Private mode can reject storage; fall through to the device preference.
  }
  return 'system'
}

export const themeMode = ref<ThemeMode>(storedMode())
export const theme = ref<ResolvedTheme>('dark')

function resolve(mode: ThemeMode): ResolvedTheme {
  if (mode !== 'system') return mode
  return media?.matches ? 'dark' : 'light'
}

function apply(value: ResolvedTheme) {
  if (typeof document === 'undefined') return
  document.documentElement.dataset.theme = value
  document.documentElement.dataset.themeMode = themeMode.value
  document.documentElement.style.colorScheme = value
}

export function applyThemeMode() {
  const resolved = resolve(themeMode.value)
  theme.value = resolved
  apply(resolved)
}

applyThemeMode()

if (media) {
  media.addEventListener('change', () => {
    // A manual light/dark choice must not be overridden by the OS.
    if (themeMode.value === 'system') applyThemeMode()
  })
}

export function setTheme(mode: ThemeMode) {
  themeMode.value = mode
  applyThemeMode()
  try {
    localStorage.setItem(STORAGE_KEY, mode)
  } catch {
    // Private mode can reject storage; the current page still switches.
  }
}

const cycle: ThemeMode[] = ['system', 'light', 'dark']

export function cycleTheme() {
  const next = (cycle.indexOf(themeMode.value) + 1) % cycle.length
  setTheme(cycle[next])
}

export function themeLabel(mode: ThemeMode): string {
  switch (mode) {
    case 'system': return '跟随设备'
    case 'light': return '亮色'
    default: return '暗色'
  }
}
