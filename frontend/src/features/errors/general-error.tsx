// 职责: 路由渲染出错时的兜底页（也是 /500），提示出错并给出返回上一页和回首页。
// 关联文件:
//   frontend/src/routes/__root.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
import { useNavigate, useRouter } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { Button } from '@/components/ui/button';

interface GeneralErrorProps extends React.HTMLAttributes<HTMLDivElement> {
  minimal?: boolean;
}

export default function GeneralError({ className, minimal = false }: GeneralErrorProps) {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { history } = useRouter();
  return (
    <div className={cn('h-svh w-full', className)}>
      <div className='m-auto flex h-full w-full flex-col items-center justify-center gap-2'>
        {!minimal && <h1 className='text-[7rem] leading-tight font-bold'>500</h1>}
        <span className='font-medium'>{t('commercial.errors.generalTitle')}</span>
        <p className='text-muted-foreground text-center'>{t('commercial.errors.generalSubtitle')}</p>
        {!minimal && (
          <div className='mt-6 flex gap-4'>
            <Button variant='outline' onClick={() => history.go(-1)}>
              {t('commercial.errors.goBack')}
            </Button>
            <Button onClick={() => navigate({ to: '/' })}>{t('commercial.errors.goHome')}</Button>
          </div>
        )}
      </div>
    </div>
  );
}
