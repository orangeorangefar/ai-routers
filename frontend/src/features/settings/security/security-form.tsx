import { useState } from 'react';
import { useForm } from 'react-hook-form';
import type { TFunction } from 'i18next';
import { useTranslation } from 'react-i18next';
import { zodResolver } from '@hookform/resolvers/zod';
import { toast } from 'sonner';
import { z } from 'zod';

import { Button } from '@/components/ui/button';
import { Form, FormControl, FormField, FormItem, FormLabel, FormMessage } from '@/components/ui/form';
import { Input } from '@/components/ui/input';
import { useAuthStore } from '@/stores/authStore';
import { graphqlRequest, GraphQLRequestError } from '@/gql/graphql';
import { UPDATE_MY_PASSWORD_MUTATION } from '@/gql/users';
import { passwordRetryMinutes, TOO_MANY_ATTEMPTS } from './password-attempts';

const getFormSchema = (hasPassword: boolean, t: TFunction) => {
  const schema = z.object({
    oldPassword: hasPassword ? z.string().min(1, t('security.validation.oldPasswordRequired')) : z.string().optional(),
    newPassword: z.string().min(8, t('security.validation.newPasswordMinLength')),
    confirmPassword: z.string().min(1, t('security.validation.confirmPasswordRequired')),
  }).refine((data) => data.newPassword === data.confirmPassword, {
    message: t('security.validation.passwordMismatch'),
    path: ['confirmPassword'],
  });
  return schema;
};

type FormValues = {
    oldPassword?: string;
    newPassword: string;
    confirmPassword: string;
};

export default function SecurityForm() {
  const { t } = useTranslation();
  const [isUpdating, setIsUpdating] = useState(false);
  // Shown under the form while password checks are locked after too many wrong old passwords.
  const [lockoutHint, setLockoutHint] = useState<string | null>(null);
  const user = useAuthStore((state) => state.auth.user);

  const hasPassword = user?.hasPassword ?? true;
  const formSchema = getFormSchema(hasPassword, t);

  const form = useForm<FormValues>({
    resolver: zodResolver(formSchema) as any,
    defaultValues: {
      oldPassword: '',
      newPassword: '',
      confirmPassword: '',
    },
  });

  const onSubmit = async (data: FormValues) => {
    setIsUpdating(true);
    setLockoutHint(null);
    try {
      if (!user) {
        throw new Error('User not loaded');
      }

      await graphqlRequest(UPDATE_MY_PASSWORD_MUTATION, {
        input: {
          oldPassword: hasPassword ? data.oldPassword : null,
          newPassword: data.newPassword,
        },
      });

      toast.success(t('security.messages.passwordChangeSuccess'));
      form.reset();
    } catch (error: any) {
      if (error instanceof GraphQLRequestError && error.extensions?.code === TOO_MANY_ATTEMPTS) {
        const minutes = passwordRetryMinutes(error.message);
        const hint = minutes ? t('security.messages.tooManyAttempts', { minutes }) : t('security.messages.tooManyAttemptsLater');
        setLockoutHint(hint);
        toast.error(hint);
        return;
      }
      toast.error(
        t('security.messages.passwordChangeError', {
          error: error.response?.errors?.[0]?.message || error.message || t('common.errors.unknownError'),
        }),
      );
    } finally {
      setIsUpdating(false);
    }
  };

  return (
    <div className='space-y-8'>
      <Form {...form}>
        <form onSubmit={form.handleSubmit(onSubmit)} className='space-y-6'>
          <h3 className='text-lg font-medium'>
            {hasPassword ? t('security.password.changeTitle') : t('security.password.setTitle')}
          </h3>
          
          {hasPassword && (
            <FormField
              control={form.control}
              name='oldPassword'
              render={({ field }) => (
                <FormItem>
                  <FormLabel>{t('security.password.oldPassword')}</FormLabel>
                  <FormControl>
                    <Input type='password' placeholder='********' {...field} />
                  </FormControl>
                  <FormMessage />
                </FormItem>
              )}
            />
          )}

          <FormField
            control={form.control}
            name='newPassword'
            render={({ field }) => (
              <FormItem>
                <FormLabel>{t('security.password.newPassword')}</FormLabel>
                <FormControl>
                  <Input type='password' placeholder='********' {...field} />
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
                <FormLabel>{t('security.password.confirmPassword')}</FormLabel>
                <FormControl>
                  <Input type='password' placeholder='********' {...field} />
                </FormControl>
                <FormMessage />
              </FormItem>
            )}
          />

          {lockoutHint && (
            <p role='alert' className='text-destructive text-sm'>
              {lockoutHint}
            </p>
          )}

          <div>
            <Button type='submit' disabled={isUpdating}>
              {isUpdating 
                ? t('common.buttons.saving') 
                : (hasPassword 
                    ? t('security.password.changeButton') 
                    : t('security.password.setButton'))}
            </Button>
          </div>
        </form>
      </Form>
    </div>
  );
}
