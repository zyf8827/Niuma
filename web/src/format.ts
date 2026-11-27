// Number formats shared by the views that show model usage.

export function formatTokens(value: number) {
  return value.toLocaleString('zh-CN');
}

// Share of input tokens served from the provider cache, or null when nothing was cached.
export function cacheHitPercent(cached: number | undefined, tokensIn: number) {
  if (!cached || cached <= 0 || tokensIn <= 0) return null;
  const pct = Math.min(100, (cached / tokensIn) * 100);
  return `${pct.toFixed(1).replace(/\.0$/, '')}%`;
}
