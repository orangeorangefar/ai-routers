// 职责: 设置页的字段组件：文本、数字、密钥（*** 回显）、开关与下拉，统一处理标签、说明、服务器锁定和 400 出错高亮。
// 关联文件:
//   frontend/src/features/commercial/admin/settings-context.ts
//   frontend/src/features/commercial/admin/settings-tab.tsx
//   frontend/src/features/commercial/admin/settings-payment.tsx
//   frontend/src/locales/en/commercialAdmin.json
//   frontend/src/locales/zh-CN/commercialAdmin.json
// 遵循的 Rules:
//   .agents/rules/frontend-ui.md
// 注意事项:
//   标签和说明取 commercialAdmin.settings.fields.<后端字段名>.label / .hint，支付字段带 payment. 前缀。
//   密钥字段显示 *** 表示已保存：原样提交即保留，清空提交即删除。PEM 用多行框，单行密码框会吞掉换行导致 PEM 无法解析。
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { Badge } from '@/components/ui/badge';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { Switch } from '@/components/ui/switch';
import { Textarea } from '@/components/ui/textarea';
import { settingId, useSettingsState } from './settings-context';

function useField(k: string) {
  const { t } = useTranslation();
  const { form, set, error, locked } = useSettingsState();
  const invalid = error?.key === k;
  const isLocked = locked.has(k);
  return {
    id: settingId(k),
    value: form[k],
    set: (v: string | boolean) => set(k, v),
    invalid,
    locked: isLocked,
    label: t(`commercialAdmin.settings.fields.${k}.label`),
    note: invalid && error?.text ? error.text : isLocked ? t('commercialAdmin.settings.locked') : t(`commercialAdmin.settings.fields.${k}.hint`, { defaultValue: '' }),
  };
}

function Note({ text, invalid }: { text: string; invalid: boolean }) {
  if (!text) return null;
  return <p className={cn('text-xs break-words', invalid ? 'text-destructive' : 'text-muted-foreground')}>{text}</p>;
}

export function TextSetting({
  k,
  placeholder,
  multiline,
  numeric,
  className,
}: {
  k: string;
  placeholder?: string;
  multiline?: boolean;
  numeric?: boolean;
  className?: string;
}) {
  const f = useField(k);
  const value = typeof f.value === 'string' ? f.value : '';
  return (
    <div className={cn('min-w-0 space-y-1.5', className)}>
      <Label htmlFor={f.id}>{f.label}</Label>
      {multiline ? (
        <Textarea
          id={f.id}
          rows={3}
          className='max-h-48'
          value={value}
          placeholder={placeholder}
          disabled={f.locked}
          aria-invalid={f.invalid}
          onChange={(e) => f.set(e.target.value)}
        />
      ) : (
        <Input
          id={f.id}
          value={value}
          inputMode={numeric ? 'decimal' : undefined}
          placeholder={placeholder}
          disabled={f.locked}
          aria-invalid={f.invalid}
          onChange={(e) => f.set(e.target.value)}
        />
      )}
      <Note text={f.note} invalid={f.invalid} />
    </div>
  );
}

export function SecretSetting({ k, pem, className }: { k: string; pem?: boolean; className?: string }) {
  const { t } = useTranslation();
  const f = useField(k);
  const value = typeof f.value === 'string' ? f.value : '';
  return (
    <div className={cn('min-w-0 space-y-1.5', className)}>
      <div className='flex items-center gap-2'>
        <Label htmlFor={f.id}>{f.label}</Label>
        {value === '***' && <Badge variant='secondary'>{t('commercialAdmin.settings.secretSet')}</Badge>}
      </div>
      {pem ? (
        <Textarea
          id={f.id}
          rows={3}
          className='h-24 font-mono text-xs field-sizing-fixed'
          spellCheck={false}
          autoComplete='off'
          value={value}
          placeholder={t('commercialAdmin.settings.pemPlaceholder')}
          disabled={f.locked}
          aria-invalid={f.invalid}
          onChange={(e) => f.set(e.target.value)}
        />
      ) : (
        <Input
          id={f.id}
          type='password'
          autoComplete='new-password'
          value={value}
          placeholder={t('commercialAdmin.settings.secretPlaceholder')}
          disabled={f.locked}
          aria-invalid={f.invalid}
          onChange={(e) => f.set(e.target.value)}
        />
      )}
      <Note text={f.note || t('commercialAdmin.settings.secretHint')} invalid={f.invalid} />
    </div>
  );
}

export function SwitchSetting({ k, className }: { k: string; className?: string }) {
  const f = useField(k);
  return (
    <div className={cn('flex items-start justify-between gap-3 rounded-md border p-3', f.invalid && 'border-destructive', className)}>
      <div className='min-w-0 space-y-1'>
        <Label htmlFor={f.id}>{f.label}</Label>
        <Note text={f.note} invalid={f.invalid} />
      </div>
      <Switch id={f.id} checked={f.value === true} disabled={f.locked} aria-invalid={f.invalid} onCheckedChange={(v) => f.set(v)} />
    </div>
  );
}

/** A select whose blank value means the server default, shown as `fallback`. */
export function SelectSetting({ k, options, fallback, className }: { k: string; options: string[]; fallback: string; className?: string }) {
  const { t } = useTranslation();
  const f = useField(k);
  const value = typeof f.value === 'string' && f.value ? f.value : fallback;
  return (
    <div className={cn('min-w-0 space-y-1.5', className)}>
      <Label htmlFor={f.id}>{f.label}</Label>
      <Select value={value} disabled={f.locked} onValueChange={(v) => f.set(v)}>
        <SelectTrigger id={f.id} className='w-full' aria-invalid={f.invalid}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {options.map((o) => (
            <SelectItem key={o} value={o}>
              {t(`commercialAdmin.settings.options.${o}`)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <Note text={f.note} invalid={f.invalid} />
    </div>
  );
}
