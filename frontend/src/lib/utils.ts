import { type ClassValue, clsx } from 'clsx'
import { twMerge } from 'tailwind-merge'

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs))
}

export function underlineTabClass(active: boolean): string {
  return [
    'relative -mb-px inline-flex h-10 cursor-pointer items-center gap-1.5 border-b-2 px-1 text-[13.5px] font-medium transition-colors outline-none focus-visible:ring-[2px] focus-visible:ring-brand-soft',
    active
      ? 'border-brand text-foreground'
      : 'border-transparent text-muted-foreground hover:text-foreground',
  ].join(' ')
}

export function isHttpUrl(url: string | null | undefined): url is string {
  return Boolean(url && /^https?:\/\//i.test(url))
}
