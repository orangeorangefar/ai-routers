import type { SVGProps } from 'react';
import { cn } from '@/lib/utils';

// AI Routers geometric mark: crisp monochrome routing prism with dual-branch flow paths.
export const AXONHUB_LOGO_ARCS =
  'M10 32H24L32 16L40 32H54M24 32L32 48L40 32';

export const AXONHUB_LOGO_NODES = {
  accent: [
    [32, 16],
    [32, 48],
  ],
  base: [
    [10, 32],
    [54, 32],
  ],
} as const;

export function AxonHubLogo({ className, ...props }: SVGProps<SVGSVGElement>) {
  return (
    <svg viewBox='0 0 64 64' fill='none' aria-label='AI Routers' role='img' className={cn('size-8', className)} {...props}>
      <rect x='4' y='4' width='56' height='56' rx='12' stroke='currentColor' strokeOpacity='0.14' strokeWidth='2.5' />
      <path d={AXONHUB_LOGO_ARCS} stroke='currentColor' strokeWidth='4' strokeLinecap='round' strokeLinejoin='round' />
      {AXONHUB_LOGO_NODES.base.map(([cx, cy]) => (
        <circle key={`${cx}-${cy}`} cx={cx} cy={cy} r='4.2' fill='currentColor' />
      ))}
      {AXONHUB_LOGO_NODES.accent.map(([cx, cy]) => (
        <circle key={`${cx}-${cy}`} cx={cx} cy={cy} r='4.2' fill='var(--logo-accent, currentColor)' />
      ))}
    </svg>
  );
}
