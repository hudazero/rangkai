import * as React from 'react';
import { cn } from '@/lib/utils';

export const Textarea = React.forwardRef(({ className, ...props }, ref) => (
  <textarea
    ref={ref}
    className={cn(
      'flex min-h-[68px] w-full rounded-md border border-border bg-[#0F131B] px-3 py-2 text-[13px] leading-relaxed text-foreground placeholder:text-muted transition-colors hover:border-border-strong focus-visible:outline-none focus-visible:border-amber focus-visible:ring-1 focus-visible:ring-amber/60 disabled:cursor-not-allowed disabled:opacity-50',
      className,
    )}
    {...props}
  />
));
Textarea.displayName = 'Textarea';
