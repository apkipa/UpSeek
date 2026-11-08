let locks = 0
let previousOverflow = ''

// The upload drawer and the global dialog host can be open at the same time.
// A counter keeps closing one layer from unlocking the body under the other.
export function lockBodyScroll() {
  if (locks === 0) {
    previousOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
  }
  locks++
}

export function unlockBodyScroll() {
  if (locks === 0) return
  locks--
  if (locks === 0) document.body.style.overflow = previousOverflow
}
