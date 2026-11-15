<script setup lang="ts">
import { computed, ref, watch } from "vue"
import { api, type Creator } from "../api"
import { Badge } from "./ui/badge"
import { ChevronRight, Film, Gauge, UserRound } from "@lucide/vue"

const props = withDefaults(defineProps<{
  creator: Creator
  score?: number
  highlightType?: boolean
}>(), {
  highlightType: false,
})

const emit = defineEmits<{ open: [id: number] }>()

const avatarFailed = ref(false)
const initial = computed(() => props.creator.name.trim().slice(0, 1).toUpperCase() || "?")

watch(
  () => props.creator.avatar_hash,
  () => {
    avatarFailed.value = false
  },
)
</script>

<template>
  <li
    role="button"
    tabindex="0"
    class="group relative flex cursor-pointer items-center gap-3.5 rounded-[12px] border px-3.5 py-3 transition-[border-color,transform,box-shadow] duration-150 outline-none hover:-translate-y-px hover:border-brand/50 hover:shadow-[var(--row-shadow),0_0_0_1px_var(--accent-soft)] focus-visible:-translate-y-px focus-visible:border-brand/55 focus-visible:ring-[3px] focus-visible:ring-brand-soft"
    :class="highlightType
      ? 'border-brand/30 bg-[image:linear-gradient(135deg,var(--accent-soft),transparent_68%),var(--row-bg)]'
      : 'border-border bg-[image:var(--row-bg)]'"
    @click="emit('open', creator.id)"
    @keydown.enter.prevent="emit('open', creator.id)"
    @keydown.space.prevent="emit('open', creator.id)"
  >
    <span
      class="grid size-12 flex-none place-items-center overflow-hidden rounded-[13px] border border-brand/25 bg-[image:linear-gradient(145deg,rgba(124,150,255,.28),rgba(124,150,255,.08))] text-lg font-semibold text-[color:var(--avatar-text)]"
      aria-hidden="true"
    >
      <img
        v-if="creator.avatar_hash && !avatarFailed"
        :src="api.creatorAvatar(creator.id, creator.avatar_hash)"
        alt=""
        class="size-full object-cover"
        @error="avatarFailed = true"
      >
      <template v-else>{{ initial }}</template>
    </span>

    <div class="grid min-w-0 flex-1 gap-1">
      <div class="flex flex-wrap items-center gap-2">
        <Badge v-if="highlightType" variant="brand" class="px-1.5 py-0.5 text-[10.5px]">
          <UserRound :size="11" />创作者
        </Badge>
        <strong class="truncate text-[14.5px] font-semibold text-foreground">{{ creator.name }}</strong>
        <Badge class="text-[10.5px]">{{ creator.platform }}</Badge>
      </div>
      <div class="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
        <span v-if="creator.platform_uid">UID {{ creator.platform_uid }}</span>
        <span class="inline-flex items-center gap-1 tabular-nums">
          <Film :size="12" class="opacity-75" />{{ creator.video_count }} 个归档视频
        </span>
      </div>
    </div>

    <div class="ml-auto flex flex-none items-center gap-2.5">
      <Badge v-if="score !== undefined" variant="brand" class="tabular-nums">
        <Gauge :size="12" />{{ score.toFixed(3) }}
      </Badge>
      <span class="hidden text-xs font-medium text-muted-foreground transition-colors group-hover:text-brand sm:inline">
        进入主页
      </span>
      <ChevronRight
        :size="17"
        class="text-muted-foreground transition-[color,transform] duration-150 group-hover:translate-x-0.5 group-hover:text-brand"
      />
    </div>
  </li>
</template>
