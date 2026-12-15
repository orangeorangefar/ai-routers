// 职责: 法律文档编辑：按 slug 与语言编辑服务条款、隐私政策、退款政策、可接受使用政策，Markdown 预览，保存前说明新版本的影响。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   frontend/src/features/commercial/admin/shared.tsx
//   internal/commercial/handlers_accounts.go
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   内容有变化的保存会让版本号 +1，内容不变则返回原版本。注册时只记录服务条款与隐私政策的同意：
//   新版本会让停在旧版本上的注册提交失败 (legal_outdated)，已注册用户不会被要求重新同意，旧版本保留。
//   正文只在编辑器里：有未保存的修改时，换文档或语言、切后台标签页和离开页面前都要先确认。
import { useState } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { ConfirmDialog } from '@/components/confirm-dialog';
import { LeaveGuard } from '@/components/leave-guard';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Textarea } from '@/components/ui/textarea';
import { adminApi, LEGAL_LOCALES, LEGAL_SLUGS, type LegalDoc } from './admin-api';
import { formatTime, useAdminErrors, useRefreshAdmin } from './hooks';
import { FormField, MarkdownPreview, QueryBlock } from './shared';

const TITLE_MAX = 200;
const BODY_MAX_BYTES = 1 << 20;
const CONSENTED = ['terms', 'privacy'];

export function LegalTab() {
  const { t } = useTranslation();
  const [slug, setSlug] = useState<string>(LEGAL_SLUGS[0]);
  const [locale, setLocale] = useState<string>('zh');
  const [dirty, setDirty] = useState(false);
  // A document or language picked while the editor has unsaved changes, until the Owner confirms.
  const [pending, setPending] = useState<{ slug: string; locale: string } | null>(null);
  const docs = useQuery({ queryKey: ['commercial-admin', 'legal-docs'], queryFn: () => adminApi.listLegalDocs() });
  const doc = docs.data?.items.find((d) => d.slug === slug && d.locale === locale) ?? null;

  const open = (next: { slug: string; locale: string }) => {
    if (dirty) {
      setPending(next);
      return;
    }
    setSlug(next.slug);
    setLocale(next.locale);
  };

  return (
    <Card>
      <CardHeader className='flex flex-wrap items-start justify-between gap-3'>
        <div className='min-w-0 space-y-1.5'>
          <CardTitle>{t('commercialAdmin.tabs.legal')}</CardTitle>
          <CardDescription>{t('commercialAdmin.legal.desc')}</CardDescription>
        </div>
        <div className='flex flex-wrap gap-2'>
          <Select value={slug} onValueChange={(v) => open({ slug: v, locale })}>
            <SelectTrigger size='sm' className='w-44' aria-label={t('commercialAdmin.legal.document')}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {LEGAL_SLUGS.map((s) => (
                <SelectItem key={s} value={s}>
                  {t(`commercialAdmin.legal.slugs.${s}`)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <Select value={locale} onValueChange={(v) => open({ slug, locale: v })}>
            <SelectTrigger size='sm' className='w-32' aria-label={t('commercialAdmin.legal.language')}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {LEGAL_LOCALES.map((l) => (
                <SelectItem key={l} value={l}>
                  {t(l === 'zh' ? 'commercialAdmin.common.langZh' : 'commercialAdmin.common.langEn')}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
      </CardHeader>
      <CardContent>
        <QueryBlock query={docs} count={docs.data ? 1 : 0} empty={t('commercialAdmin.common.noData')}>
          <LegalEditor key={`${slug}/${locale}/${doc?.version ?? 0}`} slug={slug} locale={locale} doc={doc} onDirtyChange={setDirty} />
        </QueryBlock>
        <ConfirmDialog
          open={pending !== null}
          onOpenChange={(v) => !v && setPending(null)}
          title={t('commercialAdmin.common.discardTitle')}
          desc={t('commercialAdmin.common.discardDesc')}
          cancelBtnText={t('common.buttons.cancel')}
          confirmText={t('commercialAdmin.common.discard')}
          destructive
          handleConfirm={() => {
            if (pending) {
              setSlug(pending.slug);
              setLocale(pending.locale);
            }
            setDirty(false);
            setPending(null);
          }}
        />
        <LeaveGuard when={dirty} title={t('commercialAdmin.common.discardTitle')} desc={t('commercialAdmin.common.discardDesc')} />
      </CardContent>
    </Card>
  );
}

interface LegalEditorProps {
  slug: string;
  locale: string;
  doc: LegalDoc | null;
  onDirtyChange: (dirty: boolean) => void;
}

function LegalEditor({ slug, locale, doc, onDirtyChange }: LegalEditorProps) {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const refresh = useRefreshAdmin();
  const [title, setTitle] = useState(doc?.title ?? '');
  const [body, setBody] = useState(doc?.body_markdown ?? '');
  const [confirming, setConfirming] = useState(false);

  const titleLength = [...title.trim()].length;
  const bodyBytes = new TextEncoder().encode(body).length;
  const titleError = titleLength > TITLE_MAX ? t('commercialAdmin.common.tooLong', { max: TITLE_MAX }) : undefined;
  const bodyError = bodyBytes > BODY_MAX_BYTES ? t('commercialAdmin.legal.bodyTooLarge') : undefined;
  const changed = title !== (doc?.title ?? '') || body !== (doc?.body_markdown ?? '');
  const edit = (next: { title?: string; body?: string }) => {
    const nextTitle = next.title ?? title;
    const nextBody = next.body ?? body;
    setTitle(nextTitle);
    setBody(nextBody);
    onDirtyChange(nextTitle !== (doc?.title ?? '') || nextBody !== (doc?.body_markdown ?? ''));
  };
  const valid = titleLength > 0 && body.trim() !== '' && !titleError && !bodyError;

  const save = useMutation({
    mutationFn: () => adminApi.saveLegalDoc(slug, locale, title.trim(), body),
    onSuccess: (saved) => {
      setConfirming(false);
      onDirtyChange(false);
      if (doc && saved.version === doc.version) toast.info(t('commercialAdmin.legal.unchanged'));
      else toast.success(t('commercialAdmin.legal.saved', { version: saved.version }));
      refresh();
    },
    onError: (e) => {
      setConfirming(false);
      toastError(e, t('common.buttons.save'));
    },
  });

  return (
    <div className='space-y-4'>
      <p className='text-muted-foreground text-xs'>
        {doc
          ? t('commercialAdmin.legal.current', { version: doc.version, time: formatTime(doc.updated_at) })
          : t('commercialAdmin.legal.none')}
      </p>
      <FormField id='legal-title' label={t('commercialAdmin.legal.titleField')} error={titleError}>
        <Input id='legal-title' value={title} aria-invalid={Boolean(titleError)} onChange={(e) => edit({ title: e.target.value })} />
      </FormField>
      <div className='grid gap-4 lg:grid-cols-2'>
        <FormField
          id='legal-body'
          label={t('commercialAdmin.legal.body')}
          hint={t('commercialAdmin.legal.bodyHint', { kb: Math.ceil(bodyBytes / 1024) })}
          error={bodyError}
        >
          <Textarea
            id='legal-body'
            rows={18}
            className='h-[28rem] font-mono text-xs field-sizing-fixed'
            value={body}
            aria-invalid={Boolean(bodyError)}
            onChange={(e) => edit({ body: e.target.value })}
          />
        </FormField>
        <div className='min-w-0 space-y-1.5'>
          <div className='text-sm font-medium'>{t('commercialAdmin.common.preview')}</div>
          <div className='h-[28rem] overflow-y-auto rounded-md border p-4'>
            {title && <h2 className='mb-3 text-lg font-semibold'>{title}</h2>}
            <MarkdownPreview text={body || t('commercialAdmin.common.previewEmpty')} />
          </div>
        </div>
      </div>
      <div className='flex flex-wrap items-center gap-3'>
        <Button disabled={!valid || !changed || save.isPending} onClick={() => setConfirming(true)}>
          {save.isPending ? t('common.buttons.saving') : t('common.buttons.save')}
        </Button>
        {changed && <span className='text-muted-foreground text-xs'>{t('commercialAdmin.common.unsaved')}</span>}
      </div>
      <ConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        title={t('commercialAdmin.legal.confirmTitle', { version: (doc?.version ?? 0) + 1 })}
        desc={t(CONSENTED.includes(slug) ? 'commercialAdmin.legal.confirmConsented' : 'commercialAdmin.legal.confirmOther')}
        cancelBtnText={t('common.buttons.cancel')}
        confirmText={t('common.buttons.save')}
        isLoading={save.isPending}
        handleConfirm={() => save.mutate()}
      />
    </div>
  );
}
