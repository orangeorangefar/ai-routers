// 职责: 站内公告管理：分页列表，新建/编辑（中英标题与正文、级别、生效时间段、启用）、Markdown 预览和删除确认。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   frontend/src/features/commercial/admin/shared.tsx
//   internal/commercial/site.go
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   正文是纯文本或 Markdown，预览不渲染原始 HTML；PUT 整体替换，编辑时要带上全部字段。
import { useState } from 'react';
import { keepPreviousData, useMutation, useQuery } from '@tanstack/react-query';
import { Pencil, Pin, Plus, Trash2 } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { ConfirmDialog } from '@/components/confirm-dialog';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { Textarea } from '@/components/ui/textarea';
import { adminApi, type Announcement, type AnnouncementInput } from './admin-api';
import { formatTime, useAdminErrors, useRefreshAdmin } from './hooks';
import { FormField, MarkdownPreview, PAGE_SIZE, Pager, QueryRows, StatusBadge } from './shared';
import { fromLocalInput, toLocalInput } from './utils';

const LEVELS: Announcement['level'][] = ['info', 'warning', 'critical'];
const TITLE_MAX = 200;
const BODY_MAX = 10000;
const MIN_TIME = Date.UTC(1971, 0, 1);
const MAX_TIME = Date.UTC(2038, 0, 18);
const LANG_FIELDS = {
  zh: { title: 'title_zh', body: 'body_zh' },
  en: { title: 'title_en', body: 'body_en' },
} as const;

export function AnnouncementsTab() {
  const { t, i18n } = useTranslation();
  const { toastError } = useAdminErrors();
  const refresh = useRefreshAdmin();
  const [page, setPage] = useState(0);
  const [editing, setEditing] = useState<Announcement | 'new' | null>(null);
  const [toDelete, setToDelete] = useState<Announcement | null>(null);

  const list = useQuery({
    queryKey: ['commercial-admin', 'announcements', page],
    queryFn: () => adminApi.listAnnouncements(PAGE_SIZE, page * PAGE_SIZE),
    placeholderData: keepPreviousData,
  });
  const items = list.data?.items ?? [];
  const zh = i18n.language.startsWith('zh');

  const remove = useMutation({
    mutationFn: (id: number) => adminApi.deleteAnnouncement(id),
    onSuccess: () => {
      setToDelete(null);
      toast.success(t('commercialAdmin.announcements.deleted'));
      refresh();
    },
    onError: (e) => {
      setToDelete(null);
      toastError(e, t('common.buttons.delete'));
    },
  });

  return (
    <Card>
      <CardHeader className='flex flex-wrap items-start justify-between gap-3'>
        <div className='min-w-0 space-y-1.5'>
          <CardTitle>{t('commercialAdmin.tabs.announcements')}</CardTitle>
          <CardDescription>{t('commercialAdmin.announcements.desc')}</CardDescription>
        </div>
        <Button size='sm' className='gap-1.5' onClick={() => setEditing('new')}>
          <Plus className='size-4' />
          {t('commercialAdmin.announcements.create')}
        </Button>
      </CardHeader>
      <CardContent>
        <div className='overflow-x-auto rounded-md border'>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t('commercialAdmin.announcements.titleCol')}</TableHead>
                <TableHead>{t('commercialAdmin.announcements.level')}</TableHead>
                <TableHead>{t('commercialAdmin.common.status')}</TableHead>
                <TableHead>{t('commercialAdmin.announcements.window')}</TableHead>
                <TableHead>{t('commercialAdmin.common.updatedAt')}</TableHead>
                <TableHead>{t('commercialAdmin.common.actions')}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              <QueryRows query={list} colSpan={6} count={items.length} empty={t('commercialAdmin.announcements.empty')}>
                {items.map((a) => (
                  <TableRow key={a.id}>
                    <TableCell className='max-w-72 truncate text-sm font-medium'>
                      <span className='inline-flex items-center gap-1.5'>
                        {a.pinned && (
                          <Badge variant='secondary' className='gap-1 px-1.5 py-0 text-[10px]'>
                            <Pin className='size-2.5' aria-hidden='true' />
                            {t('commercialAdmin.announcements.pinned')}
                          </Badge>
                        )}
                        <span className='truncate'>{(zh ? a.title_zh || a.title_en : a.title_en || a.title_zh) || '-'}</span>
                      </span>
                    </TableCell>
                    <TableCell>
                      <StatusBadge status={a.level} />
                    </TableCell>
                    <TableCell className='text-xs'>{a.enabled ? t('commercialAdmin.common.enabled') : t('commercialAdmin.common.disabled')}</TableCell>
                    <TableCell className='text-muted-foreground font-mono text-xs'>
                      {a.starts_at ? formatTime(a.starts_at) : t('commercialAdmin.announcements.now')} → {a.ends_at ? formatTime(a.ends_at) : t('commercialAdmin.announcements.forever')}
                    </TableCell>
                    <TableCell className='text-muted-foreground font-mono text-xs'>{formatTime(a.updated_at)}</TableCell>
                    <TableCell>
                      <div className='flex'>
                        <Button size='icon' variant='ghost' className='size-8' aria-label={t('common.buttons.edit')} title={t('common.buttons.edit')} onClick={() => setEditing(a)}>
                          <Pencil className='size-3.5' />
                        </Button>
                        <Button
                          size='icon'
                          variant='ghost'
                          className='size-8'
                          aria-label={t('common.buttons.delete')}
                          title={t('common.buttons.delete')}
                          onClick={() => setToDelete(a)}
                        >
                          <Trash2 className='text-destructive size-3.5' />
                        </Button>
                      </div>
                    </TableCell>
                  </TableRow>
                ))}
              </QueryRows>
            </TableBody>
          </Table>
        </div>
        <Pager page={page} total={list.data?.total ?? 0} onPage={setPage} />
      </CardContent>

      {editing && <AnnouncementDialog announcement={editing === 'new' ? null : editing} onClose={() => setEditing(null)} />}
      <ConfirmDialog
        open={toDelete !== null}
        onOpenChange={(v) => !v && setToDelete(null)}
        title={t('commercialAdmin.announcements.deleteTitle')}
        desc={t('commercialAdmin.announcements.deleteDesc')}
        cancelBtnText={t('common.buttons.cancel')}
        confirmText={t('common.buttons.delete')}
        destructive
        isLoading={remove.isPending}
        handleConfirm={() => toDelete && remove.mutate(toDelete.id)}
      />
    </Card>
  );
}

function AnnouncementDialog({ announcement, onClose }: { announcement: Announcement | null; onClose: () => void }) {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const refresh = useRefreshAdmin();
  const [form, setForm] = useState({
    title_zh: announcement?.title_zh ?? '',
    title_en: announcement?.title_en ?? '',
    body_zh: announcement?.body_zh ?? '',
    body_en: announcement?.body_en ?? '',
    level: announcement?.level ?? 'info',
    starts: toLocalInput(announcement?.starts_at),
    ends: toLocalInput(announcement?.ends_at),
    enabled: announcement?.enabled ?? true,
    pinned: announcement?.pinned ?? false,
  });
  const set = <K extends keyof typeof form>(key: K, value: (typeof form)[K]) => setForm((f) => ({ ...f, [key]: value }));

  const runes = (s: string) => [...s].length;
  const starts = fromLocalInput(form.starts);
  const ends = fromLocalInput(form.ends);
  const inRange = (iso: string | null) => iso === null || (Date.parse(iso) >= MIN_TIME && Date.parse(iso) <= MAX_TIME);
  const errors = {
    title: !form.title_zh.trim() && !form.title_en.trim() ? t('commercialAdmin.announcements.titleRequired') : undefined,
    title_zh: runes(form.title_zh) > TITLE_MAX ? t('commercialAdmin.common.tooLong', { max: TITLE_MAX }) : undefined,
    title_en: runes(form.title_en) > TITLE_MAX ? t('commercialAdmin.common.tooLong', { max: TITLE_MAX }) : undefined,
    body_zh: runes(form.body_zh) > BODY_MAX ? t('commercialAdmin.common.tooLong', { max: BODY_MAX }) : undefined,
    body_en: runes(form.body_en) > BODY_MAX ? t('commercialAdmin.common.tooLong', { max: BODY_MAX }) : undefined,
    window:
      !inRange(starts) || !inRange(ends)
        ? t('commercialAdmin.announcements.windowRange')
        : starts && ends && ends <= starts
          ? t('commercialAdmin.announcements.windowOrder')
          : undefined,
  };
  const valid = Object.values(errors).every((e) => !e);

  const save = useMutation({
    mutationFn: () => {
      const input: AnnouncementInput = {
        title_zh: form.title_zh.trim(),
        title_en: form.title_en.trim(),
        body_zh: form.body_zh,
        body_en: form.body_en,
        level: form.level,
        starts_at: starts,
        ends_at: ends,
        enabled: form.enabled,
        pinned: form.pinned,
      };
      return announcement ? adminApi.updateAnnouncement(announcement.id, input) : adminApi.createAnnouncement(input);
    },
    onSuccess: () => {
      toast.success(t('commercialAdmin.announcements.saved'));
      refresh();
      onClose();
    },
    onError: (e) => toastError(e, t('common.buttons.save')),
  });

  return (
    <Dialog open onOpenChange={(v) => !v && !save.isPending && onClose()}>
      <DialogContent className='sm:max-w-3xl'>
        <DialogHeader>
          <DialogTitle>{announcement ? t('commercialAdmin.announcements.edit') : t('commercialAdmin.announcements.create')}</DialogTitle>
        </DialogHeader>
        <Tabs defaultValue='zh' className='gap-4'>
          <TabsList>
            <TabsTrigger value='zh'>{t('commercialAdmin.common.langZh')}</TabsTrigger>
            <TabsTrigger value='en'>{t('commercialAdmin.common.langEn')}</TabsTrigger>
          </TabsList>
          {(['zh', 'en'] as const).map((lang) => {
            const { title, body } = LANG_FIELDS[lang];
            const titleError = errors[title] ?? errors.title;
            return (
              <TabsContent key={lang} value={lang} className='space-y-4'>
                <FormField id={`ann-${title}`} label={t('commercialAdmin.announcements.titleField')} error={titleError}>
                  <Input id={`ann-${title}`} value={form[title]} aria-invalid={Boolean(titleError)} onChange={(e) => set(title, e.target.value)} />
                </FormField>
                <FormField
                  id={`ann-${body}`}
                  label={t('commercialAdmin.announcements.body')}
                  hint={t('commercialAdmin.common.charCount', { count: runes(form[body]), max: BODY_MAX })}
                  error={errors[body]}
                >
                  <Textarea
                    id={`ann-${body}`}
                    rows={6}
                    className='max-h-72 font-mono text-xs'
                    value={form[body]}
                    aria-invalid={Boolean(errors[body])}
                    onChange={(e) => set(body, e.target.value)}
                  />
                </FormField>
                <div className='space-y-1.5'>
                  <div className='text-muted-foreground text-xs'>{t('commercialAdmin.common.preview')}</div>
                  <div className='max-h-60 overflow-y-auto rounded-md border p-3'>
                    {form[title] && <p className='mb-2 font-semibold'>{form[title]}</p>}
                    <MarkdownPreview text={form[body] || t('commercialAdmin.common.previewEmpty')} />
                  </div>
                </div>
              </TabsContent>
            );
          })}
        </Tabs>
        <div className='grid gap-4 sm:grid-cols-3'>
          <FormField id='ann-level' label={t('commercialAdmin.announcements.level')}>
            <Select value={form.level} onValueChange={(v) => set('level', LEVELS.find((l) => l === v) ?? 'info')}>
              <SelectTrigger id='ann-level' className='w-full'>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {LEVELS.map((l) => (
                  <SelectItem key={l} value={l}>
                    {t(`commercialAdmin.status.${l}`)}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </FormField>
          <FormField id='ann-starts' label={t('commercialAdmin.announcements.startsAt')} hint={t('commercialAdmin.announcements.startsHint')}>
            <Input id='ann-starts' type='datetime-local' value={form.starts} aria-invalid={Boolean(errors.window)} onChange={(e) => set('starts', e.target.value)} />
          </FormField>
          <FormField id='ann-ends' label={t('commercialAdmin.announcements.endsAt')} hint={t('commercialAdmin.announcements.endsHint')} error={errors.window}>
            <Input id='ann-ends' type='datetime-local' value={form.ends} aria-invalid={Boolean(errors.window)} onChange={(e) => set('ends', e.target.value)} />
          </FormField>
        </div>
        <div className='grid gap-3 sm:grid-cols-2'>
          <div className='flex items-center justify-between rounded-md border p-3'>
            <Label htmlFor='ann-enabled'>{t('commercialAdmin.common.enabled')}</Label>
            <Switch id='ann-enabled' checked={form.enabled} onCheckedChange={(v) => set('enabled', v)} />
          </div>
          <div className='flex items-center justify-between rounded-md border p-3'>
            <Label htmlFor='ann-pinned'>{t('commercialAdmin.announcements.pinned')}</Label>
            <Switch id='ann-pinned' checked={form.pinned} onCheckedChange={(v) => set('pinned', v)} />
          </div>
        </div>
        <DialogFooter>
          <Button variant='outline' onClick={onClose}>
            {t('common.buttons.cancel')}
          </Button>
          <Button disabled={!valid || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? t('common.buttons.saving') : t('common.buttons.save')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
