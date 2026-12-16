import { useState, useCallback } from 'react';
import { Link } from '@tanstack/react-router';
import { IconSettings } from '@tabler/icons-react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { BookOpen, Search, Wallet } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { SidebarTrigger, useSidebar } from '@/components/ui/sidebar';
import { Button } from '@/components/ui/button';
import { LanguageSwitch } from '@/components/language-switch';
import { ThemeSwitch } from '@/components/theme-switch';
import { PluginHeaderActions } from '@/features/plugins/components/plugin-header-actions';
import { QuotaBadges } from '@/components/quota-badges';
import { PermissionGuard } from '@/components/permission-guard';
import { useSearch } from '@/context/search-context';
import { checkProviderQuotas } from '@/features/system/data/quotas';
import { useBrandSettings } from '@/features/system/data/system';
import { commercialUserApi, formatUSD } from '@/features/commercial/api';
import { DocsLink } from '@/features/commercial/docs-link';
import { usePublicBrand } from '@/config/brand';
import { useAuthStore } from '@/stores/authStore';
import { useTenant } from '@/hooks/use-tenant';
import { BrandLogo } from './brand-logo';
import { NavModuleTabs } from './nav-module-tabs';
import { ProjectSwitcher } from './project-switcher';
import { type SidebarData } from './types';
import { toast } from 'sonner';

// The search shortcut accepts ⌘ or Ctrl (search-context.tsx); show the one this keyboard has.
const IS_APPLE_PLATFORM = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.userAgent);

export function AppHeader({ sidebarData }: { sidebarData: SidebarData }) {
  const { data: brandSettings } = useBrandSettings();
  const { displayName: commercialBrandName, brand: publicBrand } = usePublicBrand();
  const { t, i18n } = useTranslation();
  const { setOpen: setSearchOpen } = useSearch();
  const { homePath } = useTenant();
  const hasToken = Boolean(useAuthStore((s) => s.auth.accessToken));
  const [isRefreshing, setIsRefreshing] = useState(false);
  const queryClient = useQueryClient();
  const { isMobile } = useSidebar();
  const displayName = (brandSettings?.brandName && brandSettings.brandName !== 'AxonHub' ? brandSettings.brandName : '') || commercialBrandName;
  const effectiveLogo = brandSettings?.brandLogo || publicBrand.brand_logo_url;
  const showProjectSwitcher = sidebarData.activeModuleId === 'project';

  const walletQuery = useQuery({
    queryKey: ['commercial', 'wallet'],
    queryFn: () => commercialUserApi.getWallet(),
    enabled: hasToken,
    staleTime: 30_000,
    refetchInterval: 60_000,
    refetchIntervalInBackground: false,
    retry: false,
  });

  const { mutate: refreshQuotas } = useMutation({
    mutationFn: async () => {
      return checkProviderQuotas();
    },
    onSuccess: () => {
      void queryClient.refetchQueries({ queryKey: ['provider-quotas'] });
      void queryClient.invalidateQueries({ queryKey: ['channels'] });
      void queryClient.invalidateQueries({ queryKey: ['channelDisabledAPIKeys'] });
      toast.success(t('system.providerQuota.refresh.success'));
    },
    onError: (error: any) => {
      toast.error(error.message || t('system.providerQuota.refresh.failure'));
    },
  });

  const handleRefresh = useCallback(() => {
    setIsRefreshing(true);
    refreshQuotas(undefined, {
      onSettled: () => setIsRefreshing(false),
    });
  }, [refreshQuotas]);

  return (
    <header className='border-border bg-background/85 supports-[backdrop-filter]:bg-background/75 fixed top-0 z-50 w-full border-b backdrop-blur-md'>
      <div className='flex h-14 items-center justify-between px-4 sm:px-6'>
        {/* Logo + Breadcrumb Module Switcher */}
        <div className='flex min-w-0 items-center gap-2'>
          <SidebarTrigger className='-ml-1 size-8' />

          <Link to={homePath ?? '/'} className='flex items-center gap-2 transition-opacity hover:opacity-80'>
            <div className='flex size-7 shrink-0 items-center justify-center overflow-hidden rounded-md'>
              <BrandLogo brandLogo={effectiveLogo} className='size-6' />
            </div>
            <span className='text-sm leading-none font-semibold tracking-tight'>{displayName}</span>
          </Link>

          {!isMobile && (
            <>
              <span className='text-border mx-1 text-base font-light select-none'>/</span>
              <NavModuleTabs modules={sidebarData.modules} activeModuleId={sidebarData.activeModuleId} />
            </>
          )}

          {showProjectSwitcher && (
            <>
              <span className='text-border mx-0.5 text-base font-light select-none'>/</span>
              <ProjectSwitcher />
            </>
          )}
        </div>

        {/* Right Utility Controls */}
        <div className='flex items-center gap-2'>
          {!isMobile && (
            <button
              type='button'
              onClick={() => setSearchOpen(true)}
              className='border-border bg-card text-muted-foreground hover:border-foreground/25 hover:text-foreground inline-flex h-8 items-center gap-2 rounded-md border px-2.5 text-xs transition-colors'
            >
              <Search className='size-3.5' />
              <span className='hidden xl:inline'>{t('command.searchShort')}</span>
              <kbd className='bg-muted text-muted-foreground rounded px-1.5 py-0.5 font-mono text-[10px]'>{IS_APPLE_PLATFORM ? '⌘K' : 'Ctrl K'}</kbd>
            </button>
          )}

          {walletQuery.data?.wallet && (
            <Link
              to='/billing'
              className='border-border bg-card hover:border-foreground/25 inline-flex h-8 items-center gap-1.5 rounded-md border px-2.5 text-xs font-medium transition-colors'
              title={t('commercial.billing.cards.availableBalance')}
            >
              <Wallet className='text-muted-foreground size-3.5' />
              <span className='font-mono tabular-nums'>{formatUSD(walletQuery.data.wallet.available_micro, 2)}</span>
              {walletQuery.data.subscription && (
                <span
                  className='size-1.5 rounded-full bg-emerald-500'
                  title={
                    (i18n.language.startsWith('zh') ? walletQuery.data.subscription.plan_name_zh : walletQuery.data.subscription.plan_name_en) ||
                    walletQuery.data.subscription.plan_slug
                  }
                />
              )}
            </Link>
          )}

          <PermissionGuard requiredSystemScope='read_channels'>
            <QuotaBadges onRefresh={handleRefresh} isRefreshing={isRefreshing} />
          </PermissionGuard>

          <PluginHeaderActions isMobile={isMobile} />

          {!isMobile && (
            <>
              <Button
                asChild
                variant='ghost'
                size='sm'
                className='text-muted-foreground hover:text-foreground h-8 gap-1.5 px-2.5 text-xs'
                aria-label={t('commercial.portal.viewDocs')}
              >
                <DocsLink>
                  <BookOpen className='size-3.5' />
                  <span className='hidden xl:inline'>{t('commercial.portal.viewDocs')}</span>
                </DocsLink>
              </Button>
              <PermissionGuard requiredSystemScope='read_settings'>
                <Button asChild variant='ghost' size='icon' className='size-8' aria-label={t('sidebar.items.system')}>
                  <Link to='/system'>
                    <IconSettings className='h-4 w-4' />
                  </Link>
                </Button>
              </PermissionGuard>
              <LanguageSwitch />
              <ThemeSwitch />
            </>
          )}
        </div>
      </div>
    </header>
  );
}
