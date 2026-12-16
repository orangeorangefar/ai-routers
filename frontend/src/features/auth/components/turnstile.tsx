// 职责: 渲染 Cloudflare Turnstile 人机验证挂件，把一次性 token 交给表单；脚本按需只加载一次。
// 关联文件:
//   frontend/src/features/auth/data/auth-config.ts
//   frontend/src/features/auth/sign-up/components/sign-up-form.tsx
//   frontend/src/features/auth/forgot-password/components/forgot-password-form.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   token 只能用一次：调用方每次提交后改 key 重新挂载本组件来换新 token。
//   部署的 CSP 要放行 https://challenges.cloudflare.com 的 script 与 frame。
import { useEffect, useEffectEvent, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { useTheme } from '@/context/theme-context';

interface TurnstileApi {
  render: (
    el: HTMLElement,
    options: {
      sitekey: string;
      theme: 'light' | 'dark' | 'auto';
      language: string;
      callback: (token: string) => void;
      'expired-callback': () => void;
      'error-callback': () => void;
    }
  ) => string;
  remove: (widgetId: string) => void;
}

declare global {
  interface Window {
    turnstile?: TurnstileApi;
  }
}

const SCRIPT_SRC = 'https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit';
let scriptLoading: Promise<TurnstileApi> | null = null;

function loadTurnstile(): Promise<TurnstileApi> {
  if (window.turnstile) return Promise.resolve(window.turnstile);
  scriptLoading ??= new Promise((resolve, reject) => {
    const script = document.createElement('script');
    script.src = SCRIPT_SRC;
    script.async = true;
    script.onload = () => (window.turnstile ? resolve(window.turnstile) : reject(new Error('turnstile missing')));
    script.onerror = () => {
      scriptLoading = null;
      script.remove();
      reject(new Error('turnstile script failed to load'));
    };
    document.head.appendChild(script);
  });
  return scriptLoading;
}

interface TurnstileProps {
  siteKey: string;
  /** A fresh token, or null when the previous one expired or the challenge failed. */
  onToken: (token: string | null) => void;
}

export function Turnstile({ siteKey, onToken }: TurnstileProps) {
  const { t, i18n } = useTranslation();
  const { theme } = useTheme();
  const box = useRef<HTMLDivElement>(null);
  const [loadFailed, setLoadFailed] = useState(false);
  const emit = useEffectEvent((token: string | null) => onToken(token));
  const widgetTheme = theme === 'system' ? 'auto' : theme;
  const language = i18n.language.startsWith('zh') ? 'zh-CN' : 'en';

  useEffect(() => {
    let widgetId: string | null = null;
    let cancelled = false;
    loadTurnstile()
      .then((api) => {
        if (cancelled || !box.current) return;
        widgetId = api.render(box.current, {
          sitekey: siteKey,
          theme: widgetTheme,
          language,
          callback: (token) => emit(token),
          'expired-callback': () => emit(null),
          'error-callback': () => emit(null),
        });
      })
      .catch(() => {
        if (!cancelled) setLoadFailed(true);
      });
    return () => {
      cancelled = true;
      if (widgetId && window.turnstile) window.turnstile.remove(widgetId);
    };
  }, [siteKey, widgetTheme, language]);

  if (loadFailed) {
    return (
      <p role='alert' className='text-destructive text-sm'>
        {t('commercial.auth.turnstile.loadFailed')}
      </p>
    );
  }
  return <div ref={box} aria-label={t('commercial.auth.turnstile.label')} className='flex min-h-[65px] justify-center' />;
}
