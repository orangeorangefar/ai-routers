import { useNavigate } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';

export default function MaintenanceError() {
  const { t } = useTranslation();
  const navigate = useNavigate();
  return (
    <div className='h-svh'>
      <div className='m-auto flex h-full w-full flex-col items-center justify-center gap-2'>
        <h1 className='text-[7rem] leading-tight font-bold'>503</h1>
        <span className='font-medium'>{t('commercial.errors.maintenanceTitle')}</span>
        <p className='text-muted-foreground text-center'>{t('commercial.errors.maintenanceSubtitle')}</p>
        <div className='mt-6 flex gap-4'>
          <Button variant='outline' onClick={() => window.location.reload()}>
            {t('commercial.errors.reload')}
          </Button>
          <Button onClick={() => navigate({ to: '/' })}>{t('commercial.errors.goHome')}</Button>
        </div>
      </div>
    </div>
  );
}
