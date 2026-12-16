// 职责: 登录表单：邮箱密码登录、两步验证第二步（验证码或恢复码）、失败过多时的等待倒计时、Turnstile 与 OIDC 入口。
// 关联文件:
//   frontend/src/features/auth/data/auth.ts
//   frontend/src/features/auth/data/auth-config.ts
//   frontend/src/features/auth/components/turnstile.tsx
//   frontend/src/features/commercial/errors.ts
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   开启 Turnstile 时登录接口会强制校验人机验证；无 token 时阻止提交并提示先完成验证。
//   mfa_required 不计入失败次数，第二步用同一组邮箱密码加验证码重新提交。
//   这里只校验密码非空：商业注册允许 7 位密码，不能套用创建密码时的长度规则。
import { HTMLAttributes, useState } from 'react';
import { z } from 'zod';
import { useForm } from 'react-hook-form';
import { zodResolver } from '@hookform/resolvers/zod';
import { Link } from '@tanstack/react-router';
import { LogIn } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { Button } from '@/components/ui/button';
import { Form, FormControl, FormField, FormItem, FormLabel, FormMessage } from '@/components/ui/form';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { PasswordInput } from '@/components/password-input';
import { useAuthConfig } from '@/features/auth/data/auth-config';
import { type SignInInput, useOIDCAuthorize, useOIDCProviders, useSignIn } from '@/features/auth/data/auth';
import { useCooldown } from '@/features/auth/data/use-cooldown';
import { apiErrorInfo, errorMessage, formatWait } from '@/features/commercial/errors';
import { Turnstile } from '../../components/turnstile';

type UserAuthFormProps = HTMLAttributes<HTMLFormElement> & {
  redirect?: string;
};

const createFormSchema = (t: (key: string) => string) =>
  z.object({
    email: z
      .string()
      .trim()
      .min(1, { message: t('auth.signIn.validation.emailRequired') })
      .pipe(z.email({ message: t('auth.signIn.validation.emailInvalid') })),
    password: z.string().min(1, { message: t('auth.signIn.validation.passwordRequired') }),
  });

const TOTP_PATTERN = /^\d{6}$/;
/** Recovery codes are xxxx-xxxx-xxxx-xxxx in a-z2-7; case, spaces and hyphens do not matter. */
const RECOVERY_PATTERN = /^[a-z2-7]{16}$/;
const normalizeCode = (value: string) => value.replace(/[\s-]/g, '').toLowerCase();

type Credentials = Pick<SignInInput, 'email' | 'password'>;

export function UserAuthForm({ className, redirect, ...props }: UserAuthFormProps) {
  const { t } = useTranslation();
  const signInMutation = useSignIn(redirect);
  const { data: oidcProviders } = useOIDCProviders();
  const oidcAuthorizeMutation = useOIDCAuthorize(redirect);
  const { data: authConfig } = useAuthConfig();
  const lockout = useCooldown();

  // Credentials kept for the second step; null while asking for the password.
  const [mfaFor, setMfaFor] = useState<Credentials | null>(null);
  const [useRecovery, setUseRecovery] = useState(false);
  const [code, setCode] = useState('');
  const [error, setError] = useState('');
  const [turnstileToken, setTurnstileToken] = useState<string | null>(null);
  const [turnstileKey, setTurnstileKey] = useState(0);
  const siteKey = authConfig?.turnstile_enabled ? authConfig.turnstile_site_key : '';

  const formSchema = createFormSchema(t);
  const form = useForm<z.infer<typeof formSchema>>({
    resolver: zodResolver(formSchema),
    defaultValues: { email: '', password: '' },
  });

  function submit(input: SignInInput) {
    setError('');
    if (siteKey && !turnstileToken) {
      setError(t('commercial.auth.turnstile.required'));
      return;
    }
    signInMutation.mutate(
      { ...input, turnstile_token: turnstileToken ?? undefined },
      {
        onError: (err) => {
          const info = apiErrorInfo(err);
          if (info.code === 'mfa_required') {
            setMfaFor({ email: input.email, password: input.password });
            setCode('');
          } else if (info.code === 'mfa_invalid') {
            setError(t(useRecovery ? 'commercial.auth.mfa.recoveryInvalid' : 'commercial.auth.mfa.codeInvalid'));
          } else if (info.status === 429) {
            lockout.start(info.retryAfter ?? 60);
          } else if (info.status === 401) {
            setMfaFor(null);
            setError(t('commercial.auth.signIn.invalidCredentials'));
          } else {
            setError(errorMessage(t, err));
          }
        },
        onSettled: () => {
          // A Turnstile token is single-use: remount the widget for a fresh one.
          if (siteKey) {
            setTurnstileToken(null);
            setTurnstileKey((k) => k + 1);
          }
        },
      }
    );
  }

  const codeValue = normalizeCode(code);
  const codeValid = useRecovery ? RECOVERY_PATTERN.test(codeValue) : TOTP_PATTERN.test(codeValue);
  const locked = lockout.remaining > 0;
  const pending = signInMutation.isPending;
  const isPasswordLoginDisabled = oidcProviders?.some((p) => p.active && p.oidc_login_only);

  const statusLine = locked ? (
    <p role='alert' className='text-destructive text-sm'>
      {t('commercial.auth.signIn.locked', { wait: formatWait(t, lockout.remaining) })}
    </p>
  ) : error ? (
    <p role='alert' className='text-destructive text-sm' data-testid='sign-in-error'>
      {error}
    </p>
  ) : null;

  const turnstile = siteKey ? <Turnstile key={turnstileKey} siteKey={siteKey} onToken={setTurnstileToken} /> : null;

  const submitLabel = pending ? (
    <span className='flex items-center justify-center gap-2'>
      <span className='h-4 w-4 animate-spin rounded-full border-2 border-current/30 border-t-current' />
      {t('auth.signIn.form.signingIn')}
    </span>
  ) : null;

  if (mfaFor) {
    return (
      <form
        className={cn('grid gap-4', className)}
        onSubmit={(e) => {
          e.preventDefault();
          if (!codeValid || locked) return;
          submit({ ...mfaFor, ...(useRecovery ? { recovery_code: codeValue } : { totp_code: codeValue }) });
        }}
        {...props}
      >
        <div className='space-y-1'>
          <p className='text-sm font-semibold'>{t('commercial.auth.mfa.title')}</p>
          <p className='text-muted-foreground text-sm leading-relaxed'>
            {t(useRecovery ? 'commercial.auth.mfa.recoveryHint' : 'commercial.auth.mfa.totpHint')}
          </p>
        </div>
        <div className='grid gap-2'>
          <Label htmlFor='sign-in-mfa-code'>{t(useRecovery ? 'commercial.auth.mfa.recoveryLabel' : 'commercial.auth.mfa.codeLabel')}</Label>
          <Input
            id='sign-in-mfa-code'
            value={code}
            // No maxLength: it would cut a pasted "123 456" before the spaces are dropped.
            onChange={(e) => setCode(useRecovery ? e.target.value.slice(0, 64) : e.target.value.replace(/\D/g, '').slice(0, 6))}
            autoComplete='one-time-code'
            inputMode={useRecovery ? 'text' : 'numeric'}
            placeholder={useRecovery ? 'abcd-efgh-ijkl-mnop' : '123456'}
            className='h-10 font-mono tracking-widest'
            autoFocus
            data-testid='sign-in-mfa-code'
          />
        </div>
        {turnstile}
        {statusLine}
        <Button type='submit' className='h-10 w-full' disabled={pending || locked || !codeValid} data-testid='sign-in-mfa-submit'>
          {submitLabel ?? t('commercial.auth.mfa.submit')}
        </Button>
        <div className='flex flex-wrap items-center justify-between gap-2 text-sm'>
          <button
            type='button'
            className='text-foreground underline underline-offset-4 hover:opacity-80'
            onClick={() => {
              setUseRecovery((v) => !v);
              setCode('');
              setError('');
            }}
          >
            {t(useRecovery ? 'commercial.auth.mfa.useTotp' : 'commercial.auth.mfa.useRecovery')}
          </button>
          <button
            type='button'
            className='text-muted-foreground hover:text-foreground underline-offset-4 hover:underline'
            onClick={() => {
              setMfaFor(null);
              setCode('');
              setError('');
              form.setValue('password', '');
            }}
          >
            {t('commercial.auth.mfa.back')}
          </button>
        </div>
      </form>
    );
  }

  return (
    <Form {...form}>
      {!isPasswordLoginDisabled && (
        <form onSubmit={form.handleSubmit((data) => !locked && submit(data))} className={cn('grid gap-6', className)} {...props}>
          <FormField
            control={form.control}
            name='email'
            render={({ field }) => (
              <FormItem>
                <FormLabel className='text-sm font-medium'>{t('auth.signIn.form.email.label')}</FormLabel>
                <FormControl>
                  <Input
                    type='email'
                    autoComplete='username'
                    placeholder={t('auth.signIn.form.email.placeholder')}
                    className='h-10'
                    data-testid='sign-in-email'
                    {...field}
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />

          <FormField
            control={form.control}
            name='password'
            render={({ field }) => (
              <FormItem className='relative'>
                <div className='flex items-center justify-between gap-2'>
                  <FormLabel className='text-sm font-medium'>{t('auth.signIn.form.password.label')}</FormLabel>
                  {authConfig?.password_reset_enabled && (
                    <Link to='/forgot-password' className='text-muted-foreground hover:text-foreground text-xs underline-offset-4 hover:underline'>
                      {t('commercial.auth.signIn.forgotPassword')}
                    </Link>
                  )}
                </div>
                <FormControl>
                  <PasswordInput
                    autoComplete='current-password'
                    placeholder={t('auth.signIn.form.password.placeholder')}
                    className='h-10'
                    data-testid='sign-in-password'
                    {...field}
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />

          {turnstile}
          {statusLine}

          <Button type='submit' className='mt-2 h-10 w-full rounded-md font-medium' disabled={pending || locked} data-testid='sign-in-submit'>
            {submitLabel ?? t('auth.signIn.form.signInButton')}
          </Button>
        </form>
      )}

      {oidcProviders && oidcProviders.length > 0 && (
        <div className={cn(!isPasswordLoginDisabled && 'mt-6')}>
          {!isPasswordLoginDisabled && (
            <div className='relative'>
              <div className='absolute inset-0 flex items-center'>
                <span className='border-border w-full border-t' />
              </div>
              <div className='relative flex justify-center text-xs uppercase'>
                <span className='bg-card text-muted-foreground px-2'>{t('auth.signIn.oidc.divider')}</span>
              </div>
            </div>
          )}

          <div className={cn(oidcProviders.length > 0 && !isPasswordLoginDisabled && 'mt-6', 'grid gap-2')}>
            {oidcProviders.map((provider) => {
              const isInactive = provider.active === false;
              const providerId = provider.id || provider.name;
              const providerLabel = provider.display_name || provider.name;

              return (
                <Button
                  key={providerId}
                  type='button'
                  variant='outline'
                  className={cn('h-auto w-full border-slate-300 py-3 disabled:opacity-50', isInactive && 'border-destructive border-2')}
                  style={
                    provider.button_color
                      ? {
                          backgroundColor: provider.button_color,
                          color: '#ffffff',
                          borderColor: isInactive ? 'var(--destructive)' : provider.button_color,
                        }
                      : undefined
                  }
                  disabled={oidcAuthorizeMutation.isPending}
                  onClick={() => oidcAuthorizeMutation.mutate(providerId)}
                  title={isInactive ? t('common.status.inactiveRetry') : undefined}
                >
                  {oidcAuthorizeMutation.isPending && oidcAuthorizeMutation.variables === providerId ? (
                    <div className='mr-2 h-4 w-4 animate-spin rounded-full border-2 border-current/30 border-t-current'></div>
                  ) : provider.icon_url ? (
                    <img src={provider.icon_url} alt={providerLabel} className='mr-2 h-4 w-4 object-contain' />
                  ) : (
                    <LogIn className='mr-2 h-4 w-4' />
                  )}
                  <span className='flex min-w-0 flex-col items-center'>
                    <span className='truncate'>{providerLabel}</span>
                    {isInactive && <span className='text-xs font-medium text-current/85'>{t('common.status.inactiveRetry')}</span>}
                  </span>
                </Button>
              );
            })}
          </div>
        </div>
      )}
    </Form>
  );
}
