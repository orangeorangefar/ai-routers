// 职责: 关键词审核命中记录：分页查看命中的用户、请求、规则与处理方式，并跳到设置页编辑规则。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   frontend/src/features/commercial/admin/settings-tab.tsx
//   internal/commercial/handlers_accounts.go
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
import { useState } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { adminApi } from './admin-api';
import { formatTime } from './hooks';
import { PAGE_SIZE, Pager, QueryRows, StatusBadge } from './shared';

export function ModerationTab({ onOpenSettings }: { onOpenSettings: () => void }) {
  const { t } = useTranslation();
  const [page, setPage] = useState(0);
  const hits = useQuery({
    queryKey: ['commercial-admin', 'moderation-hits', page],
    queryFn: () => adminApi.listModerationHits(PAGE_SIZE, page * PAGE_SIZE),
    placeholderData: keepPreviousData,
  });
  const items = hits.data?.items ?? [];

  return (
    <Card>
      <CardHeader className='flex flex-wrap items-start justify-between gap-3'>
        <div className='min-w-0 space-y-1.5'>
          <CardTitle>{t('commercialAdmin.tabs.moderation')}</CardTitle>
          <CardDescription>{t('commercialAdmin.moderation.desc')}</CardDescription>
        </div>
        <Button size='sm' variant='outline' onClick={onOpenSettings}>
          {t('commercialAdmin.moderation.editRules')}
        </Button>
      </CardHeader>
      <CardContent>
        <div className='overflow-x-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t('commercialAdmin.common.time')}</TableHead>
                <TableHead>{t('commercialAdmin.common.user')}</TableHead>
                <TableHead>{t('commercialAdmin.moderation.request')}</TableHead>
                <TableHead>{t('commercialAdmin.moderation.rule')}</TableHead>
                <TableHead>{t('commercialAdmin.moderation.action')}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              <QueryRows query={hits} colSpan={5} count={items.length} empty={t('commercialAdmin.moderation.empty')}>
                {items.map((h) => (
                  <TableRow key={h.id}>
                    <TableCell className='text-muted-foreground font-mono text-xs'>{formatTime(h.created_at)}</TableCell>
                    <TableCell className='text-xs'>
                      {h.user_email && `${h.user_email} `}
                      <span className='text-muted-foreground font-mono'>#{h.user_id}</span>
                    </TableCell>
                    <TableCell className='max-w-56 truncate font-mono text-xs' title={h.request_id}>
                      {h.request_id || '-'}
                    </TableCell>
                    <TableCell className='max-w-72 truncate font-mono text-xs' title={h.rule}>
                      {h.rule}
                    </TableCell>
                    <TableCell>
                      <StatusBadge status={h.action} />
                    </TableCell>
                  </TableRow>
                ))}
              </QueryRows>
            </TableBody>
          </Table>
        </div>
        <Pager page={page} total={hits.data?.total ?? 0} onPage={setPage} />
      </CardContent>
    </Card>
  );
}
