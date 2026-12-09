// 职责: 实现 Vercel 风格双语 404 未找到页面，按登录态安全展示门户或控制台入口，无上游品牌泄露。
// 关联文件:
//   frontend/src/config/brand.ts
//   frontend/src/stores/authStore.ts
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json

import { Link, useRouter } from '@tanstack/react-router';
import { ArrowLeft, Compass, Home, LogIn } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { BrandLogo } from '@/components/layout/brand-logo';
import { usePublicBrand } from '@/config/brand';
import { useAuthStore } from '@/stores/authStore';

export default function NotFoundError() {
  const { t } = useTranslation();
  const { history } = useRouter();
  const { brand, displayName } = usePublicBrand();
  const hasToken = Boolean(useAuthStore((s) => s.auth.accessToken));

  return (
    <div className='bg-background text-foreground flex min-h-svh flex-col items-center justify-center px-4 py-16 antialiased'>
      <div className='border-border bg-card w-full max-w-md rounded-xl border p-8 text-center shadow-xs'>
        <div className='mx-auto mb-5 flex items-center justify-center gap-2'>
          <BrandLogo brandLogo={brand.brand_logo_url} className='size-6' />
          <span className='text-sm font-semibold tracking-tight'>{displayName}</span>
        </div>

        <div className='text-muted-foreground font-mono text-xs tracking-widest uppercase'>ERROR 404</div>
        <h1 className='mt-2 text-2xl font-semibold tracking-tight'>{t('commercial.errors.notFoundTitle')}</h1>
        <p className='text-muted-foreground mt-2 text-sm leading-6'>{t('commercial.errors.notFoundSubtitle')}</p>

        <div className='mt-7 flex flex-col gap-2.5 sm:flex-row sm:justify-center'>
          <Button variant='outline' size='sm' className='gap-1.5' onClick={() => history.go(-1)}>
            <ArrowLeft className='size-3.5' />
            {t('commercial.errors.goBack')}
          </Button>
          {hasToken ? (
            <Link to='/billing'>
              <Button size='sm' className='w-full gap-1.5 sm:w-auto'>
                <Home className='size-3.5' />
                {t('commercial.errors.goConsole')}
              </Button>
            </Link>
          ) : (
            <>
              <Link to='/portal'>
                <Button size='sm' className='w-full gap-1.5 sm:w-auto'>
                  <Compass className='size-3.5' />
                  {t('commercial.errors.goPortal')}
                </Button>
              </Link>
              <Link to='/sign-in'>
                <Button variant='outline' size='sm' className='w-full gap-1.5 sm:w-auto'>
                  <LogIn className='size-3.5' />
                  {t('commercial.errors.signIn')}
                </Button>
              </Link>
            </>
          )}
        </div>
      </div>
    </div>
  );
}
