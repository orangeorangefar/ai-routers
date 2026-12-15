// 职责: 公开法律文档页（/terms、/privacy、/refund、/acceptable-use）：按界面语言读取运营方发布的文档，安全渲染 Markdown，显示版本与生效日期。
// 关联文件:
//   frontend/src/features/commercial/legal/use-legal-doc.ts
//   frontend/src/features/commercial/safe-markdown.tsx
//   frontend/src/features/commercial/site.ts
//   frontend/src/routes/terms.tsx
//   frontend/src/config/brand.ts
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   文档未发布时后端回 404：只提示尚未发布，不能用本地写死的条款文本或客服邮箱顶替。
import { Link } from '@tanstack/react-router';
import { ArrowLeft } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { Button } from '@/components/ui/button';
import { Skeleton } from '@/components/ui/skeleton';
import { LanguageSwitch } from '@/components/language-switch';
import { ThemeSwitch } from '@/components/theme-switch';
import { BrandLogo } from '@/components/layout/brand-logo';
import { usePublicBrand } from '@/config/brand';
import type { LegalSlug } from '../api';
import { formatDate } from '../dates';
import { apiErrorInfo, errorMessage } from '../errors';
import { SafeMarkdown } from '../safe-markdown';
import { useSiteInfo } from '../site';
import { useLegalDoc } from './use-legal-doc';

const DOCS = [
  { slug: 'terms', to: '/terms', title: 'commercial.legal.termsTitle' },
  { slug: 'privacy', to: '/privacy', title: 'commercial.legal.privacyTitle' },
  { slug: 'refund', to: '/refund', title: 'commercial.legal.refundTitle' },
  { slug: 'acceptable_use', to: '/acceptable-use', title: 'commercial.legal.acceptableUseTitle' },
] as const;

export function LegalDocumentPage({ slug }: { slug: LegalSlug }) {
  const { t, i18n } = useTranslation();
  const { brand, displayName } = usePublicBrand();
  const doc = useLegalDoc(slug);
  const site = useSiteInfo();
  const entry = DOCS.find((d) => d.slug === slug) ?? DOCS[0];
  const notFound = doc.isError && apiErrorInfo(doc.error).status === 404;
  const supportEmail = site.data?.support_email;
  const supportUrl = site.data?.support_url;

  return (
    <div className='bg-background text-foreground min-h-screen antialiased'>
      <header className='border-border bg-background/85 sticky top-0 z-40 border-b backdrop-blur-md'>
        <div className='mx-auto flex h-16 max-w-4xl items-center justify-between gap-2 px-4 sm:px-6'>
          <Link to='/portal' className='flex min-w-0 items-center gap-2.5 transition-opacity hover:opacity-80'>
            <BrandLogo brandLogo={brand.brand_logo_url} className='size-7 shrink-0' />
            <span className='truncate text-[15px] font-semibold tracking-tight'>{displayName}</span>
          </Link>
          <div className='flex shrink-0 items-center gap-1.5 sm:gap-2'>
            <LanguageSwitch />
            <ThemeSwitch />
            <Button asChild variant='outline' size='sm' className='h-8 gap-1.5 text-xs'>
              <Link to='/portal' aria-label={t('commercial.legal.backToPortal')}>
                <ArrowLeft className='size-3.5' />
                <span className='hidden sm:inline'>{t('commercial.legal.backToPortal')}</span>
              </Link>
            </Button>
          </div>
        </div>
      </header>

      <main className='mx-auto max-w-3xl px-4 py-12 sm:px-6 sm:py-16'>
        <div className='border-border border-b pb-6'>
          <div className='text-muted-foreground font-mono text-xs tracking-wider uppercase'>{t('commercial.legal.eyebrow')}</div>
          <h1 className='mt-2 text-3xl font-semibold tracking-tight sm:text-4xl'>{doc.data?.title || t(entry.title)}</h1>
          {doc.data && (
            <p className='text-muted-foreground mt-2 text-sm' data-testid='legal-meta'>
              {t('commercial.legal.meta', { version: doc.data.version, date: formatDate(doc.data.updated_at, i18n.language) })}
            </p>
          )}
        </div>

        <div className='mt-8' data-testid='legal-body'>
          {doc.isPending ? (
            <div className='space-y-3'>
              {[0, 1, 2, 3, 4, 5].map((i) => (
                <Skeleton key={i} className={cn('h-4', i % 3 === 2 ? 'w-2/3' : 'w-full')} />
              ))}
            </div>
          ) : notFound ? (
            <div className='border-border bg-card rounded-xl border p-6 text-sm'>
              <p>{t('commercial.legal.notPublished')}</p>
              {(supportEmail || supportUrl) && (
                <p className='text-muted-foreground mt-2'>
                  {t('commercial.legal.contactSupport')}{' '}
                  {supportEmail ? (
                    <a href={`mailto:${supportEmail}`} className='text-foreground font-medium underline underline-offset-4'>
                      {supportEmail}
                    </a>
                  ) : (
                    <a href={supportUrl} target='_blank' rel='noopener noreferrer' className='text-foreground font-medium underline underline-offset-4'>
                      {t('commercial.portal.footer.help')}
                    </a>
                  )}
                </p>
              )}
            </div>
          ) : doc.isError ? (
            <div className='border-border bg-card rounded-xl border p-6 text-sm'>
              <p className='text-destructive'>{t('commercial.legal.loadFailed', { message: errorMessage(t, doc.error) })}</p>
              <Button variant='outline' size='sm' className='mt-3' onClick={() => void doc.refetch()}>
                {t('common.buttons.retry')}
              </Button>
            </div>
          ) : (
            <SafeMarkdown text={doc.data.body_markdown} />
          )}
        </div>

        <nav className='border-border mt-12 flex flex-wrap gap-x-5 gap-y-2 border-t pt-6 text-xs'>
          {DOCS.map((d) => (
            <Link
              key={d.slug}
              to={d.to}
              className={cn(
                'underline-offset-4 hover:underline',
                d.slug === slug ? 'text-foreground font-medium' : 'text-muted-foreground hover:text-foreground'
              )}
            >
              {t(d.title)}
            </Link>
          ))}
        </nav>
      </main>
    </div>
  );
}
