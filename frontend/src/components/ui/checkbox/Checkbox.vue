<script setup lang="ts">
import type { CheckboxRootEmits, CheckboxRootProps } from "reka-ui"
import type { HTMLAttributes } from "vue"
import { Check } from "@lucide/vue"
import { reactiveOmit } from "@vueuse/core"
import { CheckboxIndicator, CheckboxRoot, useForwardPropsEmits } from "reka-ui"
import { cn } from "@/lib/utils"

const props = defineProps<CheckboxRootProps & { class?: HTMLAttributes["class"] }>()
const emits = defineEmits<CheckboxRootEmits>()

const delegatedProps = reactiveOmit(props, "class")
const forwarded = useForwardPropsEmits(delegatedProps, emits)
</script>

<template>
  <CheckboxRoot
    data-slot="checkbox"
    v-bind="forwarded"
    :class="cn(
      'peer border-border-strong bg-input-surface data-[state=checked]:bg-primary data-[state=checked]:text-white data-[state=checked]:border-primary focus-visible:border-ring focus-visible:ring-brand-soft grid size-[18px] shrink-0 place-content-center rounded-[5px] border transition-colors outline-none hover:not-disabled:border-brand focus-visible:ring-[3px] disabled:cursor-not-allowed disabled:opacity-45',
      props.class,
    )"
  >
    <CheckboxIndicator data-slot="checkbox-indicator" class="grid place-content-center text-current">
      <Check class="size-3 stroke-[3]" />
    </CheckboxIndicator>
  </CheckboxRoot>
</template>
