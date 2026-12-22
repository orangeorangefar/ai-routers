// 职责: 找回密码表单：先发重设验证码，再用验证码设置新密码；成功后清掉本地登录态回到登录页。
// 关联文件:
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/auth/data/auth-config.ts
//   frontend/src/features/auth/components/turnstile.tsx
//   frontend/src/features/commercial/site.ts
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   发码结果与邮箱是否注册无关，文案不能暗示账号存在。
//   重设成功后后端吊销该账号全部会话，本机令牌也要清掉。
//   未配置邮件服务（auth-config 的 password_reset_enabled=false 或 503 email_not_configured）时只给客服联系方式。
import { useState } from 'react';
import { z } from 'zod';
import { useForm } from 'react-hook-form';
import { zodResolver } from '@hookform/resolvers/zod';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useRouter } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { useAuthStore } from '@/stores/authStore';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Form, FormControl, FormDescription, FormField, FormItem, FormLabel, FormMessage } from '@/components/ui/form';
import { Input } from '@/components/ui/input';
import { Skeleton } from '@/components/ui/skeleton';
import { PasswordInput } from '@/components/password-input';
import { useAuthConfig } from '@/features/auth/data/auth-config';
import { useCooldown } from '@/features/auth/data/use-cooldown';
import { commercialPublicApi } from '@/features/commercial/api';
import { apiErrorInfo, errorMessage } from '@/features/commercial/errors';
import { useSiteInfo } from '@/features/commercial/site';
import { Turnstile } from '../../components/turnstile';

const utf8Length = (s: string) => new TextEncoder().encode(s).length;

/** One Turnstile token per request: renew() remounts the widget after each use. */
function useTurnstileToken(siteKey: string) {
  const [token, setToken] = useState<string | null>(null);
  const [key, setKey] = useState(0);
  return {
    token,
    missing: Boolean(siteKey) && !token,
    widget: siteKey ? <Turnstile key={key} siteKey={siteKey} onToken={setToken} /> : null,
    renew: () => {
      if (!siteKey) return;
      setToken(null);
      setKey((k) => k + 1);
    },
  };
}

export function ForgotPasswordForm() {
  const { t } = useTranslation();
  const authConfig = useAuthConfig();
  const [unavailable, setUnavailable] = useState(false);
  const [email, setEmail] = useState<string | null>(null);
  const resend = useCooldown();

  if (authConfig.isLoading) {
    return (
      <div className='grid gap-4' aria-busy='true'>
        <Skeleton className='h-10 w-full' />
        <Skeleton className='h-10 w-full' />
      </div>
    );
  }
  if (authConfig.isError || !authConfig.data) {
    return (
      <Alert variant='destructive'>
        <AlertDescription className='flex flex-wrap items-center justify-between gap-2'>
          <span>{t('commercial.auth.forgot.configError')}</span>
          <Button size='sm' variant='outline' onClick={() => authConfig.refetch()}>
            {t('common.buttons.retry')}
          </Button>
        </AlertDescription>
      </Alert>
    );
  }
  if (unavailable || !authConfig.data.password_reset_enabled) {
    return <ResetUnavailable />;
  }
  const siteKey = authConfig.data.turnstile_enabled ? authConfig.data.turnstile_site_key : '';
  return email === null ? (
    <RequestCodeStep
      siteKey={siteKey}
      cooldown={resend}
      onSent={setEmail}
      onUnavailable={() => setUnavailable(true)}
    />
  ) : (
    <ResetStep siteKey={siteKey} email={email} cooldown={resend} onChangeEmail={() => setEmail(null)} onUnavailable={() => setUnavailable(true)} />
  );
}

function ResetUnavailable() {
  const { t } = useTranslation();
  const site = useSiteInfo();
  const email = site.data?.support_email;
  const url = site.data?.support_url;
  return (
    <div className='border-border bg-secondary space-y-2 rounded-lg border px-4 py-3 text-sm' data-testid='forgot-unavailable'>
      <p className='font-medium'>{t('commercial.auth.forgot.disabled')}</p>
      {(email || url) && (
        <p className='text-muted-foreground'>
          {t('commercial.auth.forgot.contactSupport')}{' '}
          {email && (
            <a href={`mailto:${email}`} className='text-foreground font-medium underline underline-offset-4'>
              {email}
            </a>
          )}
          {email && url && ' · '}
          {url && (
            <a href={url} target='_blank' rel='noopener noreferrer' className='text-foreground font-medium underline underline-offset-4'>
              {t('commercial.auth.forgot.supportLink')}
            </a>
          )}
        </p>
      )}
    </div>
  );
}

type Cooldown = ReturnType<typeof useCooldown>;

function useSendResetCode(cooldown: Cooldown, onUnavailable: () => void) {
  const { t, i18n } = useTranslation();
  const [error, setError] = useState('');
  const mutation = useMutation({
    mutationFn: ({ email, token }: { email: string; token: string | null }) =>
      commercialPublicApi.requestEmailCode({
        email,
        purpose: 'reset_password',
        language: i18n.language,
        turnstile_token: token ?? undefined,
      }),
    onSuccess: (res) => cooldown.start(res.resend_after_seconds || 60),
    onError: (err) => {
      const info = apiErrorInfo(err);
      if (info.code === 'email_not_configured') onUnavailable();
      if (info.status === 429) cooldown.start(info.retryAfter ?? 60);
      setError(errorMessage(t, err));
    },
  });
  return { mutation, error, setError };
}

const emailSchema = (t: (key: string) => string) =>
  z.object({
    email: z
      .string()
      .trim()
      .min(1, { message: t('auth.signIn.validation.emailRequired') })
      .pipe(z.email({ message: t('auth.signIn.validation.emailInvalid') })),
  });

function RequestCodeStep({
  siteKey,
  cooldown,
  onSent,
  onUnavailable,
}: {
  siteKey: string;
  cooldown: Cooldown;
  onSent: (email: string) => void;
  onUnavailable: () => void;
}) {
  const { t } = useTranslation();
  const turnstile = useTurnstileToken(siteKey);
  const { mutation, error, setError } = useSendResetCode(cooldown, onUnavailable);
  const schema = emailSchema(t);
  const form = useForm<z.infer<typeof schema>>({ resolver: zodResolver(schema), defaultValues: { email: '' } });

  function onSubmit({ email }: z.infer<typeof schema>) {
    setError('');
    if (turnstile.missing) {
      setError(t('commercial.auth.turnstile.required'));
      return;
    }
    const normalized = email.toLowerCase();
    mutation.mutate({ email: normalized, token: turnstile.token }, { onSuccess: () => onSent(normalized), onSettled: turnstile.renew });
  }

  return (
    <Form {...form}>
      <form onSubmit={form.handleSubmit(onSubmit)} className='grid gap-4' noValidate>
        <FormField
          control={form.control}
          name='email'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('auth.signIn.form.email.label')}</FormLabel>
              <FormControl>
                <Input type='email' autoComplete='email' placeholder='name@example.com' className='h-10' data-testid='forgot-email' {...field} />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
        {turnstile.widget}
        {error && (
          <p role='alert' className='text-destructive text-sm'>
            {error}
          </p>
        )}
        <Button type='submit' className='h-10 w-full' disabled={mutation.isPending || cooldown.remaining > 0} data-testid='forgot-send-code'>
          {cooldown.remaining > 0 ? t('commercial.auth.signUp.resendIn', { seconds: cooldown.remaining }) : t('commercial.auth.signUp.sendCode')}
        </Button>
      </form>
    </Form>
  );
}

const resetSchema = (t: (key: string) => string) =>
  z
    .object({
      code: z.string().trim().regex(/^\d{6}$/, { message: t('commercial.auth.signUp.emailCodeRequired') }),
      password: z
        .string()
        .min(7, { message: t('commercial.auth.signUp.passwordMin') })
        .refine((v) => utf8Length(v) <= 72, { message: t('commercial.auth.signUp.passwordMax') }),
      confirmPassword: z.string(),
    })
    .refine((d) => d.password === d.confirmPassword, {
      message: t('commercial.auth.signUp.passwordsMismatch'),
      path: ['confirmPassword'],
    });

function ResetStep({
  siteKey,
  email,
  cooldown,
  onChangeEmail,
  onUnavailable,
}: {
  siteKey: string;
  email: string;
  cooldown: Cooldown;
  onChangeEmail: () => void;
  onUnavailable: () => void;
}) {
  const { t } = useTranslation();
  const router = useRouter();
  const queryClient = useQueryClient();
  const resetAuth = useAuthStore((state) => state.auth.reset);
  const turnstile = useTurnstileToken(siteKey);
  const resendCode = useSendResetCode(cooldown, onUnavailable);
  const [error, setError] = useState('');
  const schema = resetSchema(t);
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { code: '', password: '', confirmPassword: '' },
  });

  const reset = useMutation({
    mutationFn: (values: z.infer<typeof schema>) =>
      commercialPublicApi.resetPassword({
        email,
        code: values.code,
        new_password: values.password,
        turnstile_token: turnstile.token ?? undefined,
      }),
    onSuccess: () => {
      // Every session of the account was revoked, this browser's included.
      resetAuth();
      queryClient.clear();
      toast.success(t('commercial.auth.forgot.success'));
      router.navigate({ to: '/sign-in' });
    },
    onError: (err) => {
      const info = apiErrorInfo(err);
      if (info.code === 'invalid_email_code') {
        form.setError('code', { message: errorMessage(t, err) });
        return;
      }
      if (info.code === 'email_not_configured') onUnavailable();
      setError(errorMessage(t, err));
    },
    onSettled: turnstile.renew,
  });

  function onSubmit(values: z.infer<typeof schema>) {
    setError('');
    resendCode.setError('');
    if (turnstile.missing) {
      setError(t('commercial.auth.turnstile.required'));
      return;
    }
    reset.mutate(values);
  }

  function onResend() {
    setError('');
    if (turnstile.missing) {
      setError(t('commercial.auth.turnstile.required'));
      return;
    }
    resendCode.mutation.mutate({ email, token: turnstile.token }, { onSettled: turnstile.renew });
  }

  const shownError = error || resendCode.error;

  return (
    <Form {...form}>
      <form onSubmit={form.handleSubmit(onSubmit)} className='grid gap-4' noValidate>
        <p className='border-border bg-secondary rounded-md border px-3 py-2.5 text-sm'>
          {t('commercial.auth.forgot.codeSent', { email })}{' '}
          <button type='button' className='text-foreground font-medium underline underline-offset-4' onClick={onChangeEmail}>
            {t('commercial.auth.forgot.changeEmail')}
          </button>
        </p>
        <FormField
          control={form.control}
          name='code'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('commercial.auth.signUp.emailCodeLabel')}</FormLabel>
              <div className='flex gap-2'>
                <FormControl>
                  <Input
                    inputMode='numeric'
                    autoComplete='one-time-code'
                    placeholder={t('commercial.auth.signUp.emailCodePlaceholder')}
                    className='h-10 min-w-0 flex-1 font-mono tracking-widest'
                    data-testid='forgot-code'
                    {...field}
                    onChange={(e) => field.onChange(e.target.value.replace(/\D/g, '').slice(0, 6))}
                  />
                </FormControl>
                <Button
                  type='button'
                  variant='outline'
                  className='h-10 shrink-0'
                  disabled={resendCode.mutation.isPending || cooldown.remaining > 0}
                  onClick={onResend}
                >
                  {cooldown.remaining > 0 ? t('commercial.auth.signUp.resendIn', { seconds: cooldown.remaining }) : t('commercial.auth.forgot.resend')}
                </Button>
              </div>
              <FormMessage />
            </FormItem>
          )}
        />
        <FormField
          control={form.control}
          name='password'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('commercial.auth.forgot.newPassword')}</FormLabel>
              <FormControl>
                <PasswordInput autoComplete='new-password' placeholder='********' className='h-10' data-testid='forgot-password' {...field} />
              </FormControl>
              <FormDescription>{t('commercial.auth.signUp.passwordRule')}</FormDescription>
              <FormMessage />
            </FormItem>
          )}
        />
        <FormField
          control={form.control}
          name='confirmPassword'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('commercial.auth.forgot.confirmPassword')}</FormLabel>
              <FormControl>
                <PasswordInput autoComplete='new-password' placeholder='********' className='h-10' {...field} />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
        {turnstile.widget}
        {shownError && (
          <p role='alert' className='text-destructive text-sm'>
            {shownError}
          </p>
        )}
        <Button type='submit' className='h-10 w-full' disabled={reset.isPending} data-testid='forgot-submit'>
          {reset.isPending ? t('common.buttons.processing') : t('commercial.auth.forgot.submit')}
        </Button>
      </form>
    </Form>
  );
}
