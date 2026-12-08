import { Link, useSearch } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { usePublicBrand } from '@/config/brand';
import AuthLayout from '../auth-layout';
import TwoColumnAuth from '../components/two-column-auth';
import AnimatedLineBackground from './components/animated-line-background';
import { UserAuthForm } from './components/user-auth-form';

export default function SignIn() {
  const { t } = useTranslation();
  const { brand, displayName } = usePublicBrand();
  const { redirect } = useSearch({ from: '/(auth)/sign-in' });

  return (
    <AuthLayout>
      <div data-testid='sign-in-animation-layer'>
        <AnimatedLineBackground key='optimized-layout' />
      </div>
      <TwoColumnAuth
        title={t('commercial.auth.signInTitle', { brand: displayName })}
        description={t('commercial.auth.signInSubtitle', { brand: displayName })}
        rightFooter={
          <div className='text-muted-foreground space-y-2 text-xs leading-relaxed sm:text-sm'>
            {brand.allow_self_registration && (
              <p>
                {t('commercial.auth.noAccount')}{' '}
                <Link to='/sign-up' className='text-foreground font-medium underline underline-offset-4 hover:opacity-80'>
                  {t('commercial.auth.createAccount')}
                </Link>
              </p>
            )}
            <p>{t('commercial.auth.signInAgreement', { brand: displayName })}</p>
          </div>
        }
      >
        <UserAuthForm redirect={redirect} />
      </TwoColumnAuth>
    </AuthLayout>
  );
}
