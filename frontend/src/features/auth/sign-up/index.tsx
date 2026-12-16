// 职责: 注册页外框：按是否带上游项目邀请 (?invite=) 切换标题，表单本身见 sign-up-form。
// 关联文件:
//   frontend/src/features/auth/sign-up/components/sign-up-form.tsx
//   frontend/src/features/auth/components/two-column-auth.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
import { useState } from 'react';
import { Link } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import AuthLayout from '../auth-layout';
import TwoColumnAuth from '../components/two-column-auth';
import AnimatedLineBackground from '../sign-in/components/animated-line-background';
import { SignUpForm } from './components/sign-up-form';

export default function SignUp() {
  const { t } = useTranslation();
  const [hasInvitation] = useState(() => Boolean(new URLSearchParams(window.location.search).get('invite')));

  return (
    <AuthLayout>
      <AnimatedLineBackground key='invitation-registration' />
      <TwoColumnAuth
        title={hasInvitation ? t('users.invitation.registrationTitle') : t('commercial.auth.registerTitle')}
        description={
          <>
            {hasInvitation ? t('users.invitation.registrationDescription') : t('commercial.auth.alreadyHaveAccount')}{' '}
            <Link to='/sign-in' className='text-foreground font-medium underline underline-offset-4 hover:opacity-80'>
              {t('commercial.auth.signInLink')}
            </Link>
          </>
        }
        rightMaxWidthClassName='max-w-xl'
      >
        <SignUpForm />
      </TwoColumnAuth>
    </AuthLayout>
  );
}
