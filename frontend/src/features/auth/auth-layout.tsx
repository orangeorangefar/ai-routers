import { Link } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { BrandLogo } from '@/components/layout/brand-logo';
import { LanguageSwitch } from '@/components/language-switch';
import { ThemeSwitch } from '@/components/theme-switch';
import { usePublicBrand } from '@/config/brand';
import './sign-in/login-styles.css';

interface Props {
  children: React.ReactNode;
}

export default function AuthLayout({ children }: Props) {
  const { t } = useTranslation();
  const { displayName, brand } = usePublicBrand();
  return (
    <div className='bg-background text-foreground relative min-h-screen antialiased'>
      {/* Sticky 64px Vercel-style Auth Navbar */}
      <nav className='border-border bg-background/85 fixed top-0 right-0 left-0 z-50 border-b backdrop-blur-md'>
        <div className='mx-auto flex h-16 max-w-[1360px] items-center justify-between px-4 sm:px-6'>
          <Link to='/portal' className='flex items-center gap-2.5 transition-opacity hover:opacity-80'>
            <BrandLogo brandLogo={brand.brand_logo_url} className='size-7' />
            <span className='text-[15px] font-semibold tracking-tight'>{displayName}</span>
          </Link>

          <div className='flex items-center gap-2'>
            <Link
              to='/portal'
              className='border-border bg-card text-foreground hover:bg-secondary rounded-md border px-3 py-1.5 text-xs font-medium transition-colors'
            >
              {t('commercial.auth.explorePortal')}
            </Link>
            <LanguageSwitch />
            <ThemeSwitch />
          </div>
        </div>
      </nav>

      {/* Main Content Area */}
      <main className='relative z-10 min-h-screen pt-16'>{children}</main>
    </div>
  );
}
