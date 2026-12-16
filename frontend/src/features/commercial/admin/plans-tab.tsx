// 职责: 套餐管理：列表、新建与编辑（价格、周期天数、日/周期额度、可用模型、排序、启用）、启停与删除；提示预置套餐默认停用。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   frontend/src/features/commercial/admin/utils.ts
//   internal/commercial/handlers_plans.go
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   period_days / period_quota_micro 与 duration_days / monthly_quota_micro 是同一个值的两个名字，提交时两边写相同的数（见 planPayload）。
import { useState } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { Pencil, Plus, Trash2 } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { ConfirmDialog } from '@/components/confirm-dialog';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Switch } from '@/components/ui/switch';
import { Textarea } from '@/components/ui/textarea';
import { formatUSD } from '../api';
import { adminApi, type AdminPlan } from './admin-api';
import { useAdminErrors, useRefreshAdmin } from './hooks';
import { FormField, QueryBlock } from './shared';
import { SEED_PLAN_SLUGS, microToUsdInput, planPayload, type PlanForm } from './utils';

export function PlansTab() {
  const { t, i18n } = useTranslation();
  const { toastError } = useAdminErrors();
  const refresh = useRefreshAdmin();
  const [editing, setEditing] = useState<AdminPlan | 'new' | null>(null);
  const [toDelete, setToDelete] = useState<AdminPlan | null>(null);

  const plans = useQuery({ queryKey: ['commercial-admin', 'plans'], queryFn: () => adminApi.listPlans() });
  const items = plans.data?.items ?? [];

  const toggle = useMutation({
    mutationFn: (p: AdminPlan) => adminApi.updatePlan(p.id, { ...p, enabled: !p.enabled }),
    onSuccess: (p) => {
      toast.success(p.enabled ? t('commercialAdmin.plans.enabledToast') : t('commercialAdmin.plans.disabledToast'));
      refresh();
    },
    onError: (e) => toastError(e, t('commercialAdmin.plans.toggle')),
  });
  const remove = useMutation({
    mutationFn: (id: number) => adminApi.deletePlan(id),
    onSuccess: () => {
      setToDelete(null);
      toast.success(t('commercialAdmin.plans.deleted'));
      refresh();
    },
    onError: (e) => {
      setToDelete(null);
      toastError(e, t('common.buttons.delete'));
    },
  });

  const zh = i18n.language.startsWith('zh');

  return (
    <div className='space-y-4'>
      <div className='flex flex-wrap items-center justify-between gap-3'>
        <p className='text-muted-foreground text-sm'>{t('commercialAdmin.plans.desc')}</p>
        <Button size='sm' className='gap-1.5' onClick={() => setEditing('new')}>
          <Plus className='size-4' />
          {t('commercialAdmin.plans.create')}
        </Button>
      </div>
      {items.some((p) => SEED_PLAN_SLUGS.includes(p.slug)) && (
        <Alert>
          <AlertDescription>{t('commercialAdmin.plans.seedHint')}</AlertDescription>
        </Alert>
      )}
      <QueryBlock query={plans} count={items.length} empty={t('commercialAdmin.plans.empty')}>
        <div className='grid gap-4 md:grid-cols-2 xl:grid-cols-3'>
          {items.map((p) => (
            <Card key={p.id}>
              <CardHeader className='flex items-start justify-between gap-2'>
                <div className='min-w-0 space-y-1'>
                  <CardTitle className='text-base break-words'>{(zh ? p.name_zh || p.name_en : p.name_en || p.name_zh) || p.slug}</CardTitle>
                  <CardDescription className='flex flex-wrap items-center gap-1.5 font-mono text-xs'>
                    {p.slug}
                    {SEED_PLAN_SLUGS.includes(p.slug) && <Badge variant='outline'>{t('commercialAdmin.plans.seed')}</Badge>}
                  </CardDescription>
                </div>
                <div className='flex shrink-0'>
                  <Button size='icon' variant='ghost' className='size-8' aria-label={t('common.buttons.edit')} title={t('common.buttons.edit')} onClick={() => setEditing(p)}>
                    <Pencil className='size-4' />
                  </Button>
                  <Button
                    size='icon'
                    variant='ghost'
                    className='size-8'
                    aria-label={t('common.buttons.delete')}
                    title={t('common.buttons.delete')}
                    onClick={() => setToDelete(p)}
                  >
                    <Trash2 className='text-destructive size-4' />
                  </Button>
                </div>
              </CardHeader>
              <CardContent className='space-y-2 text-xs'>
                <div>
                  {t('commercialAdmin.plans.price')}: <strong className='font-mono tabular-nums'>{formatUSD(p.price_micro, 2)}</strong> /{' '}
                  {t('commercialAdmin.plans.days', { count: p.period_days || p.duration_days })}
                </div>
                <div className='font-mono tabular-nums'>
                  {t('commercialAdmin.plans.dailyQuota')}: {p.daily_quota_micro ? formatUSD(p.daily_quota_micro, 2) : t('commercialAdmin.user.unlimited')} · {t('commercialAdmin.plans.periodQuota')}:{' '}
                  {formatUSD(p.period_quota_micro || p.monthly_quota_micro, 2)}
                </div>
                <div className='text-muted-foreground font-mono text-[11px] break-words'>
                  {t('commercialAdmin.plans.models')}: {p.allowed_models?.length ? p.allowed_models.join(', ') : t('commercialAdmin.plans.allModels')}
                </div>
                <div className='flex items-center justify-between border-t pt-2.5'>
                  <Label htmlFor={`plan-enabled-${p.id}`} className='text-xs'>
                    {p.enabled ? t('commercialAdmin.common.enabled') : t('commercialAdmin.common.disabled')}
                  </Label>
                  <Switch id={`plan-enabled-${p.id}`} checked={p.enabled} disabled={toggle.isPending} onCheckedChange={() => toggle.mutate(p)} />
                </div>
              </CardContent>
            </Card>
          ))}
        </div>
      </QueryBlock>

      {editing && <PlanDialog plan={editing === 'new' ? null : editing} onClose={() => setEditing(null)} />}
      <ConfirmDialog
        open={toDelete !== null}
        onOpenChange={(v) => !v && setToDelete(null)}
        title={t('commercialAdmin.plans.deleteTitle')}
        desc={t('commercialAdmin.plans.deleteDesc', { slug: toDelete?.slug ?? '' })}
        cancelBtnText={t('common.buttons.cancel')}
        confirmText={t('common.buttons.delete')}
        destructive
        isLoading={remove.isPending}
        handleConfirm={() => toDelete && remove.mutate(toDelete.id)}
      />
    </div>
  );
}

function toForm(p: AdminPlan | null): PlanForm {
  return {
    slug: p?.slug ?? '',
    name_zh: p?.name_zh ?? '',
    name_en: p?.name_en ?? '',
    desc_zh: p?.desc_zh ?? '',
    desc_en: p?.desc_en ?? '',
    price_usd: p ? microToUsdInput(p.price_micro) : '',
    period_days: String(p ? p.period_days || p.duration_days : 30),
    daily_quota_usd: p ? microToUsdInput(p.daily_quota_micro) : '',
    period_quota_usd: p ? microToUsdInput(p.period_quota_micro || p.monthly_quota_micro) : '',
    allowed_models: p?.allowed_models?.join(', ') ?? '',
    sort_order: String(p?.sort_order ?? 0),
    enabled: p?.enabled ?? true,
  };
}

function PlanDialog({ plan, onClose }: { plan: AdminPlan | null; onClose: () => void }) {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const refresh = useRefreshAdmin();
  const [form, setForm] = useState(() => toForm(plan));
  const [invalid, setInvalid] = useState<keyof PlanForm | null>(null);

  const save = useMutation({
    mutationFn: () => {
      const out = planPayload(form);
      if ('invalid' in out) throw Object.assign(new Error('invalid'), { field: out.invalid });
      return plan ? adminApi.updatePlan(plan.id, out.payload) : adminApi.createPlan(out.payload);
    },
    onSuccess: () => {
      toast.success(plan ? t('commercialAdmin.plans.updated') : t('commercialAdmin.plans.created'));
      refresh();
      onClose();
    },
    onError: (e) => {
      const field = (e as { field?: keyof PlanForm }).field;
      if (field) setInvalid(field);
      else toastError(e, t('common.buttons.save'));
    },
  });

  const set = <K extends keyof PlanForm>(key: K, value: PlanForm[K]) => {
    setForm((f) => ({ ...f, [key]: value }));
    if (invalid === key) setInvalid(null);
  };

  const text = (key: Exclude<keyof PlanForm, 'enabled'>, opts: { multiline?: boolean; decimal?: boolean; hint?: string; className?: string } = {}) => {
    const id = `plan-${key}`;
    const props = {
      id,
      value: form[key],
      'aria-invalid': invalid === key,
      onChange: (e: { target: { value: string } }) => set(key, e.target.value),
    };
    return (
      <FormField
        id={id}
        label={t(`commercialAdmin.plans.fields.${key}`)}
        hint={opts.hint}
        error={invalid === key ? t(`commercialAdmin.plans.invalid.${key}`) : undefined}
        className={opts.className}
      >
        {opts.multiline ? <Textarea rows={2} {...props} /> : <Input inputMode={opts.decimal ? 'decimal' : undefined} {...props} />}
      </FormField>
    );
  };

  return (
    <Dialog open onOpenChange={(v) => !v && !save.isPending && onClose()}>
      <DialogContent className='sm:max-w-2xl'>
        <DialogHeader>
          <DialogTitle>{plan ? t('commercialAdmin.plans.editTitle', { slug: plan.slug }) : t('commercialAdmin.plans.create')}</DialogTitle>
        </DialogHeader>
        <div className='grid gap-4 sm:grid-cols-2'>
          {text('slug', { hint: t('commercialAdmin.plans.slugHint') })}
          {text('sort_order', { decimal: true, hint: t('commercialAdmin.plans.sortHint') })}
          {text('name_zh')}
          {text('name_en')}
          {text('desc_zh', { multiline: true })}
          {text('desc_en', { multiline: true })}
          {text('price_usd', { decimal: true })}
          {text('period_days', { decimal: true, hint: t('commercialAdmin.plans.periodDaysHint') })}
          {text('daily_quota_usd', { decimal: true, hint: t('commercialAdmin.plans.dailyQuotaHint') })}
          {text('period_quota_usd', { decimal: true, hint: t('commercialAdmin.plans.periodQuotaHint') })}
          {text('allowed_models', { multiline: true, hint: t('commercialAdmin.plans.modelsHint'), className: 'sm:col-span-2' })}
          <div className='flex items-center justify-between rounded-md border p-3 sm:col-span-2'>
            <Label htmlFor='plan-enabled'>{t('commercialAdmin.plans.fields.enabled')}</Label>
            <Switch id='plan-enabled' checked={form.enabled} onCheckedChange={(v) => set('enabled', v)} />
          </div>
        </div>
        <DialogFooter>
          <Button variant='outline' onClick={onClose}>
            {t('common.buttons.cancel')}
          </Button>
          <Button disabled={save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? t('common.buttons.saving') : t('common.buttons.save')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
