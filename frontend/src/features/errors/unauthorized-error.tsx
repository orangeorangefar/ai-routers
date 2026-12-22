import { useNavigate, useRouter } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';

export default function UnauthorisedError() {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { history } = useRouter();
  return (
    <div className='h-svh'>
      <div className='m-auto flex h-full w-full flex-col items-center justify-center gap-2'>
        <h1 className='text-[7rem] leading-tight font-bold'>401</h1>
        <span className='font-medium'>{t('commercial.errors.unauthorizedTitle')}</span>
        <p className='text-muted-foreground text-center'>{t('commercial.errors.unauthorizedSubtitle')}</p>
        <div className='mt-6 flex gap-4'>
          <Button variant='outline' onClick={() => history.go(-1)}>
            {t('commercial.errors.goBack')}
          </Button>
          <Button onClick={() => navigate({ to: '/' })}>{t('commercial.errors.goHome')}</Button>
        </div>
      </div>
    </div>
  );
}
