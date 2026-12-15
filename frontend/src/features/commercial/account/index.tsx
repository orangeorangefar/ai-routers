// 职责: 账户与安全页 (/account)：两步验证、退出所有设备、导出个人数据、注销账户。
// 关联文件:
//   frontend/src/features/commercial/account/mfa-section.tsx
//   frontend/src/features/commercial/account/delete-account.tsx
//   frontend/src/features/commercial/api.ts
//   frontend/src/routes/_authenticated/account/index.tsx
//   frontend/src/components/layout/nav-user.tsx
//   frontend/src/locales/en/account.json
//   frontend/src/locales/zh-CN/account.json
// 注意事项:
//   退出所有设备会吊销当前会话在内的全部令牌，成功后必须清掉本地令牌再去登录页。
//   数据导出每小时最多 5 次，超出回 429 并带 Retry-After。
//   系统 Owner 不能自助注销（后端回 400 owner_account），注销区只说明这一点，不给密码框。
import type { ReactNode } from 'react';
import { useState } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useRouter } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { useAuthStore } from '@/stores/authStore';
import { Header } from '@/components/layout/header';
import { Main } from '@/components/layout/main';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { ConfirmDialog } from '@/components/confirm-dialog';
import { commercialAccountApi } from '../api';
import { errorMessage } from '../errors';
import { DeleteAccount } from './delete-account';
import { downloadText } from './download';
import { MfaSection } from './mfa-section';

function Section({ title, description, children, danger }: { title: string; description: string; children: ReactNode; danger?: boolean }) {
  return (
    <Card className={danger ? 'border-destructive/40' : undefined}>
      <CardHeader>
        <CardTitle className={danger ? 'text-destructive' : undefined}>{title}</CardTitle>
        <CardDescription>{description}</CardDescription>
      </CardHeader>
      <CardContent>{children}</CardContent>
    </Card>
  );
}

export default function AccountPage() {
  const { t } = useTranslation();
  const router = useRouter();
  const queryClient = useQueryClient();
  const resetAuth = useAuthStore((s) => s.auth.reset);
  const isOwner = useAuthStore((s) => s.auth.user?.isOwner) === true;
  const [confirmLogout, setConfirmLogout] = useState(false);

  const logoutAll = useMutation({
    mutationFn: () => commercialAccountApi.logoutAllSessions(),
    onSuccess: () => {
      resetAuth();
      queryClient.clear();
      toast.success(t('account.sessions.done'));
      void router.navigate({ to: '/sign-in' });
    },
    onError: (err) => {
      setConfirmLogout(false);
      toast.error(errorMessage(t, err));
    },
  });

  const exportData = useMutation({
    mutationFn: () => commercialAccountApi.exportData(),
    onSuccess: (data) => {
      downloadText(`account-export-${new Date().toISOString().slice(0, 10)}.json`, JSON.stringify(data, null, 2), 'application/json');
      toast.success(t('account.export.done'));
    },
    onError: (err) => toast.error(errorMessage(t, err)),
  });

  return (
    <>
      <Header fixed />
      <Main>
        <div className='mx-auto max-w-3xl space-y-6'>
          <div>
            <h1 className='text-2xl font-semibold tracking-tight'>{t('account.title')}</h1>
            <p className='text-muted-foreground mt-0.5 text-sm'>{t('account.subtitle')}</p>
          </div>

          <Section title={t('account.mfa.title')} description={t('account.mfa.description')}>
            <MfaSection />
          </Section>

          <Section title={t('account.sessions.title')} description={t('account.sessions.description')}>
            <Button variant='outline' onClick={() => setConfirmLogout(true)} data-testid='logout-all'>
              {t('account.sessions.logoutAll')}
            </Button>
            <ConfirmDialog
              open={confirmLogout}
              onOpenChange={setConfirmLogout}
              title={t('account.sessions.confirmTitle')}
              desc={t('account.sessions.confirmBody')}
              cancelBtnText={t('common.buttons.cancel')}
              confirmText={t('account.sessions.logoutAll')}
              isLoading={logoutAll.isPending}
              handleConfirm={() => logoutAll.mutate()}
            />
          </Section>

          <Section title={t('account.export.title')} description={t('account.export.description')}>
            <div className='flex flex-wrap items-center gap-3'>
              <Button variant='outline' disabled={exportData.isPending} onClick={() => exportData.mutate()} data-testid='export-data'>
                {exportData.isPending ? t('account.export.working') : t('account.export.button')}
              </Button>
              <span className='text-muted-foreground text-xs'>{t('account.export.limit')}</span>
            </div>
          </Section>

          <Section danger title={t('account.delete.title')} description={t('account.delete.subtitle')}>
            {isOwner ? <p className='text-muted-foreground text-sm'>{t('account.delete.ownerAccount')}</p> : <DeleteAccount />}
          </Section>
        </div>
      </Main>
    </>
  );
}
