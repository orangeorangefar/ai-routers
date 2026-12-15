// 职责: 找回密码页：邮箱验证码 + 新密码两步重设，沿用登录页的双栏布局。
// 关联文件:
//   frontend/src/features/auth/forgot-password/components/forgot-password-form.tsx
//   frontend/src/features/auth/components/two-column-auth.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
import { Link } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import AuthLayout from '../auth-layout';
import TwoColumnAuth from '../components/two-column-auth';
import { ForgotPasswordForm } from './components/forgot-password-form';

export default function ForgotPassword() {
  const { t } = useTranslation();
  return (
    <AuthLayout>
      <TwoColumnAuth
        title={t('commercial.auth.forgot.title')}
        description={t('commercial.auth.forgot.description')}
        rightFooter={
          <p className='text-muted-foreground text-xs sm:text-sm'>
            <Link to='/sign-in' className='text-foreground font-medium underline underline-offset-4 hover:opacity-80'>
              {t('commercial.auth.forgot.backToSignIn')}
            </Link>
          </p>
        }
      >
        <ForgotPasswordForm />
      </TwoColumnAuth>
    </AuthLayout>
  );
}
