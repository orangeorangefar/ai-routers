// 职责: 实现公开双语服务条款 (/terms) 与隐私政策 (/privacy) 页面，消除注册页条款链接 404 并保持 Vercel 视觉统一。
// 关联文件:
//   frontend/src/routes/terms.tsx
//   frontend/src/routes/privacy.tsx
//   frontend/src/config/brand.ts
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json

import { Link } from '@tanstack/react-router';
import { ArrowLeft } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { LanguageSwitch } from '@/components/language-switch';
import { ThemeSwitch } from '@/components/theme-switch';
import { BrandLogo } from '@/components/layout/brand-logo';
import { usePublicBrand } from '@/config/brand';

interface LegalDocumentPageProps {
  kind: 'terms' | 'privacy';
}

export function LegalDocumentPage({ kind }: LegalDocumentPageProps) {
  const { t } = useTranslation();
  const { brand, displayName } = usePublicBrand();
  const isTerms = kind === 'terms';
  const supportEmail = brand.support_email || 'support@airouters.dev';

  const sections = isTerms
    ? [
        {
          title: t('commercial.legal.terms.s1Title'),
          body: t('commercial.legal.terms.s1Body', { brand: displayName }),
        },
        {
          title: t('commercial.legal.terms.s2Title'),
          body: t('commercial.legal.terms.s2Body', { brand: displayName }),
        },
        {
          title: t('commercial.legal.terms.s3Title'),
          body: t('commercial.legal.terms.s3Body', { brand: displayName }),
        },
        {
          title: t('commercial.legal.terms.s4Title'),
          body: t('commercial.legal.terms.s4Body', { brand: displayName, email: supportEmail }),
        },
      ]
    : [
        {
          title: t('commercial.legal.privacy.s1Title'),
          body: t('commercial.legal.privacy.s1Body', { brand: displayName }),
        },
        {
          title: t('commercial.legal.privacy.s2Title'),
          body: t('commercial.legal.privacy.s2Body', { brand: displayName }),
        },
        {
          title: t('commercial.legal.privacy.s3Title'),
          body: t('commercial.legal.privacy.s3Body', { brand: displayName }),
        },
        {
          title: t('commercial.legal.privacy.s4Title'),
          body: t('commercial.legal.privacy.s4Body', { brand: displayName, email: supportEmail }),
        },
      ];

  return (
    <div className='bg-background text-foreground min-h-screen antialiased'>
      <header className='border-border bg-background/85 sticky top-0 z-40 border-b backdrop-blur-md'>
        <div className='mx-auto flex h-16 max-w-4xl items-center justify-between px-4 sm:px-6'>
          <Link to='/portal' className='flex items-center gap-2.5 transition-opacity hover:opacity-80'>
            <BrandLogo brandLogo={brand.brand_logo_url} className='size-7' />
            <span className='text-[15px] font-semibold tracking-tight'>{displayName}</span>
          </Link>
          <div className='flex items-center gap-2'>
            <LanguageSwitch />
            <ThemeSwitch />
            <Link to='/portal'>
              <Button variant='outline' size='sm' className='h-8 gap-1.5 text-xs'>
                <ArrowLeft className='size-3.5' />
                {t('commercial.legal.backToPortal')}
              </Button>
            </Link>
          </div>
        </div>
      </header>

      <main className='mx-auto max-w-3xl px-4 py-12 sm:px-6 sm:py-16'>
        <div className='border-border border-b pb-6'>
          <div className='text-muted-foreground font-mono text-xs uppercase tracking-wider'>
            {isTerms ? t('commercial.legal.termsEyebrow') : t('commercial.legal.privacyEyebrow')}
          </div>
          <h1 className='mt-2 text-3xl font-semibold tracking-tight sm:text-4xl'>
            {isTerms ? t('commercial.legal.termsTitle') : t('commercial.legal.privacyTitle')}
          </h1>
          <p className='text-muted-foreground mt-2 text-sm'>
            {t('commercial.legal.effectiveNote', { brand: displayName })}
          </p>
        </div>

        <div className='mt-8 space-y-6'>
          {sections.map((section, idx) => (
            <section key={section.title} className='border-border bg-card rounded-xl border p-6'>
              <div className='text-muted-foreground font-mono text-xs'>0{idx + 1}</div>
              <h2 className='mt-1 text-lg font-semibold tracking-tight'>{section.title}</h2>
              <p className='text-muted-foreground mt-2 text-sm leading-7'>{section.body}</p>
            </section>
          ))}
        </div>

        <div className='border-border mt-10 flex flex-wrap items-center justify-between gap-4 border-t pt-6 text-xs'>
          <div className='flex items-center gap-4'>
            <Link to='/terms' className='text-muted-foreground hover:text-foreground underline underline-offset-4'>
              {t('commercial.legal.termsTitle')}
            </Link>
            <Link to='/privacy' className='text-muted-foreground hover:text-foreground underline underline-offset-4'>
              {t('commercial.legal.privacyTitle')}
            </Link>
          </div>
          <Link to='/sign-up'>
            <Button size='sm' variant='outline' className='h-8 text-xs'>
              {t('commercial.legal.backToSignUp')}
            </Button>
          </Link>
        </div>
      </main>
    </div>
  );
}
