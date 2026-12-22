// 职责: 设置页的支付渠道部分：沙箱、易支付、支付宝（含手机网站支付）、微信支付（证书模式与公钥模式、H5）、Stripe、NOWPayments（加密货币），每个渠道可测试连通性。
// 关联文件:
//   frontend/src/features/commercial/admin/settings-fields.tsx
//   frontend/src/features/commercial/admin/admin-api.ts
//   internal/commercial/service_payment_config.go
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   连通性测试用的是已保存的配置，只能证明查单凭据可用；支付宝公钥、微信 APIv3 密钥/平台公钥和 Stripe whsec 只在保存时校验格式。
import type { ReactNode } from 'react';
import { useMutation } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { adminApi, type PaymentProvider } from './admin-api';
import { useAdminErrors } from './hooks';
import { SecretSetting, SwitchSetting, TextSetting } from './settings-fields';

function ChannelCard({ provider, children }: { provider: PaymentProvider; children: ReactNode }) {
  const { t } = useTranslation();
  const { describe } = useAdminErrors();
  const test = useMutation({ mutationFn: () => adminApi.testPaymentChannel(provider) });

  let result: { ok: boolean; text: string } | null = null;
  if (test.data) {
    result = test.data.ok
      ? { ok: true, text: t('commercialAdmin.settings.payment.testOk', { status: test.data.trade_status || '-' }) }
      : { ok: false, text: test.data.error || t('commercialAdmin.settings.payment.testFailed') };
  } else if (test.error) {
    const { title, detail } = describe(test.error);
    result = { ok: false, text: detail ? `${title}: ${detail}` : title };
  }

  return (
    <div className='space-y-3 rounded-lg border p-4'>
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <h4 className='text-sm font-semibold'>{t(`commercialAdmin.settings.payment.${provider}`)}</h4>
        <Button size='sm' variant='outline' disabled={test.isPending} onClick={() => test.mutate()}>
          {test.isPending ? t('commercialAdmin.common.processing') : t('commercialAdmin.settings.payment.test')}
        </Button>
      </div>
      {result && (
        <p role='status' className={`text-xs break-words ${result.ok ? 'text-emerald-600 dark:text-emerald-400' : 'text-destructive'}`}>
          {result.text}
        </p>
      )}
      <div className='grid gap-3 sm:grid-cols-2'>{children}</div>
    </div>
  );
}

export function PaymentSettings() {
  const { t } = useTranslation();
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('commercialAdmin.settings.sections.payment')}</CardTitle>
        <CardDescription>{t('commercialAdmin.settings.payment.desc')}</CardDescription>
      </CardHeader>
      <CardContent className='space-y-4'>
        <SwitchSetting k='payment.sandbox_enabled' />

        <ChannelCard provider='easypay'>
          <SwitchSetting k='payment.easypay_enabled' className='sm:col-span-2' />
          <TextSetting k='payment.easypay_base_url' placeholder='https://' />
          <TextSetting k='payment.easypay_pid' />
          <SecretSetting k='payment.easypay_key' />
          <div className='grid gap-3'>
            <SwitchSetting k='payment.easypay_alipay' />
            <SwitchSetting k='payment.easypay_wechat' />
          </div>
        </ChannelCard>

        <ChannelCard provider='alipay'>
          <SwitchSetting k='payment.alipay_enabled' className='sm:col-span-2' />
          <TextSetting k='payment.alipay_app_id' />
          <TextSetting k='payment.alipay_gateway_url' placeholder='https://' />
          <TextSetting k='payment.alipay_seller_id' className='sm:col-span-2' />
          <SecretSetting k='payment.alipay_private_key' pem />
          <SecretSetting k='payment.alipay_public_key' pem />
          <SwitchSetting k='payment.alipay_wap_enabled' className='sm:col-span-2' />
        </ChannelCard>

        <ChannelCard provider='wechat'>
          <SwitchSetting k='payment.wechat_enabled' className='sm:col-span-2' />
          <TextSetting k='payment.wechat_app_id' />
          <TextSetting k='payment.wechat_mch_id' />
          <TextSetting k='payment.wechat_serial_no' />
          <SecretSetting k='payment.wechat_apiv3_key' />
          <SecretSetting k='payment.wechat_private_key' pem className='sm:col-span-2' />
          <p className='text-muted-foreground text-xs sm:col-span-2'>{t('commercialAdmin.settings.payment.wechatModes')}</p>
          <div className='space-y-3 rounded-md border border-dashed p-3'>
            <div className='text-xs font-medium'>{t('commercialAdmin.settings.payment.wechatCertMode')}</div>
            <SecretSetting k='payment.wechat_platform_pub' pem />
          </div>
          <div className='space-y-3 rounded-md border border-dashed p-3'>
            <div className='text-xs font-medium'>{t('commercialAdmin.settings.payment.wechatKeyMode')}</div>
            <TextSetting k='payment.wechat_public_key_id' placeholder='PUB_KEY_ID_' />
            <SecretSetting k='payment.wechat_public_key' pem />
          </div>
          <SwitchSetting k='payment.wechat_h5_enabled' className='sm:col-span-2' />
        </ChannelCard>

        <ChannelCard provider='stripe'>
          <SwitchSetting k='payment.stripe_enabled' className='sm:col-span-2' />
          <SecretSetting k='payment.stripe_secret_key' />
          <SecretSetting k='payment.stripe_webhook_secret' />
        </ChannelCard>

        <ChannelCard provider='nowpayments'>
          <SwitchSetting k='payment.nowpayments_enabled' className='sm:col-span-2' />
          <SecretSetting k='payment.nowpayments_api_key' />
          <SecretSetting k='payment.nowpayments_ipn_secret' />
          <TextSetting k='payment.nowpayments_base_url' placeholder='https://api.nowpayments.io' className='sm:col-span-2' />
        </ChannelCard>
      </CardContent>
    </Card>
  );
}
