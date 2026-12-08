import { useTranslation } from 'react-i18next';
import { usePublicBrand } from '@/config/brand';
import AuthLayout from '../auth-layout';
import TwoColumnAuth from '../components/two-column-auth';
import AnimatedLineBackground from '../sign-in/components/animated-line-background';
import { InitializationForm } from './components/initialization-form';

export default function Initialization() {
  const { t } = useTranslation();
  const { displayName } = usePublicBrand();

  return (
    <AuthLayout>
      <AnimatedLineBackground key='optimized-layout' />
      <TwoColumnAuth
        title={t('commercial.auth.initTitle', { brand: displayName })}
        description={t('commercial.auth.initDescription', { brand: displayName })}
        rightMaxWidthClassName='max-w-2xl'
      >
        <InitializationForm />
      </TwoColumnAuth>
    </AuthLayout>
  );
}
