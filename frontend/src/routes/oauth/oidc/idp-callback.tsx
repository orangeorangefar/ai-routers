import { useEffect, useRef, useState } from 'react';
import { createFileRoute, useNavigate } from '@tanstack/react-router';
import { useTranslation } from 'react-i18next';
import { Loader2 } from 'lucide-react';
import { toast } from 'sonner';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { useOIDCExchange } from '@/features/auth/data/auth';
import { apiErrorInfo, errorMessage } from '@/features/commercial/errors';
import { consumeOIDCRedirect } from '@/lib/auth-redirect';

export const Route = createFileRoute('/oauth/oidc/idp-callback')({
  component: OIDCCallback,
  validateSearch: (search: Record<string, unknown>) => {
    return {
      code: (search.code as string) || '',
      error: search.error as string | undefined,
      error_description: search.error_description as string | undefined,
    };
  },
});

const TOTP_PATTERN = /^\d{6}$/;
const RECOVERY_PATTERN = /^[a-z2-7]{16}$/;
const normalizeCode = (value: string) => value.replace(/[\s-]/g, '').toLowerCase();

function OIDCCallback() {
  const { t } = useTranslation();
  const { code, error, error_description } = Route.useSearch();
  const navigate = useNavigate();
  const [mfaToken, setMfaToken] = useState<string | null>(null);
  const [mfaCode, setMfaCode] = useState('');
  const [useRecovery, setUseRecovery] = useState(false);
  const [mfaError, setMfaError] = useState('');
  const mfaTokenRef = useRef<string | null>(null);

  const exchangeMutation = useOIDCExchange({
    onMfaRequired: (token, invalid) => {
      const next = token || mfaTokenRef.current;
      if (next) {
        mfaTokenRef.current = next;
        setMfaToken(next);
      }
      if (invalid) {
        setMfaError(t(useRecovery ? 'commercial.auth.mfa.recoveryInvalid' : 'commercial.auth.mfa.codeInvalid'));
      } else {
        setMfaError('');
        setMfaCode('');
      }
    },
    onError: (err) => {
      const info = apiErrorInfo(err);
      if (mfaTokenRef.current && (info.status === 429 || info.status === 400 || info.status === 401)) {
        if (info.status === 429) {
          setMfaError(errorMessage(t, err));
          return;
        }
        if (info.code === 'mfa_invalid') {
          setMfaError(t(useRecovery ? 'commercial.auth.mfa.recoveryInvalid' : 'commercial.auth.mfa.codeInvalid'));
          return;
        }
      }
      toast.error(t('auth.signIn.oidc.failed'), { description: err instanceof Error ? err.message : undefined });
      navigate({ to: '/sign-in', search: { redirect: consumeOIDCRedirect() } });
    },
  });
  const hasAttemptedRef = useRef(false);

  useEffect(() => {
    // Prevent strict mode double-firing
    if (hasAttemptedRef.current) return;
    hasAttemptedRef.current = true;

    if (error) {
      toast.error(error_description || error || 'Authentication failed');
      navigate({ to: '/sign-in', search: { redirect: consumeOIDCRedirect() } });
      return;
    }

    if (!code) {
      toast.error('Missing authorization code');
      navigate({ to: '/sign-in', search: { redirect: consumeOIDCRedirect() } });
      return;
    }

    exchangeMutation.mutate(code);
  }, [code, error, error_description, navigate, exchangeMutation]);

  if (mfaToken) {
    const normalized = normalizeCode(mfaCode);
    const valid = useRecovery ? RECOVERY_PATTERN.test(normalized) : TOTP_PATTERN.test(normalized);
    return (
      <div className='bg-background flex h-screen w-full flex-col items-center justify-center px-4'>
        <form
          className='bg-card border-border grid w-full max-w-sm gap-4 rounded-xl border p-6 shadow-lg'
          onSubmit={(e) => {
            e.preventDefault();
            if (!valid || exchangeMutation.isPending) return;
            setMfaError('');
            exchangeMutation.mutate({
              mfa_token: mfaToken,
              ...(useRecovery ? { recovery_code: normalized } : { totp_code: normalized }),
            });
          }}
        >
          <div className='space-y-1'>
            <h2 className='text-lg font-semibold'>{t('commercial.auth.mfa.title')}</h2>
            <p className='text-muted-foreground text-sm leading-relaxed'>
              {t(useRecovery ? 'commercial.auth.mfa.recoveryHint' : 'commercial.auth.mfa.totpHint')}
            </p>
          </div>
          <div className='grid gap-2'>
            <Label htmlFor='oidc-mfa-code'>{t(useRecovery ? 'commercial.auth.mfa.recoveryLabel' : 'commercial.auth.mfa.codeLabel')}</Label>
            <Input
              id='oidc-mfa-code'
              value={mfaCode}
              onChange={(e) => setMfaCode(useRecovery ? e.target.value.slice(0, 64) : e.target.value.replace(/\D/g, '').slice(0, 6))}
              autoComplete='one-time-code'
              inputMode={useRecovery ? 'text' : 'numeric'}
              placeholder={useRecovery ? 'abcd-efgh-ijkl-mnop' : '123456'}
              className='h-10 font-mono tracking-widest'
              autoFocus
              data-testid='oidc-mfa-code'
            />
          </div>
          {mfaError && (
            <p role='alert' className='text-destructive text-sm'>
              {mfaError}
            </p>
          )}
          <Button type='submit' className='h-10 w-full' disabled={!valid || exchangeMutation.isPending} data-testid='oidc-mfa-submit'>
            {exchangeMutation.isPending ? <Loader2 className='size-4 animate-spin' /> : t('commercial.auth.mfa.submit')}
          </Button>
          <div className='flex flex-wrap items-center justify-between gap-2 text-sm'>
            <button
              type='button'
              className='text-foreground underline underline-offset-4 hover:opacity-80'
              onClick={() => {
                setUseRecovery((v) => !v);
                setMfaCode('');
                setMfaError('');
              }}
            >
              {t(useRecovery ? 'commercial.auth.mfa.useTotp' : 'commercial.auth.mfa.useRecovery')}
            </button>
            <button
              type='button'
              className='text-muted-foreground underline underline-offset-4 hover:opacity-80'
              onClick={() => navigate({ to: '/sign-in', search: { redirect: consumeOIDCRedirect() } })}
            >
              {t('commercial.errors.goBack')}
            </button>
          </div>
        </form>
      </div>
    );
  }

  return (
    <div className="flex h-screen w-full flex-col items-center justify-center bg-slate-50">
      <div className="flex flex-col items-center space-y-4 rounded-xl bg-white p-8 text-center shadow-lg">
        <div className="flex h-16 w-16 items-center justify-center rounded-full bg-slate-100">
          <Loader2 className="h-8 w-8 animate-spin text-slate-800" />
        </div>
        <div className="space-y-2">
          <h2 className="text-xl font-semibold text-slate-900">Completing Sign In</h2>
          <p className="text-sm text-slate-500">Please wait while we verify your credentials...</p>
        </div>
      </div>
    </div>
  );
}
