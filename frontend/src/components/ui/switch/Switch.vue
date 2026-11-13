<script setup lang="ts">
import type { SwitchRootEmits, SwitchRootProps } from "reka-ui"
import type { HTMLAttributes } from "vue"
import { reactiveOmit } from "@vueuse/core"
import { SwitchRoot, SwitchThumb, useForwardPropsEmits } from "reka-ui"
import { cn } from "@/lib/utils"

const props = defineProps<SwitchRootProps & { class?: HTMLAttributes["class"] }>()
const emits = defineEmits<SwitchRootEmits>()

const delegatedProps = reactiveOmit(props, "class")
const forwarded = useForwardPropsEmits(delegatedProps, emits)
</script>

<template>
  <SwitchRoot
    data-slot="switch"
    v-bind="forwarded"
    :class="cn(
      'peer data-[state=checked]:bg-brand data-[state=checked]:border-brand data-[state=unchecked]:bg-border data-[state=unchecked]:border-border-strong focus-visible:border-ring focus-visible:ring-brand-soft inline-flex h-5 w-9 shrink-0 items-center rounded-full border transition-colors outline-none hover:not-disabled:border-brand focus-visible:ring-[3px] disabled:cursor-not-allowed disabled:opacity-45',
      props.class,
    )"
  >
    <SwitchThumb
      data-slot="switch-thumb"
      class="pointer-events-none block size-3.5 rounded-full bg-white shadow-[0_1px_3px_rgba(0,0,0,.3)] ring-0 transition-transform data-[state=checked]:translate-x-[17px] data-[state=unchecked]:translate-x-[2px]"
    />
  </SwitchRoot>
</template>
