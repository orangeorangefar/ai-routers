// 职责: 按次计费价格 (commercial_model_call_prices) 的增删改与启停，并标出模型目录里还没有启用价格的按次计费模型。
// 关联文件:
//   frontend/src/features/commercial/admin/admin-api.ts
//   frontend/src/features/commercial/api.ts
//   internal/commercial/handlers_billing.go
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 注意事项:
//   价格是零售价，不再乘售价倍率；按次接口没有启用的价格时网关返回 403 model_not_priced，allow_unpriced_models 也不放行。
import { useState } from 'react';
import { useMutation, useQuery } from '@tanstack/react-query';
import { Pencil, Plus, Trash2 } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { toast } from 'sonner';
import { ConfirmDialog } from '@/components/confirm-dialog';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Switch } from '@/components/ui/switch';
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { commercialPublicApi, formatUSD } from '../api';
import { adminApi, type CallPrice } from './admin-api';
import { formatTime, useAdminErrors, useRefreshAdmin } from './hooks';
import { FormField, QueryRows } from './shared';
import { microToUsdInput, usdToMicro } from './utils';

// Model types the gateway bills per call; their endpoints need an enabled call price.
const PER_CALL_TYPES = ['image_generation', 'video_generation'];
const MAX_PRICE_MICRO = 1_000_000_000;

export function CallPricesTab() {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const refresh = useRefreshAdmin();
  const [editing, setEditing] = useState<CallPrice | { model: string } | null>(null);
  const [toDelete, setToDelete] = useState<CallPrice | null>(null);

  const prices = useQuery({ queryKey: ['commercial-admin', 'call-prices'], queryFn: () => adminApi.listCallPrices() });
  const catalog = useQuery({ queryKey: ['commercial', 'public-pricing'], queryFn: () => commercialPublicApi.getPricing() });
  const items = prices.data?.items ?? [];
  const priced = new Set(items.filter((p) => p.enabled).map((p) => p.model));
  const missing = prices.data
    ? (catalog.data?.models ?? []).filter((m) => PER_CALL_TYPES.includes(m.type) && !priced.has(m.model_id)).map((m) => m.model_id)
    : [];

  const toggle = useMutation({
    mutationFn: (p: CallPrice) =>
      adminApi.updateCallPrice(p.id, { model: p.model, price_micro: p.price_micro, enabled: !p.enabled, description: p.description ?? '' }),
    onSuccess: () => refresh(),
    onError: (e) => toastError(e, t('commercialAdmin.callPrices.title')),
  });
  const remove = useMutation({
    mutationFn: (id: number) => adminApi.deleteCallPrice(id),
    onSuccess: () => {
      setToDelete(null);
      toast.success(t('commercialAdmin.callPrices.deleted'));
      refresh();
    },
    onError: (e) => {
      setToDelete(null);
      toastError(e, t('common.buttons.delete'));
    },
  });

  return (
    <div className='space-y-4'>
      {missing.length > 0 && (
        <Alert variant='destructive'>
          <AlertTitle>{t('commercialAdmin.callPrices.missingTitle', { count: missing.length })}</AlertTitle>
          <AlertDescription>
            <p>{t('commercialAdmin.callPrices.missingDesc')}</p>
            <div className='mt-2 flex flex-wrap gap-1.5'>
              {missing.map((m) => (
                <Button key={m} size='sm' variant='outline' className='h-7 font-mono text-xs' onClick={() => setEditing({ model: m })}>
                  <Plus className='size-3' />
                  {m}
                </Button>
              ))}
            </div>
          </AlertDescription>
        </Alert>
      )}
      <Card>
        <CardHeader className='flex flex-wrap items-start justify-between gap-3'>
          <div className='min-w-0 space-y-1.5'>
            <CardTitle>{t('commercialAdmin.callPrices.title')}</CardTitle>
            <CardDescription>{t('commercialAdmin.callPrices.desc')}</CardDescription>
          </div>
          <Button size='sm' className='gap-1.5' onClick={() => setEditing({ model: '' })}>
            <Plus className='size-4' />
            {t('commercialAdmin.callPrices.add')}
          </Button>
        </CardHeader>
        <CardContent>
          <div className='overflow-x-auto rounded-md border'>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t('commercialAdmin.callPrices.model')}</TableHead>
                  <TableHead>{t('commercialAdmin.callPrices.price')}</TableHead>
                  <TableHead>{t('commercialAdmin.callPrices.description')}</TableHead>
                  <TableHead>{t('commercialAdmin.common.enabled')}</TableHead>
                  <TableHead>{t('commercialAdmin.common.updatedAt')}</TableHead>
                  <TableHead>{t('commercialAdmin.common.actions')}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                <QueryRows query={prices} colSpan={6} count={items.length} empty={t('commercialAdmin.callPrices.empty')}>
                  {items.map((p) => (
                    <TableRow key={p.id}>
                      <TableCell className='font-mono text-xs font-semibold'>{p.model}</TableCell>
                      <TableCell className='font-mono text-xs'>{formatUSD(p.price_micro, 4)}</TableCell>
                      <TableCell className='text-muted-foreground max-w-60 truncate text-xs' title={p.description}>
                        {p.description || '-'}
                      </TableCell>
                      <TableCell>
                        <Switch
                          checked={p.enabled}
                          disabled={toggle.isPending}
                          aria-label={t('commercialAdmin.callPrices.toggle', { model: p.model })}
                          onCheckedChange={() => toggle.mutate(p)}
                        />
                      </TableCell>
                      <TableCell className='text-muted-foreground font-mono text-xs'>{formatTime(p.updated_at)}</TableCell>
                      <TableCell>
                        <div className='flex'>
                          <Button size='icon' variant='ghost' className='size-8' aria-label={t('common.buttons.edit')} title={t('common.buttons.edit')} onClick={() => setEditing(p)}>
                            <Pencil className='size-3.5' />
                          </Button>
                          <Button
                            size='icon'
                            variant='ghost'
                            className='size-8'
                            aria-label={t('common.buttons.delete')}
                            title={t('common.buttons.delete')}
                            onClick={() => setToDelete(p)}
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
        </CardContent>
      </Card>

      {editing && <CallPriceDialog price={editing} suggestions={missing} onClose={() => setEditing(null)} />}
      <ConfirmDialog
        open={toDelete !== null}
        onOpenChange={(v) => !v && setToDelete(null)}
        title={t('commercialAdmin.callPrices.deleteTitle')}
        desc={t('commercialAdmin.callPrices.deleteDesc', { model: toDelete?.model ?? '' })}
        cancelBtnText={t('common.buttons.cancel')}
        confirmText={t('common.buttons.delete')}
        destructive
        isLoading={remove.isPending}
        handleConfirm={() => toDelete && remove.mutate(toDelete.id)}
      />
    </div>
  );
}

function CallPriceDialog({ price, suggestions, onClose }: { price: CallPrice | { model: string }; suggestions: string[]; onClose: () => void }) {
  const { t } = useTranslation();
  const { toastError } = useAdminErrors();
  const refresh = useRefreshAdmin();
  const existing = 'id' in price ? price : null;
  const [model, setModel] = useState(price.model);
  const [usd, setUsd] = useState(existing ? microToUsdInput(existing.price_micro) : '');
  const [description, setDescription] = useState(existing?.description ?? '');
  const [enabled, setEnabled] = useState(existing?.enabled ?? true);

  const micro = usdToMicro(usd);
  const modelBytes = new TextEncoder().encode(model.trim()).length;
  const descBytes = new TextEncoder().encode(description.trim()).length;
  const modelValid = modelBytes >= 1 && modelBytes <= 128;
  const descValid = descBytes <= 512;
  const priceValid = micro !== null && micro >= 0 && micro <= MAX_PRICE_MICRO;

  const save = useMutation({
    mutationFn: () => {
      const input = { model: model.trim(), price_micro: micro ?? 0, description: description.trim(), enabled };
      return existing ? adminApi.updateCallPrice(existing.id, input) : adminApi.createCallPrice(input);
    },
    onSuccess: () => {
      toast.success(t('commercialAdmin.callPrices.saved'));
      refresh();
      onClose();
    },
    onError: (e) => toastError(e, t('common.buttons.save')),
  });

  return (
    <Dialog open onOpenChange={(v) => !v && !save.isPending && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{existing ? t('commercialAdmin.callPrices.edit') : t('commercialAdmin.callPrices.add')}</DialogTitle>
        </DialogHeader>
        <div className='space-y-4'>
          <FormField id='call-price-model' label={t('commercialAdmin.callPrices.model')} error={model && !modelValid ? t('commercialAdmin.common.tooLong', { max: 128 }) : undefined}>
            <Input id='call-price-model' list='call-price-models' value={model} aria-invalid={Boolean(model) && !modelValid} onChange={(e) => setModel(e.target.value)} />
            <datalist id='call-price-models'>
              {suggestions.map((m) => (
                <option key={m} value={m} />
              ))}
            </datalist>
          </FormField>
          <FormField
            id='call-price-usd'
            label={t('commercialAdmin.callPrices.price')}
            hint={t('commercialAdmin.callPrices.priceHint')}
            error={usd && !priceValid ? t('commercialAdmin.callPrices.priceInvalid') : undefined}
          >
            <Input id='call-price-usd' inputMode='decimal' value={usd} aria-invalid={Boolean(usd) && !priceValid} onChange={(e) => setUsd(e.target.value)} />
          </FormField>
          <FormField
            id='call-price-desc'
            label={t('commercialAdmin.callPrices.description')}
            error={!descValid ? t('commercialAdmin.common.tooLong', { max: 512 }) : undefined}
          >
            <Input
              id='call-price-desc'
              value={description}
              placeholder={t('commercialAdmin.callPrices.descriptionPlaceholder')}
              aria-invalid={!descValid}
              onChange={(e) => setDescription(e.target.value)}
            />
          </FormField>
          <div className='flex items-center justify-between rounded-md border p-3'>
            <Label htmlFor='call-price-enabled'>{t('commercialAdmin.common.enabled')}</Label>
            <Switch id='call-price-enabled' checked={enabled} onCheckedChange={setEnabled} />
          </div>
        </div>
        <DialogFooter>
          <Button variant='outline' onClick={onClose}>
            {t('common.buttons.cancel')}
          </Button>
          <Button disabled={!modelValid || !descValid || !usd || !priceValid || save.isPending} onClick={() => save.mutate()}>
            {save.isPending ? t('common.buttons.saving') : t('common.buttons.save')}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
