import { onUnmounted, ref } from "vue"

const TURN_MS = 600

/**
 * Drives a smooth full-turn refresh icon spin (multiples of 600ms) so fast
 * local responses still complete one crisp 360° rotation without angle snapping.
 */
export function useRefreshSpin() {
  const spinning = ref(false)
  let timer: ReturnType<typeof setTimeout> | undefined

  function clear() {
    if (timer !== undefined) {
      clearTimeout(timer)
      timer = undefined
    }
  }

  async function run(action: () => Promise<boolean | void>) {
    if (spinning.value) return
    clear()
    const startedAt = performance.now()
    spinning.value = true
    let completed = true
    try {
      const res = await action()
      if (res === false) completed = false
    } finally {
      if (!completed) {
        spinning.value = false
      } else {
        const elapsed = Math.max(0, performance.now() - startedAt)
        const totalMs = Math.max(1, Math.ceil(elapsed / TURN_MS)) * TURN_MS
        const remain = Math.max(0, Math.round(totalMs - elapsed))
        if (remain === 0) {
          spinning.value = false
        } else {
          timer = setTimeout(() => {
            timer = undefined
            spinning.value = false
          }, remain)
        }
      }
    }
  }

  onUnmounted(clear)

  return { spinning, run }
}
