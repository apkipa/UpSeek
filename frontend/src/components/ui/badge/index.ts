import type { VariantProps } from "class-variance-authority"
import { cva } from "class-variance-authority"

export { default as Badge } from "./Badge.vue"

export const badgeVariants = cva(
  "inline-flex items-center justify-center gap-1 rounded-full border px-2 py-[3px] text-[11px] leading-none font-medium whitespace-nowrap shrink-0 [&_svg]:pointer-events-none [&_svg:not([class*='size-'])]:size-3 [&_svg]:shrink-0 transition-colors",
  {
    variants: {
      variant: {
        default: "border-border bg-surface-subtle text-muted-foreground",
        ok: "border-ok/30 bg-ok/8 text-ok",
        run: "border-warn/30 bg-warn/8 text-warn",
        warn: "border-warn/30 bg-warn/8 text-warn",
        err: "border-err/30 bg-err/8 text-err",
        brand: "border-brand/30 bg-brand-soft text-brand",
        na: "border-border bg-surface-subtle text-muted-foreground opacity-60",
      },
    },
    defaultVariants: {
      variant: "default",
    },
  },
)

export type BadgeVariants = VariantProps<typeof badgeVariants>
