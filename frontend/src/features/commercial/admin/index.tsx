// 职责: 商业运营后台外壳 (/commercial)：仅系统 Owner 可见，按 ?tab= 切换概览、订单、用户、套餐、按次价格、兑换码、公告、法律文档、审计、审核与设置。
// 关联文件:
//   frontend/src/routes/_authenticated/commercial/index.tsx
//   frontend/src/features/commercial/admin/utils.ts
//   frontend/src/features/commercial/admin/hooks.ts
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   后端 /admin/commercial/manage/* 只认系统 Owner；非 Owner 只显示无权限卡片，不发管理请求。
//   各标签页是独立组件，Radix 只挂载当前页，切到哪页才请求哪页的数据。
import { getRouteApi, Link } from '@tanstack/react-router';
import { RefreshCw, ShieldAlert } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { useAuthStore } from '@/stores/authStore';
import { Header } from '@/components/layout/header';
import { Main } from '@/components/layout/main';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { AnnouncementsTab } from './announcements-tab';
import { AuditTab } from './audit-tab';
import { CallPricesTab } from './call-prices-tab';
import { useRefreshAdmin } from './hooks';
import { LegalTab } from './legal-tab';
import { ModerationTab } from './moderation-tab';
import { OrdersTab } from './orders-tab';
import { OverviewTab } from './overview-tab';
import { PlansTab } from './plans-tab';
import { RedeemTab } from './redeem-tab';
import { SettingsTab } from './settings-tab';
import { ADMIN_TABS, isAdminTab, type AdminTab } from './utils';
import { WalletsTab } from './wallets-tab';

const route = getRouteApi('/_authenticated/commercial/');

// The tab strip scrolls sideways on phones: bring the active tab into view, including on a ?tab= deep link.
const revealTab = (el: HTMLElement | null) => el?.scrollIntoView({ block: 'nearest', inline: 'nearest' });

export default function CommercialAdminConsole() {
  const { t } = useTranslation();
  const tab = route.useSearch().tab ?? 'overview';
  const navigate = route.useNavigate();
  const onTabChange = (next: AdminTab) => void navigate({ search: next === 'overview' ? {} : { tab: next }, replace: true });
  const isOwner = Boolean(useAuthStore((s) => s.auth.user?.isOwner));
  const refresh = useRefreshAdmin();

  if (!isOwner) {
    return (
      <>
        <Header fixed />
        <Main>
          <Card className='mx-auto mt-12 max-w-lg text-center'>
            <CardHeader>
              <div className='bg-destructive/10 text-destructive mx-auto mb-2 flex size-12 items-center justify-center rounded-full'>
                <ShieldAlert className='size-6' />
              </div>
              <CardTitle>{t('commercialAdmin.forbiddenTitle')}</CardTitle>
              <CardDescription>{t('commercialAdmin.forbiddenDesc')}</CardDescription>
            </CardHeader>
            <CardContent>
              <Button asChild>
                <Link to='/billing'>{t('commercialAdmin.backToBilling')}</Link>
              </Button>
            </CardContent>
          </Card>
        </Main>
      </>
    );
  }

  return (
    <>
      <Header fixed />
      <Main>
        <div className='mb-6 flex flex-wrap items-center justify-between gap-3'>
          <div className='min-w-0'>
            <h1 className='text-2xl font-bold tracking-tight'>{t('commercialAdmin.title')}</h1>
            <p className='text-muted-foreground text-sm'>{t('commercialAdmin.subtitle')}</p>
          </div>
          <Button variant='outline' size='sm' className='gap-1.5' onClick={refresh}>
            <RefreshCw className='size-3.5' />
            {t('commercialAdmin.common.refresh')}
          </Button>
        </div>

        <Tabs value={tab} onValueChange={(v) => isAdminTab(v) && onTabChange(v)} className='gap-6'>
          <div className='-mx-4 overflow-x-auto px-4 pb-1'>
            <TabsList>
              {ADMIN_TABS.map((key) => (
                <TabsTrigger key={key} value={key} ref={key === tab ? revealTab : undefined} data-testid={`commercial-tab-${key}`}>
                  {t(`commercialAdmin.tabs.${key}`)}
                </TabsTrigger>
              ))}
            </TabsList>
          </div>
          <TabsContent value='overview'>
            <OverviewTab />
          </TabsContent>
          <TabsContent value='orders'>
            <OrdersTab />
          </TabsContent>
          <TabsContent value='wallets'>
            <WalletsTab />
          </TabsContent>
          <TabsContent value='plans'>
            <PlansTab />
          </TabsContent>
          <TabsContent value='call-prices'>
            <CallPricesTab />
          </TabsContent>
          <TabsContent value='redeem'>
            <RedeemTab />
          </TabsContent>
          <TabsContent value='announcements'>
            <AnnouncementsTab />
          </TabsContent>
          <TabsContent value='legal'>
            <LegalTab />
          </TabsContent>
          <TabsContent value='audit'>
            <AuditTab />
          </TabsContent>
          <TabsContent value='moderation'>
            <ModerationTab onOpenSettings={() => onTabChange('settings')} />
          </TabsContent>
          <TabsContent value='settings'>
            <SettingsTab />
          </TabsContent>
        </Tabs>
      </Main>
    </>
  );
}
