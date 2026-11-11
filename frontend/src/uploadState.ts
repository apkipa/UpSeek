import { reactive } from 'vue'

// Upload runs on the /new page, but its progress must survive navigation away
// from that route. The component registers a cancel callback here so the shell
// banner can abort the same transfer while the page is hidden.
export const uploadState = reactive({
  busy: false,
  title: '',
  phase: '',
  progress: 0,
  cancel: null as null | (() => void),
})

export function beginUpload(title: string, cancel: null | (() => void) = null) {
  uploadState.busy = true
  uploadState.title = title
  uploadState.phase = '准备中'
  uploadState.progress = 0
  uploadState.cancel = cancel
}

export function updateUpload(phase: string, progress: number) {
  uploadState.phase = phase
  uploadState.progress = Math.max(0, Math.min(100, Math.round(progress)))
}

export function endUpload() {
  uploadState.busy = false
  uploadState.title = ''
  uploadState.phase = ''
  uploadState.progress = 0
  uploadState.cancel = null
}
