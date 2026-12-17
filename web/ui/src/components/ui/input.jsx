import * as React from 'react';
import { cn } from '@/lib/utils';

export const Input = React.forwardRef(({ className, type = 'text', ...props }, ref) => (
  <input
    ref={ref}
    type={type}
    className={cn(
      'flex h-9 w-full rounded-md border border-border bg-[#0F131B] px-3 py-1.5 text-[13px] text-foreground placeholder:text-muted transition-colors hover:border-border-strong focus-visible:outline-none focus-visible:border-amber focus-visible:ring-1 focus-visible:ring-amber/60 disabled:cursor-not-allowed disabled:opacity-50',
      className,
    )}
    {...props}
  />
));
Input.displayName = 'Input';
