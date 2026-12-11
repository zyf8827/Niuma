import type { Ticket } from '../types/domain';

export function canMarkResolved(tk: Ticket): boolean {
  if (tk.can_mark_resolved !== undefined) return tk.can_mark_resolved;
  if (tk.status === 'confirmed_issue') return false;
  if (tk.status === 'closed') {
    return ['', 'manual', 'auto_closed', 'unresolved', 'waiting_info_timeout'].includes(tk.resolution ?? '');
  }
  return true;
}

export function ticketHasConclusion(tk: Ticket): boolean {
  if (tk.human_conclusion_md?.trim()) return true;
  const c = tk.ai_conclusion;
  return Boolean(c && (c.evidence?.length ?? 0) > 0 && (c.summary?.trim() || c.user_advice?.trim()));
}

export function canReturnToAI(tk: Ticket): boolean {
  return tk.handling_mode === 'human' && (tk.status === 'human_handling' || tk.status === 'escalated');
}

export function formatTicketTime(value?: string, empty = '-'): string {
  if (!value) return empty;
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return empty;
  return d.toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  });
}
