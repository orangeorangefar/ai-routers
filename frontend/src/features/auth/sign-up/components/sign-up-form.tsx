// 职责: 实现双模式注册表单：既兼容上游项目邀请链接 (?invite=)，也支持商业化公开自助注册（含可选推荐邀请码 ?ref=）。
// 关联文件:
//   frontend/src/features/auth/sign-up/index.tsx
//   frontend/src/features/commercial/api.ts
//   frontend/src/config/brand.ts
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json

import { HTMLAttributes, useEffect, useState } from 'react';
import { z } from 'zod';
import { useForm } from 'react-hook-form';
import { zodResolver } from '@hookform/resolvers/zod';
import { useRouter } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { cn } from '@/lib/utils';
import { authApi } from '@/lib/api-client';
import { usePublicBrand } from '@/config/brand';
import { commercialPublicApi } from '@/features/commercial/api';
import { useAuthStore } from '@/stores/authStore';
import { useProjectStore } from '@/stores/projectStore';
import { Button } from '@/components/ui/button';
import { Form, FormControl, FormField, FormItem, FormLabel, FormMessage } from '@/components/ui/form';
import { Input } from '@/components/ui/input';
import { PasswordInput } from '@/components/password-input';

type SignUpFormProps = HTMLAttributes<HTMLFormElement>;

const formSchema = z
  .object({
    email: z.string().email(),
    firstName: z.string().min(1),
    lastName: z.string().optional(),
    password: z.string().min(7),
    confirmPassword: z.string(),
    inviteCode: z.string().optional(),
  })
  .refine((data) => data.password === data.confirmPassword, {
    message: "Passwords don't match.",
    path: ['confirmPassword'],
  });

export function SignUpForm({ className, ...props }: SignUpFormProps) {
  const { t, i18n } = useTranslation();
  const router = useRouter();
  const { brand } = usePublicBrand();
  const { setUser, setAccessToken } = useAuthStore((state) => state.auth);
  const { setSelectedProjectId } = useProjectStore();

  const searchParams = typeof window !== 'undefined' ? new URLSearchParams(window.location.search) : new URLSearchParams();
  const invitationToken = searchParams.get('invite');
  const referralCode = searchParams.get('ref') || '';

  const [projectName, setProjectName] = useState('');
  const [invitationError, setInvitationError] = useState('');
  const [isLoadingInvitation, setIsLoadingInvitation] = useState(Boolean(invitationToken));

  const form = useForm<z.infer<typeof formSchema>>({
    resolver: zodResolver(formSchema),
    defaultValues: {
      email: '',
      firstName: '',
      lastName: '',
      password: '',
      confirmPassword: '',
      inviteCode: referralCode,
    },
  });

  useEffect(() => {
    if (!invitationToken) {
      return;
    }

    authApi
      .getInvitation(invitationToken)
      .then((invitation) => {
        setProjectName(invitation.projectName);
      })
      .catch((error) => setInvitationError(error instanceof Error ? error.message : t('users.invitation.invalid')))
      .finally(() => setIsLoadingInvitation(false));
  }, [invitationToken, t]);

  const onSubmit = async (values: z.infer<typeof formSchema>) => {
    try {
      if (invitationToken) {
        if (invitationError) return;
        const response = await authApi.registerInvitation(invitationToken, {
          email: values.email,
          firstName: values.firstName,
          lastName: values.lastName || '-',
          password: values.password,
        });
        setAccessToken(response.token);
        setUser(response.user);
        setSelectedProjectId(response.user.projects[0]?.projectID ?? null);
        toast.success(t('users.messages.invitationRegistrationSuccess'));
        router.navigate({ to: '/project/playground' });
        return;
      }

      const response = await commercialPublicApi.register({
        email: values.email,
        firstName: values.firstName,
        lastName: values.lastName || '',
        password: values.password,
        preferLanguage: i18n.resolvedLanguage || i18n.language || 'zh-CN',
        inviteCode: values.inviteCode?.trim() || undefined,
      });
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
    } catch (error) {
      toast.error(error instanceof Error ? error.message : t('common.errors.internalServerError'));
    }
  };

  if (invitationToken && isLoadingInvitation) {
    return (
      <p className='border-border bg-secondary text-muted-foreground rounded-md border px-4 py-3 text-sm'>
        {t('common.buttons.processing')}
      </p>
    );
  }

  if (invitationToken && invitationError) {
    return <p className='border-destructive/20 bg-destructive/5 text-destructive rounded-lg border px-4 py-3 text-sm'>{invitationError}</p>;
  }

  if (!invitationToken && !brand.allow_self_registration) {
    return (
      <p className='border-destructive/20 bg-destructive/5 text-destructive rounded-lg border px-4 py-3 text-sm'>
        {t('commercial.auth.registrationDisabled')}
      </p>
    );
  }

  return (
    <Form {...form}>
      <form onSubmit={form.handleSubmit(onSubmit)} className={cn('grid gap-4', className)} {...props}>
        {invitationToken ? (
          <p className='border-border bg-secondary text-foreground rounded-md border px-4 py-3 text-sm font-medium'>
            {t('users.invitation.joinProject', { projectName })}
          </p>
        ) : (
          brand.welcome_credit_usd > 0 && (
            <p className='border-border bg-secondary text-foreground rounded-md border px-4 py-2.5 text-xs font-medium'>
              {t('commercial.auth.welcomeCreditBanner', { amount: brand.welcome_credit_usd.toFixed(2) })}
            </p>
          )
        )}

        <FormField
          control={form.control}
          name='email'
          render={({ field }) => (
            <FormItem>
              <FormLabel>{t('users.form.email')}</FormLabel>
              <FormControl>
                <Input type='email' placeholder='name@example.com' className='h-10' {...field} />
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
                  <Input className='h-10' {...field} />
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
                  <Input className='h-10' {...field} />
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
                <PasswordInput placeholder='********' className='h-10' {...field} />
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
                <PasswordInput placeholder='********' className='h-10' {...field} />
              </FormControl>
              <FormMessage />
            </FormItem>
          )}
        />
        {!invitationToken && (
          <FormField
            control={form.control}
            name='inviteCode'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('commercial.auth.inviteCodeLabel')}</FormLabel>
                <FormControl>
                  <Input
                    placeholder={t('commercial.auth.inviteCodePlaceholder')}
                    className='h-10 font-mono uppercase placeholder:font-sans placeholder:normal-case'
                    {...field}
                  />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />
        )}
        <Button className='mt-2 h-10 w-full rounded-md font-medium' disabled={form.formState.isSubmitting}>
          {form.formState.isSubmitting ? t('common.buttons.processing') : t('users.invitation.registerButton')}
        </Button>
      </form>
    </Form>
  );
}
