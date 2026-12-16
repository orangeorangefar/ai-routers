// 职责: 账户安全页的两步验证：查看状态；用密码开通（扫码或手输密钥，再用验证码确认）；一次性展示恢复码；重新生成恢复码；关闭两步验证。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/qr-code.tsx
//   frontend/src/features/commercial/account/index.tsx
//   frontend/src/locales/en/account.json
//   frontend/src/locales/zh-CN/account.json
// 注意事项:
//   恢复码只在开通和重新生成时返回一次，用户确认已保存前不能收起；站内跳转、刷新和关闭页面也要先确认。
//   密码或验证码错误回 400（invalid_password / mfa_invalid），不是 401；401 才表示会话失效。
//   商业功能关闭时接口回 404 mfa_unavailable，只显示不可用说明，不给开通入口。
import { type ReactNode, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Copy, ShieldCheck } from 'lucide-react';
import { toast } from 'sonner';
import { usePublicBrand } from '@/config/brand';
import { useCopyToClipboard } from '@/hooks/use-copy-to-clipboard';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Skeleton } from '@/components/ui/skeleton';
import { LeaveGuard } from '@/components/leave-guard';
import { PasswordInput } from '@/components/password-input';
import { commercialAccountApi } from '../api';
import { CopyIconButton, LoadError } from '../billing/parts';
import { formatDate } from '../dates';
import { apiErrorInfo, errorMessage } from '../errors';
import { QrCode } from '../qr-code';
import { downloadText } from './download';

const MFA_QUERY_KEY = ['commercial', 'mfa'] as const;
const TOTP_PATTERN = /^\d{6}$/;
const RECOVERY_PATTERN = /^[a-z2-7]{16}$/;
const normalizeRecovery = (code: string) => code.toLowerCase().replace(/[\s-]/g, '');

type Step =
  | { kind: 'idle' }
  | { kind: 'password' }
  | { kind: 'scan'; secret: string; uri: string }
  | { kind: 'codes'; codes: string[] }
  | { kind: 'regenerate' }
  | { kind: 'disable' };

export function MfaSection() {
  const { t, i18n } = useTranslation();
  const status = useQuery({ queryKey: MFA_QUERY_KEY, queryFn: () => commercialAccountApi.getMfaStatus(), retry: false });
  const [step, setStep] = useState<Step>({ kind: 'idle' });
  const data = status.data;

  if (status.isPending) return <Skeleton className='h-20 w-full' />;
  if (!data) {
    return apiErrorInfo(status.error).code === 'mfa_unavailable' ? (
      <p className='text-muted-foreground text-sm' data-testid='mfa-unavailable'>
        {t('account.mfa.unavailable')}
      </p>
    ) : (
      <LoadError error={status.error} onRetry={status.refetch} />
    );
  }

  if (step.kind === 'codes') return <RecoveryCodes codes={step.codes} onDone={() => setStep({ kind: 'idle' })} />;
  if (step.kind === 'password') return <PasswordStep onCancel={() => setStep({ kind: 'idle' })} onReady={(secret, uri) => setStep({ kind: 'scan', secret, uri })} />;
  if (step.kind === 'scan') {
    return (
      <ScanStep
        secret={step.secret}
        uri={step.uri}
        onCancel={() => setStep({ kind: 'idle' })}
        onRestart={() => setStep({ kind: 'password' })}
        onEnabled={(codes) => setStep({ kind: 'codes', codes })}
      />
    );
  }

  if (!data.enabled) {
    return (
      <div className='flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between' data-testid='mfa-off'>
        <p className='text-muted-foreground text-sm'>{t('account.mfa.offDescription')}</p>
        <Button className='shrink-0' onClick={() => setStep({ kind: 'password' })} data-testid='mfa-start'>
          {t('account.mfa.enable')}
        </Button>
      </div>
    );
  }

  return (
    <div className='space-y-4' data-testid='mfa-on'>
      <div className='flex flex-wrap items-center gap-2 text-sm'>
        <Badge className='gap-1'>
          <ShieldCheck className='size-3' />
          {t('account.mfa.on')}
        </Badge>
        {data.enabled_at && <span className='text-muted-foreground'>{t('account.mfa.enabledAt', { date: formatDate(data.enabled_at, i18n.language) })}</span>}
      </div>
      <p className={data.recovery_codes_remaining <= 3 ? 'text-sm text-amber-700 dark:text-amber-400' : 'text-muted-foreground text-sm'}>
        {t(data.recovery_codes_remaining <= 3 ? 'account.mfa.recoveryLow' : 'account.mfa.recoveryLeft', { n: data.recovery_codes_remaining })}
      </p>
      {step.kind === 'regenerate' ? (
        <RegenerateForm onCancel={() => setStep({ kind: 'idle' })} onDone={(codes) => setStep({ kind: 'codes', codes })} />
      ) : step.kind === 'disable' ? (
        <DisableForm onCancel={() => setStep({ kind: 'idle' })} onDone={() => setStep({ kind: 'idle' })} />
      ) : (
        <div className='flex flex-wrap gap-2'>
          <Button variant='outline' onClick={() => setStep({ kind: 'regenerate' })}>
            {t('account.mfa.regenerate')}
          </Button>
          <Button variant='outline' className='text-destructive' onClick={() => setStep({ kind: 'disable' })} data-testid='mfa-disable'>
            {t('account.mfa.disable')}
          </Button>
        </div>
      )}
    </div>
  );
}

function FormShell({ title, children, onSubmit }: { title: string; children: ReactNode; onSubmit: () => void }) {
  return (
    <form
      className='border-border space-y-4 rounded-lg border p-4'
      noValidate
      onSubmit={(e) => {
        e.preventDefault();
        onSubmit();
      }}
    >
      <p className='text-sm font-medium'>{title}</p>
      {children}
    </form>
  );
}

function ErrorText({ message }: { message: string }) {
  if (!message) return null;
  return (
    <p role='alert' className='text-destructive text-sm'>
      {message}
    </p>
  );
}

function CodeInput({ id, value, onChange, testId }: { id: string; value: string; onChange: (v: string) => void; testId?: string }) {
  return (
    <Input
      id={id}
      inputMode='numeric'
      autoComplete='one-time-code'
      placeholder='000000'
      className='w-40 font-mono tracking-widest'
      value={value}
      // Digits first, then the length: maxLength would cut a pasted "123 456" before the space is dropped.
      onChange={(e) => onChange(e.target.value.replace(/\D/g, '').slice(0, 6))}
      data-testid={testId}
    />
  );
}

function PasswordStep({ onCancel, onReady }: { onCancel: () => void; onReady: (secret: string, uri: string) => void }) {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const [password, setPassword] = useState('');
  const [error, setError] = useState('');
  const setup = useMutation({
    mutationFn: () => commercialAccountApi.setupMfa(password),
    onSuccess: (res) => onReady(res.secret, res.otpauth_uri),
    onError: (err) => {
      const { code } = apiErrorInfo(err);
      if (code === 'mfa_already_enabled') void queryClient.invalidateQueries({ queryKey: MFA_QUERY_KEY });
      setError(code === 'invalid_password' ? t('account.errors.wrongPassword') : code === 'sso_only' ? t('account.mfa.ssoOnly') : errorMessage(t, err));
    },
  });

  return (
    <FormShell title={t('account.mfa.passwordStep')} onSubmit={() => password && setup.mutate()}>
      <div className='space-y-2'>
        <Label htmlFor='mfa-password'>{t('account.fields.password')}</Label>
        <PasswordInput id='mfa-password' autoComplete='current-password' value={password} onChange={(e) => setPassword(e.target.value)} className='max-w-sm' />
      </div>
      <ErrorText message={error} />
      <div className='flex gap-2'>
        <Button type='submit' disabled={!password || setup.isPending} data-testid='mfa-password-submit'>
          {t('account.actions.continue')}
        </Button>
        <Button type='button' variant='ghost' onClick={onCancel}>
          {t('common.buttons.cancel')}
        </Button>
      </div>
    </FormShell>
  );
}

function ScanStep({
  secret,
  uri,
  onCancel,
  onRestart,
  onEnabled,
}: {
  secret: string;
  uri: string;
  onCancel: () => void;
  onRestart: () => void;
  onEnabled: (codes: string[]) => void;
}) {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const [code, setCode] = useState('');
  const [error, setError] = useState('');
  const enable = useMutation({
    mutationFn: () => commercialAccountApi.enableMfa(code),
    onSuccess: (res) => {
      void queryClient.invalidateQueries({ queryKey: MFA_QUERY_KEY });
      onEnabled(res.recovery_codes);
    },
    onError: (err) => {
      const { code: errCode } = apiErrorInfo(err);
      if (errCode === 'mfa_setup_required') {
        toast.error(t('commercial.apiErrors.codes.mfa_setup_required'));
        onRestart();
        return;
      }
      setError(errCode === 'mfa_invalid' ? t('account.errors.wrongCode') : errorMessage(t, err));
    },
  });

  return (
    <FormShell
      title={t('account.mfa.scanStep')}
      onSubmit={() => {
        if (!TOTP_PATTERN.test(code)) {
          setError(t('account.errors.codeFormat'));
          return;
        }
        setError('');
        enable.mutate();
      }}
    >
      <div className='flex flex-col gap-4 sm:flex-row sm:items-start'>
        <QrCode value={uri} label={t('account.mfa.qrLabel')} className='border-border w-44 shrink-0 border' />
        <div className='min-w-0 space-y-2 text-sm'>
          <p className='text-muted-foreground'>{t('account.mfa.scanHint')}</p>
          <p className='text-muted-foreground'>{t('account.mfa.manualHint')}</p>
          <div className='flex items-center gap-1'>
            <code className='bg-secondary rounded px-2 py-1 font-mono text-xs break-all' data-testid='mfa-secret'>
              {secret.match(/.{1,4}/g)?.join(' ')}
            </code>
            <CopyIconButton text={secret} label={t('account.actions.copy')} />
          </div>
        </div>
      </div>
      <div className='space-y-2'>
        <Label htmlFor='mfa-enable-code'>{t('account.fields.totpCode')}</Label>
        <CodeInput id='mfa-enable-code' value={code} onChange={setCode} testId='mfa-enable-code' />
      </div>
      <ErrorText message={error} />
      <div className='flex gap-2'>
        <Button type='submit' disabled={enable.isPending} data-testid='mfa-enable-submit'>
          {t('account.mfa.confirmEnable')}
        </Button>
        <Button type='button' variant='ghost' onClick={onCancel}>
          {t('common.buttons.cancel')}
        </Button>
      </div>
    </FormShell>
  );
}

function RecoveryCodes({ codes, onDone }: { codes: string[]; onDone: () => void }) {
  const { t } = useTranslation();
  const { displayName } = usePublicBrand();
  const [saved, setSaved] = useState(false);
  const text = codes.join('\n');
  const { handleCopy } = useCopyToClipboard({ text });

  return (
    <div className='border-border space-y-4 rounded-lg border p-4' data-testid='mfa-recovery-codes'>
      <p className='text-sm font-medium'>{t('account.mfa.codesTitle')}</p>
      <Alert>
        <AlertDescription>{t('account.mfa.codesWarning')}</AlertDescription>
      </Alert>
      <ol className='bg-secondary grid grid-cols-1 gap-x-6 gap-y-1 rounded-md p-4 font-mono text-sm sm:grid-cols-2'>
        {codes.map((c) => (
          <li key={c}>{c}</li>
        ))}
      </ol>
      <div className='flex flex-wrap items-center gap-2'>
        <Button variant='outline' size='sm' className='gap-1.5' onClick={handleCopy}>
          <Copy className='size-3.5' />
          {t('account.actions.copyAll')}
        </Button>
        <Button
          variant='outline'
          size='sm'
          onClick={() =>
            downloadText(
              'recovery-codes.txt',
              `${t('account.mfa.codesFileTitle', { brand: displayName })}\n${new Date().toISOString().slice(0, 10)}\n\n${text}\n`
            )
          }
        >
          {t('account.actions.downloadTxt')}
        </Button>
      </div>
      <label className='flex items-center gap-2 text-sm'>
        <Checkbox checked={saved} onCheckedChange={(v) => setSaved(v === true)} data-testid='mfa-codes-saved' />
        {t('account.mfa.codesSaved')}
      </label>
      <Button disabled={!saved} onClick={onDone} data-testid='mfa-codes-done'>
        {t('account.actions.done')}
      </Button>
      <LeaveGuard when={!saved} title={t('account.mfa.codesLeaveTitle')} desc={t('account.mfa.codesLeaveBody')} />
    </div>
  );
}

function RegenerateForm({ onCancel, onDone }: { onCancel: () => void; onDone: (codes: string[]) => void }) {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const [code, setCode] = useState('');
  const [error, setError] = useState('');
  const regenerate = useMutation({
    mutationFn: () => commercialAccountApi.regenerateRecoveryCodes(code),
    onSuccess: (res) => {
      void queryClient.invalidateQueries({ queryKey: MFA_QUERY_KEY });
      onDone(res.recovery_codes);
    },
    onError: (err) => setError(apiErrorInfo(err).code === 'mfa_invalid' ? t('account.errors.wrongCode') : errorMessage(t, err)),
  });

  return (
    <FormShell
      title={t('account.mfa.regenerateTitle')}
      onSubmit={() => {
        if (!TOTP_PATTERN.test(code)) {
          setError(t('account.errors.codeFormat'));
          return;
        }
        setError('');
        regenerate.mutate();
      }}
    >
      <p className='text-muted-foreground text-sm'>{t('account.mfa.regenerateHint')}</p>
      <div className='space-y-2'>
        <Label htmlFor='mfa-regenerate-code'>{t('account.fields.totpCode')}</Label>
        <CodeInput id='mfa-regenerate-code' value={code} onChange={setCode} />
      </div>
      <ErrorText message={error} />
      <div className='flex gap-2'>
        <Button type='submit' disabled={regenerate.isPending}>
          {t('account.mfa.regenerate')}
        </Button>
        <Button type='button' variant='ghost' onClick={onCancel}>
          {t('common.buttons.cancel')}
        </Button>
      </div>
    </FormShell>
  );
}

function DisableForm({ onCancel, onDone }: { onCancel: () => void; onDone: () => void }) {
  const { t } = useTranslation();
  const queryClient = useQueryClient();
  const [password, setPassword] = useState('');
  const [useRecovery, setUseRecovery] = useState(false);
  const [code, setCode] = useState('');
  const [error, setError] = useState('');
  const disable = useMutation({
    mutationFn: () =>
      commercialAccountApi.disableMfa(useRecovery ? { password, recovery_code: normalizeRecovery(code) } : { password, totp_code: code }),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: MFA_QUERY_KEY });
      toast.success(t('account.mfa.disabled'));
      onDone();
    },
    onError: (err) => {
      const { code: errCode } = apiErrorInfo(err);
      if (errCode === 'mfa_not_enabled') void queryClient.invalidateQueries({ queryKey: MFA_QUERY_KEY });
      setError(
        errCode === 'invalid_password'
          ? t('account.errors.wrongPassword')
          : errCode === 'mfa_invalid'
            ? t(useRecovery ? 'account.errors.wrongRecovery' : 'account.errors.wrongCode')
            : errorMessage(t, err)
      );
    },
  });

  const submit = () => {
    const valid = useRecovery ? RECOVERY_PATTERN.test(normalizeRecovery(code)) : TOTP_PATTERN.test(code);
    if (!password || !valid) {
      setError(!password ? t('account.errors.passwordRequired') : t(useRecovery ? 'account.errors.recoveryFormat' : 'account.errors.codeFormat'));
      return;
    }
    setError('');
    disable.mutate();
  };

  return (
    <FormShell title={t('account.mfa.disableTitle')} onSubmit={submit}>
      <p className='text-muted-foreground text-sm'>{t('account.mfa.disableHint')}</p>
      <div className='space-y-2'>
        <Label htmlFor='mfa-disable-password'>{t('account.fields.password')}</Label>
        <PasswordInput
          id='mfa-disable-password'
          autoComplete='current-password'
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          className='max-w-sm'
        />
      </div>
      <div className='space-y-2'>
        <Label htmlFor='mfa-disable-code'>{t(useRecovery ? 'account.fields.recoveryCode' : 'account.fields.totpCode')}</Label>
        {useRecovery ? (
          <Input
            id='mfa-disable-code'
            autoComplete='off'
            placeholder='abcd-efgh-ijkl-mnop'
            className='max-w-sm font-mono'
            value={code}
            onChange={(e) => setCode(e.target.value)}
          />
        ) : (
          <CodeInput id='mfa-disable-code' value={code} onChange={setCode} />
        )}
        <button
          type='button'
          className='text-muted-foreground hover:text-foreground block text-xs underline underline-offset-4'
          onClick={() => {
            setUseRecovery((v) => !v);
            setCode('');
            setError('');
          }}
        >
          {t(useRecovery ? 'account.mfa.useTotp' : 'account.mfa.useRecovery')}
        </button>
      </div>
      <ErrorText message={error} />
      <div className='flex gap-2'>
        <Button type='submit' variant='destructive' disabled={disable.isPending} data-testid='mfa-disable-submit'>
          {t('account.mfa.disable')}
        </Button>
        <Button type='button' variant='ghost' onClick={onCancel}>
          {t('common.buttons.cancel')}
        </Button>
      </div>
    </FormShell>
  );
}
