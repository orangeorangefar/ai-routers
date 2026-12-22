import * as React from 'react';
import { Calendar } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import { normalizeDateTimeRangeValue, type DateTimeRangeValue } from '@/utils/date-range';
import { Button } from '@/components/ui/button';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { DateTimeRangePicker } from './date-time-range-picker';
import { formatRange } from './utils';

export type { DateTimeRangeValue, TimeValue } from '@/utils/date-range';
export { DateTimeRangePicker } from './date-time-range-picker';

interface DateRangePickerProps {
  value?: DateTimeRangeValue;
  onChange?: (range: DateTimeRangeValue | undefined) => void;
  onCancel?: () => void;
  onConfirm?: (range: DateTimeRangeValue) => void;
  className?: string;
  /** Custom label for the trigger button; defaults to the picked dates. */
  formatLabel?: (range: DateTimeRangeValue | undefined) => string;
  /** Rendered in the popover header, right of the selected range. */
  headerExtra?: React.ReactNode;
  /** Called when the popover opens or closes, so callers can discard draft state. */
  onOpenChange?: (open: boolean) => void;
}

export function DateRangePicker(props: DateRangePickerProps) {
  const { value, onChange, onCancel, onConfirm, className, formatLabel, headerExtra, onOpenChange } = props;
  const { t } = useTranslation();
  const isControlled = Object.prototype.hasOwnProperty.call(props, 'value');
  const [open, setOpen] = React.useState(false);
  const normalizedValue = React.useMemo(() => (value ? normalizeDateTimeRangeValue(value) : undefined), [value]);
  const [internalValue, setInternalValue] = React.useState<DateTimeRangeValue | undefined>(normalizedValue);
  const [pendingValue, setPendingValue] = React.useState<DateTimeRangeValue | undefined>(normalizedValue);

  // Follow the controlled value: re-sync whenever the value or the controlled mode changes.
  const [syncedFrom, setSyncedFrom] = React.useState({ isControlled, normalizedValue });
  if (syncedFrom.isControlled !== isControlled || syncedFrom.normalizedValue !== normalizedValue) {
    setSyncedFrom({ isControlled, normalizedValue });
    if (isControlled) setInternalValue(normalizedValue);
  }

  // While open, the draft restarts from the committed value on opening and whenever that value changes.
  const [pendingSyncedFrom, setPendingSyncedFrom] = React.useState({ open, isControlled, normalizedValue, internalValue });
  if (
    pendingSyncedFrom.open !== open ||
    pendingSyncedFrom.isControlled !== isControlled ||
    pendingSyncedFrom.normalizedValue !== normalizedValue ||
    pendingSyncedFrom.internalValue !== internalValue
  ) {
    setPendingSyncedFrom({ open, isControlled, normalizedValue, internalValue });
    if (open) setPendingValue(isControlled ? normalizedValue : internalValue);
  }

  const handlePendingChange = React.useCallback((next: DateTimeRangeValue | undefined) => {
    const nextValue = next ? normalizeDateTimeRangeValue(next) : undefined;
    setPendingValue(nextValue);
  }, []);

  const close = React.useCallback(() => {
    setOpen(false);
    onOpenChange?.(false);
  }, [onOpenChange]);

  const handleConfirm = React.useCallback(
    (next: DateTimeRangeValue) => {
      const nextValue = normalizeDateTimeRangeValue(next);
      const hasRange = !!nextValue.from || !!nextValue.to;
      if (!hasRange) {
        if (!isControlled) setInternalValue(undefined);
        onChange?.(undefined);
        close();
        return;
      }
      if (!isControlled) setInternalValue(nextValue);
      onChange?.(nextValue);
      onConfirm?.(nextValue);
      close();
    },
    [isControlled, onChange, onConfirm, close]
  );

  const handleCancel = React.useCallback(() => {
    const currentValue = isControlled ? normalizedValue : internalValue;
    setPendingValue(currentValue);
    close();
    onCancel?.();
  }, [isControlled, normalizedValue, internalValue, onCancel, close]);

  const currentValue = isControlled ? normalizedValue : internalValue;
  const label = formatLabel
    ? formatLabel(currentValue)
    : formatRange(currentValue?.from, currentValue?.to, t('common.filters.dateRange'));

  return (
    <div className={cn('grid gap-2', className)}>
      <Popover
        open={open}
        onOpenChange={(next) => {
          setOpen(next);
          onOpenChange?.(next);
        }}
      >
        <PopoverTrigger asChild>
          <Button
            id='date'
            variant='outline'
            size='sm'
            className={cn('h-8 min-w-0 border-solid', !currentValue?.from && !currentValue?.to && 'text-muted-foreground')}
          >
            <Calendar className='h-4 w-4 shrink-0' />
            <span className='block min-w-0 truncate'>{label}</span>
          </Button>
        </PopoverTrigger>
        <PopoverContent className='w-auto border-none bg-transparent p-0 shadow-none' align='start'>
          <DateTimeRangePicker
            value={pendingValue}
            onChange={handlePendingChange}
            onCancel={handleCancel}
            onConfirm={handleConfirm}
            headerExtra={headerExtra}
          />
        </PopoverContent>
      </Popover>
    </div>
  );
}
