import type { VariantProps } from "class-variance-authority"
import { cva } from "class-variance-authority"

export { default as Button } from "./Button.vue"

export const buttonVariants = cva(
  "inline-flex items-center justify-center gap-1.5 whitespace-nowrap rounded-[9px] text-[13px] font-medium transition-[background,border-color,color,box-shadow,transform] duration-150 active:not-disabled:translate-y-px disabled:pointer-events-none disabled:opacity-45 [&_svg]:pointer-events-none [&_svg:not([class*='size-'])]:size-4 shrink-0 [&_svg]:shrink-0 outline-none focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-[color:var(--accent-soft)] aria-invalid:ring-destructive/20 dark:aria-invalid:ring-destructive/40 aria-invalid:border-destructive",
  {
    variants: {
      variant: {
        default:
          "border border-[color:rgba(146,167,255,.52)] bg-[image:linear-gradient(135deg,#829bff,#5b7cfa_62%,#506eea)] text-white shadow-[0_8px_22px_rgba(74,102,235,.26),inset_0_1px_0_rgba(255,255,255,.2)] hover:border-[color:rgba(176,190,255,.72)] hover:bg-[image:linear-gradient(135deg,#90a7ff,#6887ff_62%,#5b78f2)]",
        destructive:
          "border border-[color:rgba(255,122,138,.45)] bg-[image:linear-gradient(135deg,#f05268,#dc354c_65%,#c92a40)] text-white shadow-[0_8px_22px_rgba(220,53,76,.24),inset_0_1px_0_rgba(255,255,255,.18)] hover:border-[color:rgba(255,150,162,.68)] hover:bg-[image:linear-gradient(135deg,#f76075,#e63e56_65%,#d43147)] focus-visible:border-destructive focus-visible:ring-destructive/20",
        outline:
          "border border-border bg-[image:linear-gradient(180deg,var(--panel-2),var(--panel))] text-foreground shadow-[inset_0_1px_0_rgba(255,255,255,.04)] hover:border-[color:var(--line-strong)] hover:bg-[color:var(--panel-3)] hover:bg-none",
        secondary:
          "border border-transparent bg-secondary text-secondary-foreground hover:bg-secondary/80",
        ghost:
          "border border-transparent bg-transparent text-muted-foreground hover:bg-[color:var(--hover)] hover:text-foreground",
        link: "text-primary underline-offset-4 hover:underline",
      },
      size: {
        "default": "h-9 px-3.5 py-1.5 has-[>svg]:px-3",
        "xs": "h-6 gap-1 rounded-[7px] px-2 text-xs has-[>svg]:px-1.5 [&_svg:not([class*='size-'])]:size-3",
        "sm": "h-8 rounded-[8px] gap-1.5 px-3 has-[>svg]:px-2.5",
        "lg": "h-10 rounded-[10px] px-5 has-[>svg]:px-4",
        "icon": "size-9",
        "icon-xs": "size-6 rounded-[7px] [&_svg:not([class*='size-'])]:size-3",
        "icon-sm": "size-7 rounded-[8px]",
        "icon-lg": "size-10 rounded-[10px]",
      },
    },
    defaultVariants: {
      variant: "default",
      size: "default",
    },
  },
)
export type ButtonVariants = VariantProps<typeof buttonVariants>
