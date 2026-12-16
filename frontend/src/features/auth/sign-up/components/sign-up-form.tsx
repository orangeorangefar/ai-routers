// 职责: 注册表单：上游项目邀请链接 (?invite=) 与商业自助注册（邮箱验证码、Turnstile、邀请码 ?ref=、条款版本确认）。
// 关联文件:
//   frontend/src/features/auth/data/auth-config.ts
//   frontend/src/features/commercial/api.ts
//   frontend/src/features/commercial/errors.ts
//   frontend/src/features/commercial/legal/use-legal-doc.ts
//   frontend/src/features/auth/components/turnstile.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   注册失败只显示通用文案（registration_failed），不提示邮箱是否已注册。
//   legalVersions 只带成功加载的条款：后端把不存在的条款当作版本 0，带上就会判为过期。
//   Turnstile token 一次性：发验证码与提交注册各用一个，请求结束就换新挂件。
import { HTMLAttributes, useState } from 'react';
import { z } from 'zod';
import { useForm } from 'react-hook-form';
import { zodResolver } from '@hookform/resolvers/zod';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useRouter } from '@tanstack/react-router';
import { Trans, useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { cn } from '@/lib/utils';
import { authApi } from '@/lib/api-client';
import { usePublicBrand } from '@/config/brand';
import { useAuthStore } from '@/stores/authStore';
import { useProjectStore } from '@/stores/projectStore';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Form, FormControl, FormDescription, FormField, FormItem, FormLabel, FormMessage } from '@/components/ui/form';
import { Input } from '@/components/ui/input';
import { Skeleton } from '@/components/ui/skeleton';
import { PasswordInput } from '@/components/password-input';
import { AUTH_CONFIG_QUERY_KEY, useAuthConfig } from '@/features/auth/data/auth-config';
import { useCooldown } from '@/features/auth/data/use-cooldown';
import { type AuthConfig, commercialPublicApi, type RegisterPayload } from '@/features/commercial/api';
import { apiErrorInfo, errorMessage } from '@/features/commercial/errors';
import { formatUSD, MICRO_USD_PER_USD } from '@/features/commercial/money';
import { LEGAL_QUERY_KEY, useLegalDoc } from '@/features/commercial/legal/use-legal-doc';
import { Turnstile } from '../../components/turnstile';

type SignUpFormProps = HTMLAttributes<HTMLFormElement>;

const utf8Length = (s: string) => new TextEncoder().encode(s).length;

function createSchema(t: (key: string) => string, opts: { emailCode: boolean; inviteRequired: boolean }) {
  return z
    .object({
      email: z
        .string()
        .trim()
        .min(1, { message: t('auth.signIn.validation.emailRequired') })
        .pipe(z.email({ message: t('auth.signIn.validation.emailInvalid') })),
      firstName: z.string().trim().min(1, { message: t('commercial.auth.signUp.firstNameRequired') }),
      lastName: z.string().trim(),
      password: z
        .string()
        .min(7, { message: t('commercial.auth.signUp.passwordMin') })
        .refine((v) => utf8Length(v) <= 72, { message: t('commercial.auth.signUp.passwordMax') }),
      confirmPassword: z.string(),
      emailCode: opts.emailCode
        ? z.string().trim().regex(/^\d{6}$/, { message: t('commercial.auth.signUp.emailCodeRequired') })
        : z.string(),
      inviteCode: opts.inviteRequired ? z.string().trim().min(1, { message: t('commercial.auth.signUp.inviteCodeRequired') }) : z.string().trim(),
      acceptLegal: z.boolean().refine((v) => v === true, { message: t('commercial.auth.signUp.legalRequired') }),
    })
    .refine((data) => data.password === data.confirmPassword, {
      message: t('commercial.auth.signUp.passwordsMismatch'),
      path: ['confirmPassword'],
    });
}

type FormValues = z.infer<ReturnType<typeof createSchema>>;

function readSearch() {
  const params = new URLSearchParams(typeof window !== 'undefined' ? window.location.search : '');
  return { invitationToken: params.get('invite'), referralCode: params.get('ref')?.trim() ?? '' };
}

export function SignUpForm(props: SignUpFormProps) {
  const { t } = useTranslation();
  const [{ invitationToken, referralCode }] = useState(readSearch);
  const authConfig = useAuthConfig();

  if (invitationToken) {
    return <ProjectInvitationForm token={invitationToken} {...props} />;
  }
  if (authConfig.isLoading) {
    return (
      <div className='grid gap-4' aria-busy='true'>
        <Skeleton className='h-10 w-full' />
        <Skeleton className='h-10 w-full' />
        <Skeleton className='h-10 w-full' />
      </div>
    );
  }
  if (authConfig.isError || !authConfig.data) {
    return (
      <Alert variant='destructive'>
        <AlertDescription className='flex flex-wrap items-center justify-between gap-2'>
          <span>{t('commercial.auth.signUp.configError')}</span>
          <Button size='sm' variant='outline' onClick={() => authConfig.refetch()}>
            {t('common.buttons.retry')}
          </Button>
        </AlertDescription>
      </Alert>
    );
  }
  if (authConfig.data.registration_mode === 'closed') {
    return (
      <div className='border-border bg-secondary space-y-2 rounded-lg border px-4 py-3 text-sm' data-testid='sign-up-closed'>
        <p className='font-medium'>{t('commercial.auth.signUp.closedTitle')}</p>
        <p className='text-muted-foreground'>{t('commercial.auth.signUp.closedBody')}</p>
        <Link to='/sign-in' className='text-foreground font-medium underline underline-offset-4'>
          {t('commercial.auth.signInLink')}
        </Link>
      </div>
    );
  }
  return <CommercialSignUpForm config={authConfig.data} referralCode={referralCode} {...props} />;
}

function CommercialSignUpForm({
  config,
  referralCode,
  className,
  ...props
}: SignUpFormProps & { config: AuthConfig; referralCode: string }) {
  const { t, i18n } = useTranslation();
  const router = useRouter();
  const queryClient = useQueryClient();
  const { brand } = usePublicBrand();
  const { setUser, setAccessToken } = useAuthStore((state) => state.auth);
  const { setSelectedProjectId } = useProjectStore();
  const terms = useLegalDoc('terms');
  const privacy = useLegalDoc('privacy');
  const resend = useCooldown();
  const [error, setError] = useState('');
  const [codeSent, setCodeSent] = useState(false);
  const [turnstileToken, setTurnstileToken] = useState<string | null>(null);
  const [turnstileKey, setTurnstileKey] = useState(0);

  const needEmailCode = config.email_verification_required;
  const inviteRequired = config.registration_mode === 'invite_only';
  const siteKey = config.turnstile_enabled ? config.turnstile_site_key : '';
  const schema = createSchema(t, { emailCode: needEmailCode, inviteRequired });
  const form = useForm<FormValues>({
    resolver: zodResolver(schema),
    defaultValues: { email: '', firstName: '', lastName: '', password: '', confirmPassword: '', emailCode: '', inviteCode: referralCode, acceptLegal: false },
  });

  const renewTurnstile = () => {
    if (!siteKey) return;
    setTurnstileToken(null);
    setTurnstileKey((k) => k + 1);
  };
  const missingTurnstile = () => {
    if (siteKey && !turnstileToken) {
      setError(t('commercial.auth.turnstile.required'));
      return true;
    }
    return false;
  };

  const sendCode = useMutation({
    mutationFn: (email: string) =>
      commercialPublicApi.requestEmailCode({
        email,
        purpose: 'register',
        language: i18n.language,
        turnstile_token: turnstileToken ?? undefined,
      }),
    onSuccess: (res) => {
      setCodeSent(true);
      resend.start(res.resend_after_seconds || 60);
    },
    onError: (err) => {
      const info = apiErrorInfo(err);
      if (info.status === 429) resend.start(info.retryAfter ?? 60);
      if (info.code === 'email_verification_disabled' || info.code === 'registration_closed') {
        void queryClient.invalidateQueries({ queryKey: AUTH_CONFIG_QUERY_KEY });
      }
      setError(errorMessage(t, err));
    },
    onSettled: renewTurnstile,
  });

  const register = useMutation({
    mutationFn: (payload: RegisterPayload) => commercialPublicApi.register(payload),
    onSuccess: (response) => {
      setAccessToken(response.token);
      setUser(response.user);
      const rawPid = response.user.projects?.[0]?.projectID as unknown;
      const normalizedPid =
        typeof rawPid === 'string'
          ? rawPid
          : rawPid && typeof rawPid === 'object' && 'type' in rawPid && 'id' in rawPid
            ? `gid://axonhub/${(rawPid as { type: string; id: number }).type}/${(rawPid as { type: string; id: number }).id}`
            : null;
      setSelectedProjectId(normalizedPid);
      toast.success(t('commercial.auth.registerSuccess'));
      router.navigate({ to: '/billing' });
    },
    onError: (err) => {
      const { code } = apiErrorInfo(err);
      const message = errorMessage(t, err);
      switch (code) {
        case 'invalid_email_code':
          form.setError('emailCode', { message });
          return;
        case 'invalid_invite_code':
        case 'invite_code_required':
          if (code === 'invite_code_required') void queryClient.invalidateQueries({ queryKey: AUTH_CONFIG_QUERY_KEY });
          form.setError('inviteCode', { message });
          return;
        case 'legal_outdated':
          void queryClient.invalidateQueries({ queryKey: LEGAL_QUERY_KEY });
          setError(t('commercial.auth.signUp.legalOutdated'));
          return;
        case 'registration_closed':
        case 'email_verification_disabled':
          void queryClient.invalidateQueries({ queryKey: AUTH_CONFIG_QUERY_KEY });
      }
      setError(message);
    },
    onSettled: renewTurnstile,
  });

  async function onSendCode() {
    setError('');
    if (!(await form.trigger('email')) || missingTurnstile()) return;
    sendCode.mutate(form.getValues('email').trim().toLowerCase());
  }

  function onSubmit(values: FormValues) {
    setError('');
    if (missingTurnstile()) return;
    const legalVersions: RegisterPayload['legalVersions'] = {};
    if (terms.data) legalVersions.terms = terms.data.version;
    if (privacy.data) legalVersions.privacy = privacy.data.version;
    register.mutate({
      email: values.email.toLowerCase(),
      firstName: values.firstName,
      lastName: values.lastName,
      password: values.password,
      preferLanguage: i18n.resolvedLanguage || i18n.language || 'zh-CN',
      inviteCode: values.inviteCode || undefined,
      emailCode: needEmailCode ? values.emailCode : undefined,
      turnstileToken: turnstileToken ?? undefined,
      legalVersions,
    });
  }

  const legalPending = terms.isPending || privacy.isPending;
  const legalErrored =
    (terms.isError && apiErrorInfo(terms.error).status !== 404) || (privacy.isError && apiErrorInfo(privacy.error).status !== 404);
  const welcomeMicro = Math.round(brand.welcome_credit_usd * MICRO_USD_PER_USD);

  return (
    <Form {...form}>
      <form onSubmit={form.handleSubmit(onSubmit)} className={cn('grid gap-4', className)} noValidate {...props}>
        {welcomeMicro > 0 && (
          <p className='border-border bg-secondary text-foreground rounded-md border px-4 py-2.5 text-xs font-medium'>
            {t('commercial.auth.welcomeCreditBanner', { amount: formatUSD(welcomeMicro, 2) })}
          </p>
        )}
        {inviteRequired && (
          <p className='border-border bg-secondary text-foreground rounded-md border px-4 py-2.5 text-xs'>
            {t('commercial.auth.signUp.inviteOnlyHint')}
          </p>
        )}

        <FormField
          control={form.control}
          name='email'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('users.form.email')}</FormLabel>
              <FormControl>
                <Input type='email' autoComplete='email' placeholder='name@example.com' className='h-10' data-testid='sign-up-email' {...field} />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
        <div className='grid gap-4 sm:grid-cols-2'>
          <FormField
            control={form.control}
            name='firstName'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('users.form.firstName')}</FormLabel>
                <FormControl>
                  <Input autoComplete='given-name' className='h-10' {...field} />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
          <FormField
            control={form.control}
            name='lastName'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('users.form.lastName')}</FormLabel>
                <FormControl>
                  <Input autoComplete='family-name' className='h-10' {...field} />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
        </div>
        <FormField
          control={form.control}
          name='password'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('users.form.password')}</FormLabel>
              <FormControl>
                <PasswordInput autoComplete='new-password' placeholder='********' className='h-10' {...field} />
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
              <FormLabel>{t('users.form.confirmPassword')}</FormLabel>
              <FormControl>
                <PasswordInput autoComplete='new-password' placeholder='********' className='h-10' {...field} />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
        {needEmailCode && (
          <FormField
            control={form.control}
            name='emailCode'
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
                      data-testid='sign-up-email-code'
                      {...field}
                      onChange={(e) => field.onChange(e.target.value.replace(/\D/g, '').slice(0, 6))}
                    />
                  </FormControl>
                  <Button
                    type='button'
                    variant='outline'
                    className='h-10 shrink-0'
                    disabled={sendCode.isPending || resend.remaining > 0}
                    onClick={onSendCode}
                    data-testid='sign-up-send-code'
                  >
                    {resend.remaining > 0
                      ? t('commercial.auth.signUp.resendIn', { seconds: resend.remaining })
                      : t('commercial.auth.signUp.sendCode')}
                  </Button>
                </div>
                {codeSent && <FormDescription>{t('commercial.auth.signUp.codeSent')}</FormDescription>}
                <FormMessage />
              </FormItem>
            )}
          />
        )}
        <FormField
          control={form.control}
          name='inviteCode'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t(inviteRequired ? 'commercial.auth.signUp.inviteCodeRequiredLabel' : 'commercial.auth.inviteCodeLabel')}</FormLabel>
              <FormControl>
                <Input
                  placeholder={t('commercial.auth.inviteCodePlaceholder')}
                  className='h-10 font-mono uppercase placeholder:font-sans placeholder:normal-case'
                  data-testid='sign-up-invite-code'
                  {...field}
                />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
        {siteKey && <Turnstile key={turnstileKey} siteKey={siteKey} onToken={setTurnstileToken} />}

        <FormField
          control={form.control}
          name='acceptLegal'
          render={({ field }) => (
            <FormItem className='space-y-1' data-testid='sign-up-legal'>
              <div className='flex items-start gap-2'>
                <FormControl>
                  <Checkbox
                    id='sign-up-legal-checkbox'
                    checked={field.value}
                    onCheckedChange={(v) => field.onChange(v === true)}
                    className='mt-0.5'
                    data-testid='sign-up-legal-checkbox'
                  />
                </FormControl>
                <FormLabel htmlFor='sign-up-legal-checkbox' className='text-muted-foreground block text-xs leading-relaxed font-normal'>
                  <Trans
                    i18nKey='commercial.auth.signUp.legalConsent'
                    values={{
                      termsTitle: terms.data?.title || t('commercial.legal.termsTitle'),
                      privacyTitle: privacy.data?.title || t('commercial.legal.privacyTitle'),
                      termsVersion: terms.data ? t('commercial.auth.signUp.legalVersion', { version: terms.data.version }) : '',
                      privacyVersion: privacy.data ? t('commercial.auth.signUp.legalVersion', { version: privacy.data.version }) : '',
                    }}
                    components={{
                      terms: <Link to='/terms' target='_blank' className='text-foreground font-medium underline underline-offset-4' />,
                      privacy: <Link to='/privacy' target='_blank' className='text-foreground font-medium underline underline-offset-4' />,
                    }}
                  />
                </FormLabel>
              </div>
              <FormMessage />
            </FormItem>
          )}
        />

        {error && (
          <p role='alert' className='text-destructive text-sm' data-testid='sign-up-error'>
            {error}
          </p>
        )}

        <Button
          type='submit'
          className='mt-1 h-10 w-full rounded-md font-medium'
          disabled={register.isPending || legalPending || legalErrored}
          data-testid='sign-up-submit'
        >
          {register.isPending ? t('common.buttons.processing') : t('commercial.auth.registerSubmit')}
        </Button>
      </form>
    </Form>
  );
}

const invitationSchema = (t: (key: string) => string) =>
  z
    .object({
      email: z
        .string()
        .trim()
        .min(1, { message: t('auth.signIn.validation.emailRequired') })
        .pipe(z.email({ message: t('auth.signIn.validation.emailInvalid') })),
      firstName: z.string().trim().min(1, { message: t('commercial.auth.signUp.firstNameRequired') }),
      lastName: z.string().trim(),
      password: z
        .string()
        .min(7, { message: t('commercial.auth.signUp.passwordMin') })
        .refine((v) => utf8Length(v) <= 72, { message: t('commercial.auth.signUp.passwordMax') }),
      confirmPassword: z.string(),
    })
    .refine((data) => data.password === data.confirmPassword, {
      message: t('commercial.auth.signUp.passwordsMismatch'),
      path: ['confirmPassword'],
    });

/** Upstream project invitation (?invite=token): joins an existing project instead of opening a wallet. */
function ProjectInvitationForm({ token, className, ...props }: SignUpFormProps & { token: string }) {
  const { t } = useTranslation();
  const router = useRouter();
  const { setUser, setAccessToken } = useAuthStore((state) => state.auth);
  const { setSelectedProjectId } = useProjectStore();
  const invitation = useQuery({ queryKey: ['invitation', token], queryFn: () => authApi.getInvitation(token), retry: false });
  const schema = invitationSchema(t);
  const form = useForm<z.infer<typeof schema>>({
    resolver: zodResolver(schema),
    defaultValues: { email: '', firstName: '', lastName: '', password: '', confirmPassword: '' },
  });
  const register = useMutation({
    mutationFn: (values: z.infer<typeof schema>) =>
      authApi.registerInvitation(token, {
        email: values.email,
        firstName: values.firstName,
        lastName: values.lastName || '-',
        password: values.password,
      }),
    onSuccess: (response) => {
      setAccessToken(response.token);
      setUser(response.user);
      setSelectedProjectId(response.user.projects[0]?.projectID ?? null);
      toast.success(t('users.messages.invitationRegistrationSuccess'));
      router.navigate({ to: '/project/playground' });
    },
    onError: (err) => toast.error(errorMessage(t, err)),
  });

  if (invitation.isLoading) {
    return <Skeleton className='h-10 w-full' />;
  }
  if (invitation.isError || !invitation.data) {
    return (
      <p role='alert' className='border-destructive/20 bg-destructive/5 text-destructive rounded-lg border px-4 py-3 text-sm'>
        {t('users.invitation.invalid')}
      </p>
    );
  }

  return (
    <Form {...form}>
      <form onSubmit={form.handleSubmit((values) => register.mutate(values))} className={cn('grid gap-4', className)} noValidate {...props}>
        <p className='border-border bg-secondary text-foreground rounded-md border px-4 py-3 text-sm font-medium'>
          {t('users.invitation.joinProject', { projectName: invitation.data.projectName })}
        </p>
        <FormField
          control={form.control}
          name='email'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('users.form.email')}</FormLabel>
              <FormControl>
                <Input type='email' autoComplete='email' placeholder='name@example.com' className='h-10' {...field} />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
        <div className='grid gap-4 sm:grid-cols-2'>
          <FormField
            control={form.control}
            name='firstName'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('users.form.firstName')}</FormLabel>
                <FormControl>
                  <Input autoComplete='given-name' className='h-10' {...field} />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
          <FormField
            control={form.control}
            name='lastName'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('users.form.lastName')}</FormLabel>
                <FormControl>
                  <Input autoComplete='family-name' className='h-10' {...field} />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
        </div>
        <FormField
          control={form.control}
          name='password'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('users.form.password')}</FormLabel>
              <FormControl>
                <PasswordInput autoComplete='new-password' placeholder='********' className='h-10' {...field} />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
        <FormField
          control={form.control}
          name='confirmPassword'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('users.form.confirmPassword')}</FormLabel>
              <FormControl>
                <PasswordInput autoComplete='new-password' placeholder='********' className='h-10' {...field} />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
        <Button type='submit' className='mt-2 h-10 w-full rounded-md font-medium' disabled={register.isPending}>
          {register.isPending ? t('common.buttons.processing') : t('commercial.auth.registerSubmit')}
        </Button>
      </form>
    </Form>
  );
}
