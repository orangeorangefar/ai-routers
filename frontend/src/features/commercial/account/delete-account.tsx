// 职责: 注销账户：密码确认；有余额或有效套餐时先提示申请退款，勾选放弃后才提交 confirm_forfeit；成功后清除本地登录态回到官网。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/site.ts
//   frontend/src/features/commercial/account/index.tsx
//   frontend/src/locales/en/account.json
//   frontend/src/locales/zh-CN/account.json
// 注意事项:
//   后端在 confirm_forfeit=false 且有余额或套餐时回 409 balance_remaining（带 balance_micro、active_subscription），这时要补勾选再提交。
//   第三方登录建的账号没有密码（400 password_not_set），只能先通过找回密码设置密码。
//   退款只能由客服处理：运营方配置了客服邮箱或帮助链接才提示先申请退款并给出联系方式；没配置时不提客服，不能编造。
import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useRouter } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { useAuthStore } from '@/stores/authStore';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Label } from '@/components/ui/label';
import { ConfirmDialog } from '@/components/confirm-dialog';
import { PasswordInput } from '@/components/password-input';
import { commercialAccountApi, commercialUserApi, formatUSD } from '../api';
import { apiErrorInfo, errorMessage } from '../errors';
import { useSiteInfo } from '../site';

export function DeleteAccount() {
  const { t } = useTranslation();
  const router = useRouter();
  const queryClient = useQueryClient();
  const resetAuth = useAuthStore((s) => s.auth.reset);
  const wallet = useQuery({ queryKey: ['commercial', 'wallet'], queryFn: () => commercialUserApi.getWallet() });
  const site = useSiteInfo();
  const [password, setPassword] = useState('');
  const [forfeit, setForfeit] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [error, setError] = useState('');
  // What the server reported on a 409; it wins over the wallet query, which may be stale.
  const [remaining, setRemaining] = useState<{ balance: number; plan: boolean } | null>(null);

  const balance = remaining?.balance ?? Math.max(0, wallet.data?.wallet.balance_micro ?? 0);
  const hasPlan = remaining?.plan ?? Boolean(wallet.data?.subscription);
  const mustForfeit = balance > 0 || hasPlan;

  const remove = useMutation({
    mutationFn: () => commercialAccountApi.deleteAccount({ password, confirm_forfeit: mustForfeit && forfeit }),
    onSuccess: (res) => {
      resetAuth();
      queryClient.clear();
      toast.success(
        res.forfeited_micro > 0 ? t('account.delete.doneForfeited', { amount: formatUSD(res.forfeited_micro, 2) }) : t('account.delete.done')
      );
      void router.navigate({ to: '/portal' });
    },
    onError: (err) => {
      setConfirming(false);
      const info = apiErrorInfo(err);
      if (info.code === 'balance_remaining') {
        setRemaining({ balance: Math.max(0, Number(info.body.balance_micro) || 0), plan: info.body.active_subscription === true });
        setForfeit(false);
        setError(t('account.delete.confirmForfeitFirst'));
        return;
      }
      setError(
        info.code === 'invalid_password'
          ? t('account.errors.wrongPassword')
          : info.code === 'password_not_set'
            ? t('account.delete.passwordNotSet')
            : info.code === 'owner_account'
              ? t('account.delete.ownerAccount')
              : errorMessage(t, err)
      );
    },
  });

  const contact = site.data?.support_email || site.data?.support_url;

  return (
    <div className='space-y-4' data-testid='delete-account'>
      <p className='text-muted-foreground text-sm'>{t('account.delete.description')}</p>
      {mustForfeit && (
        <Alert variant='destructive' data-testid='delete-forfeit'>
          <AlertDescription className='space-y-2'>
            <p>
              {hasPlan && balance > 0
                ? t('account.delete.balanceAndPlan', { amount: formatUSD(balance, 2) })
                : hasPlan
                  ? t('account.delete.planOnly')
                  : t('account.delete.balanceOnly', { amount: formatUSD(balance, 2) })}
            </p>
            {contact && <p>{t('account.delete.refundFirst')}</p>}
            {contact && (
              <p>
                {t('account.delete.contact')}{' '}
                {site.data?.support_email ? (
                  <a className='font-medium underline underline-offset-4' href={`mailto:${site.data.support_email}`}>
                    {site.data.support_email}
                  </a>
                ) : (
                  <a className='font-medium underline underline-offset-4' href={site.data?.support_url} target='_blank' rel='noopener noreferrer'>
                    {t('account.delete.supportLink')}
                  </a>
                )}
              </p>
            )}
          </AlertDescription>
        </Alert>
      )}
      <form
        className='space-y-4'
        noValidate
        onSubmit={(e) => {
          e.preventDefault();
          setError('');
          if (!password) {
            setError(t('account.errors.passwordRequired'));
            return;
          }
          if (mustForfeit && !forfeit) {
            setError(t('account.delete.confirmForfeitFirst'));
            return;
          }
          setConfirming(true);
        }}
      >
        <div className='space-y-2'>
          <Label htmlFor='delete-password'>{t('account.fields.password')}</Label>
          <PasswordInput
            id='delete-password'
            autoComplete='current-password'
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            className='max-w-sm'
            data-testid='delete-password'
          />
        </div>
        {mustForfeit && (
          <label className='flex items-start gap-2 text-sm'>
            <Checkbox checked={forfeit} onCheckedChange={(v) => setForfeit(v === true)} className='mt-0.5' data-testid='delete-forfeit-check' />
            {t('account.delete.forfeitCheck')}
          </label>
        )}
        {error && (
          <p role='alert' className='text-destructive text-sm' data-testid='delete-error'>
            {error}
          </p>
        )}
        <Button type='submit' variant='destructive' disabled={remove.isPending} data-testid='delete-submit'>
          {t('account.delete.submit')}
        </Button>
      </form>
      <ConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        destructive
        title={t('account.delete.confirmTitle')}
        desc={t('account.delete.confirmBody')}
        cancelBtnText={t('common.buttons.cancel')}
        confirmText={t('account.delete.confirmButton')}
        isLoading={remove.isPending}
        handleConfirm={() => remove.mutate()}
      />
    </div>
  );
}
