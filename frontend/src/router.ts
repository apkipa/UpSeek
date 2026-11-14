import { createRouter, createWebHistory } from 'vue-router'
import { routes } from './routes'

// Scroll position lives on App.vue's dedicated scroll pane (restored synchronously
// before paint via flush: 'post') rather than window.
const router = createRouter({
  history: createWebHistory(),
  routes,
})

export default router
