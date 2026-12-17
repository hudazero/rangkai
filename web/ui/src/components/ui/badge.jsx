import * as React from 'react';
import { cva } from 'class-variance-authority';
import { cn } from '@/lib/utils';

const badgeVariants = cva(
  'inline-flex items-center gap-1 rounded-full border px-2.5 py-0.5 text-[11px] font-medium transition-colors whitespace-nowrap num',
  {
    variants: {
      variant: {
        default: 'border-border bg-raised text-secondary',
        amber: 'border-amber/35 bg-amber/15 text-amber font-semibold',
        success: 'border-emerald-500/30 bg-emerald-500/15 text-emerald-300',
        warning: 'border-amber-500/35 bg-amber-500/15 text-amber-300',
        destructive: 'border-red-500/35 bg-red-500/15 text-red-300',
        outline: 'border-border-strong bg-transparent text-secondary',
      },
    },
    defaultVariants: {
      variant: 'default',
    },
  },
);

export function Badge({ className, variant, ...props }) {
  return <span className={cn(badgeVariants({ variant }), className)} {...props} />;
}
