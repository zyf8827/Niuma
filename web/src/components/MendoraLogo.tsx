import { useId } from 'react';

export function MendoraLogo({ size = 28 }: { size?: number }) {
  const gradId = useId();
  return (
    <svg width={size} height={size} viewBox="0 0 32 32" aria-hidden="true" style={{ display: 'block', flex: 'none' }}>
      <defs>
        <linearGradient id={gradId} x1="0" y1="0" x2="32" y2="32" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stopColor="#2563EB" />
          <stop offset="100%" stopColor="#4F46E5" />
        </linearGradient>
      </defs>
      <rect width="32" height="32" rx="8" fill={`url(#${gradId})`} />
      <rect x="0.5" y="0.5" width="31" height="31" rx="7.5" fill="none" stroke="rgba(255,255,255,0.18)" />
      <path
        d="M8.5 16.5V15.5C8.5 11.36 11.86 8 16 8C20.14 8 23.5 11.36 23.5 15.5V16.5"
        stroke="#fff"
        strokeWidth="2.2"
        strokeLinecap="round"
        fill="none"
      />
      <rect x="6.2" y="15.2" width="3.6" height="6.2" rx="1.8" fill="#fff" />
      <rect x="22.2" y="15.2" width="3.6" height="6.2" rx="1.8" fill="#fff" />
      <path
        d="M23.6 20.5C23.6 23.2 21.4 24.8 18.6 24.8H16.8"
        stroke="#fff"
        strokeWidth="1.9"
        strokeLinecap="round"
        fill="none"
      />
      <circle cx="16" cy="24.8" r="1.4" fill="#fff" />
      <path
        d="M16 11.6L17.15 14.85L20.4 16L17.15 17.15L16 20.4L14.85 17.15L11.6 16L14.85 14.85Z"
        fill="#fff"
      />
    </svg>
  );
}
