import { Link } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import AuthLayout from '../auth-layout';
import TwoColumnAuth from '../components/two-column-auth';
import AnimatedLineBackground from '../sign-in/components/animated-line-background';
import { SignUpForm } from './components/sign-up-form';

export default function SignUp() {
  const { t } = useTranslation();
  const hasInvitation = typeof window !== 'undefined' && Boolean(new URLSearchParams(window.location.search).get('invite'));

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
        rightFooter={
          <p className='text-muted-foreground text-xs leading-relaxed sm:text-sm'>
            {t('commercial.auth.termsFooterPrefix')}{' '}
            <Link to='/terms' className='text-foreground font-medium underline underline-offset-4 hover:opacity-80'>
              {t('commercial.legal.termsTitle')}
            </Link>{' '}
            {t('commercial.auth.termsFooterAnd')}{' '}
            <Link to='/privacy' className='text-foreground font-medium underline underline-offset-4 hover:opacity-80'>
              {t('commercial.legal.privacyTitle')}
            </Link>
            {t('commercial.auth.termsFooterSuffix')}
          </p>
        }
        rightMaxWidthClassName='max-w-xl'
      >
        <SignUpForm />
      </TwoColumnAuth>
    </AuthLayout>
  );
}
