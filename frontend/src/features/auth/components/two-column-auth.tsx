import type React from 'react';
import { useTranslation } from 'react-i18next';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { usePublicBrand } from '@/config/brand';
import AutoRouterDiagram from '../sign-in/components/auto-router-diagram';

export interface TwoColumnAuthProps {
  title: React.ReactNode;
  description?: React.ReactNode;
  children: React.ReactNode;
  rightFooter?: React.ReactNode;
  rightMaxWidthClassName?: string;
}

export default function TwoColumnAuth({
  title,
  description,
  children,
  rightFooter,
  rightMaxWidthClassName = 'max-w-md',
}: TwoColumnAuthProps) {
  const { t } = useTranslation();
  const { displayName, tagline, description: brandDescription } = usePublicBrand();
  return (
    <div className='grid min-h-[calc(100vh-4rem)] lg:grid-cols-2'>
      {/* Left Side — Vercel Architectural Grid + Hero-Scale Mesh Gradient + Live Topology */}
      <div className='border-border bg-card relative hidden flex-col justify-center overflow-hidden border-r px-12 py-16 lg:flex'>
        <div className='vercel-grid-pattern pointer-events-none absolute inset-0 opacity-50' />
        <div className='vercel-mesh-hero pointer-events-none absolute inset-x-0 top-0 h-[420px] opacity-80' />

        <div className='relative z-10 mx-auto w-full max-w-xl'>
          <div className='mb-8'>
            <div className='border-border bg-background/90 text-muted-foreground mb-5 inline-flex items-center gap-2 rounded-full border px-3 py-1 font-mono text-[11px] tracking-wider uppercase'>
              <span className='size-1.5 rounded-full bg-emerald-500' />
              <span>{displayName}</span>
            </div>
            <h1 className='vercel-display-lg text-balance text-3xl xl:text-[34px]'>{tagline || t('auth.brand.title')}</h1>
            <p className='text-muted-foreground mt-4 text-sm leading-6 sm:text-base'>
              {brandDescription || t('auth.brand.description')}
            </p>
          </div>

          <div className='border-border bg-background/90 rounded-xl border p-4 shadow-xs backdrop-blur-sm'>
            <AutoRouterDiagram />
          </div>
        </div>
      </div>

      {/* Right Side — Clean Vercel Auth Surface */}
      <div className='bg-background relative flex items-center justify-center px-4 py-10 sm:px-8'>
        <div id='auth-card-wrapper' data-testid='auth-card-wrapper' className={`w-full ${rightMaxWidthClassName}`}>
          <Card className='border-border bg-card rounded-xl border shadow-sm'>
            <CardHeader className='px-6 pt-7 pb-4 text-center sm:px-8'>
              <CardTitle className='text-2xl font-semibold tracking-tight'>{title}</CardTitle>
              {description ? (
                <CardDescription className='text-muted-foreground mt-1.5 text-sm leading-relaxed'>{description}</CardDescription>
              ) : null}
            </CardHeader>
            <CardContent className='px-6 pb-7 sm:px-8'>{children}</CardContent>
          </Card>

          {rightFooter ? <div className='mt-6 px-4 text-center'>{rightFooter}</div> : null}
        </div>
      </div>
    </div>
  );
}
