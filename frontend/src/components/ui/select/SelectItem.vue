<script setup lang="ts">
import type { SelectItemProps } from "reka-ui"
import type { HTMLAttributes } from "vue"
import { Check } from "@lucide/vue"
import { reactiveOmit } from "@vueuse/core"
import { SelectItem, SelectItemIndicator, SelectItemText, useForwardProps } from "reka-ui"
import { cn } from "@/lib/utils"

const props = defineProps<SelectItemProps & { class?: HTMLAttributes["class"] }>()
const delegatedProps = reactiveOmit(props, "class")
const forwardedProps = useForwardProps(delegatedProps)
</script>

<template>
  <SelectItem
    data-slot="select-item"
    v-bind="forwardedProps"
    :class="cn(
      'focus:bg-hover focus:text-foreground data-[highlighted]:bg-hover data-[highlighted]:text-foreground relative flex w-full cursor-pointer items-center gap-2 rounded-[7px] py-1.5 pr-8 pl-2.5 text-[13px] outline-none select-none data-[disabled]:pointer-events-none data-[disabled]:opacity-45',
      props.class,
    )"
  >
    <span class="absolute right-2.5 flex size-3.5 items-center justify-center text-brand">
      <SelectItemIndicator>
        <Check class="size-3.5 stroke-[2.5]" />
      </SelectItemIndicator>
    </span>
    <SelectItemText>
      <slot />
    </SelectItemText>
    <slot name="meta" />
  </SelectItem>
</template>
