import type { RouteRecordRaw } from 'vue-router'

const TABS = ['library', 'tasks', 'admin', 'account'] as const

export type Tab = (typeof TABS)[number]

const tabPattern = TABS.join('|')

// Admin sections are routes, not in-component tab state: a reload, a shared link
// and the browser's back button all have to land on the same sub-page.
export const ADMIN_SECTIONS = ['users', 'ai', 'sys'] as const

export type AdminSection = (typeof ADMIN_SECTIONS)[number]

const sectionPattern = ADMIN_SECTIONS.join('|')

// App owns the layout and keeps the library mounted behind v-show, so routes
// carry navigation state only; this component is never rendered.
const outlet = { name: 'Outlet', render: () => null }

export const routes: RouteRecordRaw[] = [
  { path: '/', redirect: '/library' },
  // Legacy /search* links redirect into the unified /library workspace while
  // preserving query parameters (?q=..., ?mode=..., filters, etc.).
  { path: '/search', redirect: (to) => ({ path: '/library', query: to.query }) },
  { path: '/search/video/:id(\\d+)', redirect: (to) => ({ path: '/library/video/' + to.params.id, query: to.query }) },
  { path: '/search/creator/:id(\\d+)', redirect: (to) => ({ path: '/library/creator/' + to.params.id, query: to.query }) },
  // The ingest form is a page, not a drawer: it owns a top-level path so a
  // reload during an upload lands back on the form instead of the library.
  { path: '/new', name: 'new', component: outlet },
  { path: '/admin', redirect: '/admin/users' },
  { path: '/:tab(admin)/:section(' + sectionPattern + ')', name: 'admin-section', component: outlet },
  { path: '/:tab(' + tabPattern + ')', name: 'tab', component: outlet },
  { path: '/:tab(' + tabPattern + ')/video/:id(\\d+)', name: 'video', component: outlet },
  { path: '/:tab(' + tabPattern + ')/creator/:id(\\d+)', name: 'creator', component: outlet },
  { path: '/:pathMatch(.*)*', redirect: '/library' },
]
