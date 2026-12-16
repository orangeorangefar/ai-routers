// 职责: 运营设置：品牌与站点、注册与账号、SMTP（含测试邮件）、Turnstile、计费、邀请返利、支付渠道、告警与内容审核，整体保存并高亮 400 指出的字段。
// 关联文件:
//   frontend/src/features/commercial/admin/utils.ts
//   frontend/src/features/commercial/admin/settings-fields.tsx
//   frontend/src/features/commercial/admin/settings-payment.tsx
//   internal/commercial/service_settings.go
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   PUT 整体替换：表单之外的字段从 GET 结果原样带回（formToSettings），locked_by_server 里的字段只读。
//   查询数据换新时用渲染期比对重设表单；TanStack Query 的结构共享保证内容不变时引用不变，不会冲掉未保存的修改。
//   有未保存的修改时，切换后台标签页（改 ?tab= 的跳转）、离开页面或刷新前要先确认。
import { Fragment, useState, type ReactNode } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { LeaveGuard } from '@/components/leave-guard';
import { adminApi, type AdminSettings } from './admin-api';
import { useAdminErrors } from './hooks';
import { QueryBlock } from './shared';
import { SettingsContext, settingId, type SettingsState } from './settings-context';
import { SecretSetting, SelectSetting, SwitchSetting, TextSetting } from './settings-fields';
import { PaymentSettings } from './settings-payment';
import {
  MODERATION_MAX_BYTES,
  MODERATION_MAX_RULES,
  errorInfo,
  formToSettings,
  moderationStats,
  settingsErrorField,
  settingsToForm,
  type SettingsForm,
} from './utils';

const SETTINGS_KEY = ['commercial-admin', 'settings'];

const ALERT_GROUPS: Record<string, string[]> = {
  billing: ['wallet_negative', 'model_not_priced', 'unpriced_usage', 'billing_currency_unsupported', 'billing_unavailable', 'settlement_failed', 'rate_limiter_unavailable', 'charge_exceeded_cap'],
  payment: [
    'payment_settle_failed',
    'payment_query_failed',
    'payment_callback_rejected',
    'payment_callback_missed',
    'payment_refund_failed',
    'payment_refund_conflict',
    'payment_refund_unmatched',
    'payment_dispute',
    'payment_for_closed_account',
  ],
  accounts: ['account_cleanup_failed', 'captcha_unavailable', 'email_delivery_failed', 'legal_acceptance_failed', 'session_revoke_failed', 'session_revocations_stale'],
  system: ['settings_decrypt_failed', 'channel_credentials', 'moderation_hit'],
};

function Section({ title, description, children }: { title: string; description?: ReactNode; children: ReactNode }) {
  return (
    <Card>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
        {description && <CardDescription>{description}</CardDescription>}
      </CardHeader>
      <CardContent className='grid gap-4 sm:grid-cols-2'>{children}</CardContent>
    </Card>
  );
}

export function SettingsTab() {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const { describe } = useAdminErrors();
  // A focus refetch that brought back another Owner's save would overwrite unsaved edits.
  const settings = useQuery({ queryKey: SETTINGS_KEY, queryFn: () => adminApi.getSettings(), refetchOnWindowFocus: false });

  const [seed, setSeed] = useState<AdminSettings | undefined>(undefined);
  const [form, setForm] = useState<SettingsForm>({});
  const [error, setError] = useState<SettingsState['error']>(null);
  if (settings.data !== seed) {
    setSeed(settings.data);
    if (settings.data) setForm(settingsToForm(settings.data));
  }

  const set = (key: string, value: string | boolean) => {
    setForm((f) => ({ ...f, [key]: value }));
    if (error?.key === key) setError(null);
  };

  const focus = (key: string) => {
    const el = document.getElementById(settingId(key));
    el?.scrollIntoView({ block: 'center', behavior: 'smooth' });
    el?.focus({ preventScroll: true });
  };

  const save = useMutation({
    mutationFn: () => {
      if (!seed) throw new Error('settings not loaded');
      const out = formToSettings(form, seed);
      if ('invalid' in out) throw Object.assign(new Error('invalid number'), { field: out.invalid });
      return adminApi.updateSettings(out.payload);
    },
    onSuccess: (saved) => {
      setError(null);
      queryClient.setQueryData(SETTINGS_KEY, saved);
      void queryClient.invalidateQueries({ queryKey: ['commercial'] });
      toast.success(t('commercialAdmin.settings.saved'));
    },
    onError: (e) => {
      const local = (e as { field?: string }).field;
      if (local) {
        setError({ key: local, text: t('commercialAdmin.settings.invalidNumber') });
        toast.error(t('commercialAdmin.settings.invalidNumber'));
        focus(local);
        return;
      }
      const info = errorInfo(e);
      const { title, detail } = describe(e);
      const key = info.status === 400 ? settingsErrorField(info.body) : null;
      setError({ key, text: detail });
      toast.error(title, { description: detail });
      if (key) focus(key);
    },
  });

  const testEmail = useMutation({
    mutationFn: (to: string) => adminApi.testSmtp(to),
    onSuccess: (out) => toast.success(t('commercialAdmin.settings.smtpTestSent', { to: out.to })),
    onError: (e) => {
      const { title, detail } = describe(e);
      toast.error(title, { description: detail });
    },
  });
  const [testTo, setTestTo] = useState('');

  const dirty = seed ? JSON.stringify(settingsToForm(seed)) !== JSON.stringify(form) : false;
  const keywords = typeof form.moderation_keywords === 'string' ? form.moderation_keywords : '';
  const stats = moderationStats(keywords);
  const overLimit = stats.rules > MODERATION_MAX_RULES || stats.bytes > MODERATION_MAX_BYTES;
  const state: SettingsState = { form, set, error, locked: new Set(seed?.locked_by_server ?? []) };

  return (
    <QueryBlock query={settings} count={seed ? 1 : 0} empty={t('commercialAdmin.common.noData')}>
      <SettingsContext value={state}>
        <div className='space-y-6'>
          <p className='border-border bg-muted/50 text-muted-foreground rounded-md border px-3 py-2 text-xs'>
            {t('commercialAdmin.settings.dbOverridesNotice')}
          </p>
          {error && !error.key && error.text && (
            <p role='alert' className='text-destructive text-sm break-words'>
              {error.text}
            </p>
          )}

          <Section title={t('commercialAdmin.settings.sections.brand')} description={t('commercialAdmin.settings.sectionDesc.brand')}>
            <TextSetting k='brand_name' />
            <TextSetting k='brand_name_zh' />
            <TextSetting k='brand_tagline' />
            <TextSetting k='brand_tagline_zh' />
            <TextSetting k='brand_description' multiline />
            <TextSetting k='brand_description_zh' multiline />
            <TextSetting k='brand_logo_url' placeholder='https://' />
            <TextSetting k='docs_url' placeholder='https://' />
            <TextSetting k='public_api_base_url' placeholder='https://api.example.com' />
            <TextSetting k='public_web_base_url' placeholder='https://example.com' />
            <TextSetting k='support_email' />
            <TextSetting k='support_url' placeholder='https://' />
            <TextSetting k='icp_number' />
            <TextSetting k='police_record_number' />
            <TextSetting k='police_record_url' placeholder='https://' className='sm:col-span-2' />
          </Section>

          <Section title={t('commercialAdmin.settings.sections.accounts')}>
            <SwitchSetting k='allow_self_registration' />
            <SelectSetting k='registration_mode' options={['open', 'invite_only', 'closed']} fallback='open' />
            <SwitchSetting k='email_verification_required' className='sm:col-span-2' />
            <TextSetting k='welcome_credit_micro_usd' numeric />
            <TextSetting k='new_account_days' numeric />
            <TextSetting k='new_account_max_topup_micro' numeric />
          </Section>

          <Section title={t('commercialAdmin.settings.sections.smtp')} description={t('commercialAdmin.settings.sectionDesc.smtp')}>
            <TextSetting k='smtp_host' placeholder='smtp.example.com' />
            <TextSetting k='smtp_port' numeric />
            <SelectSetting k='smtp_tls_mode' options={['starttls', 'tls', 'none']} fallback='starttls' />
            <TextSetting k='smtp_from' />
            <TextSetting k='smtp_username' />
            <SecretSetting k='smtp_password' />
            <div className='space-y-1.5 rounded-md border border-dashed p-3 sm:col-span-2'>
              <Label htmlFor='smtp-test-to'>{t('commercialAdmin.settings.smtpTestTo')}</Label>
              <div className='flex flex-wrap gap-2'>
                <Input
                  id='smtp-test-to'
                  type='email'
                  className='min-w-0 flex-1 sm:max-w-xs'
                  value={testTo}
                  placeholder={t('commercialAdmin.settings.smtpTestPlaceholder')}
                  onChange={(e) => setTestTo(e.target.value)}
                />
                <Button variant='outline' disabled={testEmail.isPending} onClick={() => testEmail.mutate(testTo.trim())}>
                  {testEmail.isPending ? t('commercialAdmin.common.processing') : t('commercialAdmin.settings.smtpTest')}
                </Button>
              </div>
              <p className='text-muted-foreground text-xs'>{t('commercialAdmin.settings.savedConfigHint')}</p>
            </div>
          </Section>

          <Section title={t('commercialAdmin.settings.sections.turnstile')} description={t('commercialAdmin.settings.sectionDesc.turnstile')}>
            <TextSetting k='turnstile_site_key' />
            <SecretSetting k='turnstile_secret_key' />
          </Section>

          <Section title={t('commercialAdmin.settings.sections.billing')}>
            <SwitchSetting k='enforce_billing' />
            <SwitchSetting k='enforce_for_owners' />
            <SwitchSetting k='allow_unpriced_models' />
            <SelectSetting k='default_currency' options={['CNY', 'USD']} fallback='CNY' />
            <TextSetting k='sell_price_multiplier' numeric />
            <TextSetting k='cny_per_usd' numeric />
            <TextSetting k='fallback_per_1k_micro_usd' numeric />
            <TextSetting k='min_reserve_micro_usd' numeric />
            <TextSetting k='default_max_output_tokens' numeric />
            <TextSetting k='max_inflight_per_user' numeric />
            <TextSetting k='default_rpm_per_user' numeric />
            <TextSetting k='default_daily_spend_cap_micro' numeric />
            <TextSetting k='max_charge_per_call_micro' numeric placeholder='50' />
            <TextSetting k='quota_timezone' placeholder='Asia/Shanghai' />
          </Section>

          <Section title={t('commercialAdmin.settings.sections.rebate')}>
            <SwitchSetting k='invite_rebate_enabled' />
            <SelectSetting k='invite_rebate_mode' options={['percent', 'fixed']} fallback='percent' />
            <TextSetting k='invite_rebate_percent' numeric />
            <TextSetting k='invite_rebate_fixed_micro_usd' numeric />
            <SwitchSetting k='rebate_first_order_only' className='sm:col-span-2' />
            <TextSetting k='rebate_max_per_invitee_micro' numeric />
            <TextSetting k='rebate_fixed_cap_micro' numeric />
          </Section>

          <PaymentSettings />

          <Section title={t('commercialAdmin.settings.sections.alerts')} description={t('commercialAdmin.settings.sectionDesc.alerts')}>
            <SecretSetting k='alert_webhook_url' />
            <SecretSetting k='alert_webhook_secret' />
            <div className='space-y-3 text-xs sm:col-span-2'>
              {Object.entries(ALERT_GROUPS).map(([group, kinds]) => (
                <div key={group} className='space-y-1.5'>
                  <div className='font-medium'>{t(`commercialAdmin.settings.alertGroups.${group}`)}</div>
                  <dl className='grid gap-x-4 gap-y-1 sm:grid-cols-[minmax(0,14rem)_1fr]'>
                    {kinds.map((k) => (
                      <Fragment key={k}>
                        <dt className='truncate font-mono' title={k}>
                          {k}
                        </dt>
                        <dd className='text-muted-foreground mb-1 sm:mb-0'>{t(`commercialAdmin.settings.alertKinds.${k}`)}</dd>
                      </Fragment>
                    ))}
                  </dl>
                </div>
              ))}
            </div>
          </Section>

          <Section title={t('commercialAdmin.settings.sections.moderation')} description={t('commercialAdmin.settings.sectionDesc.moderation')}>
            <SwitchSetting k='moderation_enabled' />
            <SelectSetting k='moderation_action' options={['block', 'log']} fallback='block' />
            <TextSetting k='moderation_hit_retention_days' numeric placeholder='180' />
            <div className='space-y-1.5 sm:col-span-2'>
              <TextSetting k='moderation_keywords' multiline />
              <p className={`text-xs ${overLimit ? 'text-destructive' : 'text-muted-foreground'}`}>
                {t('commercialAdmin.settings.moderationStats', {
                  rules: stats.rules,
                  maxRules: MODERATION_MAX_RULES,
                  kb: (stats.bytes / 1024).toFixed(1),
                  maxKb: MODERATION_MAX_BYTES / 1024,
                })}
              </p>
            </div>
          </Section>

          <div className='bg-background/95 sticky bottom-0 z-10 -mx-4 flex flex-wrap items-center justify-end gap-3 border-t px-4 py-3 backdrop-blur'>
            {dirty && <span className='text-muted-foreground mr-auto text-xs'>{t('commercialAdmin.common.unsaved')}</span>}
            <Button variant='outline' disabled={!dirty || save.isPending} onClick={() => {
                if (seed) setForm(settingsToForm(seed));
                setError(null);
              }}>
              {t('commercialAdmin.settings.discard')}
            </Button>
            <Button disabled={!dirty || save.isPending} onClick={() => save.mutate()}>
              {save.isPending ? t('common.buttons.saving') : t('common.buttons.save')}
            </Button>
          </div>
          <LeaveGuard
            when={dirty}
            title={t('commercialAdmin.common.discardTitle')}
            desc={t('commercialAdmin.common.discardDesc')}
            confirmText={t('commercialAdmin.settings.discard')}
          />
        </div>
      </SettingsContext>
    </QueryBlock>
  );
}
