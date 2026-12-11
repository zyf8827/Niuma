function isWindowsOrUNCPathToken(token: string): boolean {
  const trimmed = token.replace(/^[([{"'`]+/, '');
  if (/^\\\\[A-Za-z0-9]/.test(trimmed) && trimmed.indexOf('\\', 2) > 2) {
    return true;
  }
  return /(?:^|[^A-Za-z0-9])[A-Za-z]:\\/.test(token);
}

/**
 * Normalizes CRLF/CR line endings and converts double-escaped "\n", "\r\n", "\t"
 * sequences from LLM outputs into real whitespace while preserving Windows/UNC paths.
 */
export function normalizeModelText(raw?: string | null): string {
  if (!raw) return '';
  if (!raw.includes('\\') && !raw.includes('\r')) return raw;

  const normalizedCR = raw.replace(/\r\n/g, '\n').replace(/\r/g, '\n');
  if (!normalizedCR.includes('\\')) return normalizedCR;

  return normalizedCR
    .split(/([ \n\t]+)/)
    .map((part) => {
      if (!part || !part.includes('\\') || /^[ \n\t]+$/.test(part)) return part;
      if (isWindowsOrUNCPathToken(part)) return part;
      return part.replace(/\\r\\n/g, '\n').replace(/\\n/g, '\n').replace(/\\t/g, '\t');
    })
    .join('');
}
