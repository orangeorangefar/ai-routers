import { useTranslation } from 'react-i18next';
import { AxonHubLogo } from '@/components/axonhub-logo';
import { usePublicBrand } from '@/config/brand';

/**
 * AutoRouterDiagram — Vercel Geist monochrome adaptive topology diagram.
 * Uses CSS variables so it renders crisply in both Light and Dark themes.
 */
export default function AutoRouterDiagram() {
  const { t } = useTranslation();
  const { displayName } = usePublicBrand();
  return (
    <div className='text-foreground w-full select-none'>
      <svg viewBox='60 10 546 330' role='img' aria-labelledby='auto-router-title' className='h-auto w-full' preserveAspectRatio='xMinYMid meet'>
        <title id='auto-router-title'>{t('commercial.auth.diagramTitle', { brand: displayName })}</title>

        <style>{`
          .ar-dash {
            stroke-dasharray: 5 7;
            animation: ar-dash-flow 3.2s linear infinite;
          }
          @keyframes ar-dash-flow {
            to { stroke-dashoffset: -120; }
          }
          .ar-pulse {
            transform-origin: 356px 175px;
            animation: ar-pulse 3s ease-in-out infinite;
          }
          @keyframes ar-pulse {
            0%, 100% { opacity: 0.7; transform: scale(1); }
            50% { opacity: 1; transform: scale(1.025); }
          }
        `}</style>

        <defs>
          <marker id='ar-arrow' markerWidth='7' markerHeight='7' refX='7' refY='3.5' orient='auto'>
            <path d='M0,0 L7,3.5 L0,7 Z' fill='currentColor' fillOpacity='0.65' />
          </marker>
        </defs>

        {/* Center routing core */}
        <g className='ar-pulse'>
          <circle cx='356' cy='175' r='74' fill='none' stroke='currentColor' strokeOpacity='0.1' strokeWidth='1.2' />
          <circle cx='356' cy='175' r='48' fill='none' stroke='currentColor' strokeOpacity='0.18' strokeWidth='1.2' />
          <circle cx='356' cy='175' r='28' fill='currentColor' fillOpacity='0.05' stroke='currentColor' strokeOpacity='0.35' strokeWidth='1.4' />
        </g>

        <text
          x='356'
          y='116'
          textAnchor='middle'
          fontSize='11'
          fill='currentColor'
          fillOpacity='0.55'
          fontFamily='var(--font-mono, monospace)'
          letterSpacing='0.08em'
        >
          {(displayName || 'AI ROUTERS').toUpperCase()}
        </text>

        <AxonHubLogo x='342' y='161' width='28' height='28' className='text-foreground size-[28px]' />

        {/* Left upstream providers */}
        <g fontFamily='var(--font-mono, monospace)' fontSize='12.5'>
          {[
            { y: 92, label: 'OpenAI' },
            { y: 155, label: 'Anthropic' },
            { y: 218, label: 'Gemini / DS' },
          ].map((item) => (
            <g key={item.label}>
              <rect
                x='68'
                y={item.y}
                rx='6'
                ry='6'
                width='126'
                height='40'
                fill='var(--card)'
                stroke='currentColor'
                strokeOpacity='0.16'
                strokeWidth='1.2'
              />
              <circle cx='84' cy={item.y + 20} r='3' fill='#10b981' />
              <text x='138' y={item.y + 24} textAnchor='middle' fill='currentColor' fillOpacity='0.88'>
                {item.label}
              </text>
            </g>
          ))}
        </g>

        {/* Connectors: upstreams -> router */}
        <path d='M194 112 C 242 112, 276 142, 326 164' fill='none' stroke='currentColor' strokeOpacity='0.35' strokeWidth='1.4' className='ar-dash' />
        <path d='M194 175 C 242 175, 276 175, 326 175' fill='none' stroke='#0070f3' strokeOpacity='0.75' strokeWidth='1.6' className='ar-dash' />
        <path d='M194 238 C 242 238, 276 208, 326 186' fill='none' stroke='currentColor' strokeOpacity='0.35' strokeWidth='1.4' className='ar-dash' />

        {/* Right developer clients */}
        <g fontFamily='var(--font-mono, monospace)' fontSize='11.5'>
          {[
            { y: 92, label: 'Claude Code' },
            { y: 155, label: 'Codex CLI' },
            { y: 218, label: 'OpenAI SDK' },
          ].map((client) => (
            <g key={client.label}>
              <rect
                x='492'
                y={client.y}
                rx='6'
                ry='6'
                width='104'
                height='40'
                fill='var(--card)'
                stroke='currentColor'
                strokeOpacity='0.16'
                strokeWidth='1.2'
              />
              <text x='544' y={client.y + 24} textAnchor='middle' fill='currentColor' fillOpacity='0.82'>
                {client.label}
              </text>
            </g>
          ))}
        </g>

        {/* Connectors: router -> clients */}
        <path d='M386 168 C 430 146, 456 122, 488 112' fill='none' stroke='currentColor' strokeOpacity='0.35' strokeWidth='1.3' className='ar-dash' markerEnd='url(#ar-arrow)' />
        <path d='M386 175 C 430 175, 456 175, 488 175' fill='none' stroke='#0070f3' strokeOpacity='0.75' strokeWidth='1.6' className='ar-dash' markerEnd='url(#ar-arrow)' />
        <path d='M386 182 C 430 204, 456 228, 488 238' fill='none' stroke='currentColor' strokeOpacity='0.35' strokeWidth='1.3' className='ar-dash' markerEnd='url(#ar-arrow)' />
      </svg>
    </div>
  );
}
