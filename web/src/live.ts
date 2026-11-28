import { useQueryClient } from '@tanstack/react-query';
import { useEffect } from 'react';
import type { RuntimeFlow } from './types/domain';

interface LiveChange {
  kind?: string;
  ticket_id?: string;
}

export const runtimeFlows = new EventTarget();

// useLiveUpdates reloads status queries when the server reports a committed change.
// Step-by-step run progress stays on the per-run event stream.
export function useLiveUpdates() {
  const qc = useQueryClient();
  useEffect(() => {
    const es = new EventSource('/api/v1/live', { withCredentials: true });
    let closed = false;
    let timer = 0;
    const pending = new Set<string>();
    const flush = () => {
      timer = 0;
      for (const key of pending) {
        void qc.invalidateQueries({ queryKey: key.split('\0') });
      }
      pending.clear();
    };
    const schedule = (queryKey: string[]) => {
      pending.add(queryKey.join('\0'));
      if (!timer) timer = window.setTimeout(flush, 200);
    };
    const refresh = (change: LiveChange) => {
      if (change.kind === 'usage') {
        // A model call only moves the usage totals; nothing else has changed.
        schedule(['model-usage']);
        if (change.ticket_id) schedule(['ticket-model-usage', change.ticket_id]);
        return;
      }
      schedule(['agent-runtime']);
      schedule(['model-usage']);
      schedule(['tickets']);
      schedule(['project-tickets']);
      if (change.ticket_id && change.kind !== 'refresh') {
        schedule(['ticket', change.ticket_id]);
        schedule(['ticket-timeline', change.ticket_id]);
        schedule(['ticket-tech-assist-files', change.ticket_id]);
        schedule(['ticket-duplicates',change.ticket_id]);
        schedule(['ticket-assist-deliveries',change.ticket_id]);
        schedule(['ticket-runs', change.ticket_id]);
        schedule(['ticket-model-usage', change.ticket_id]);
      } else {
        schedule(['ticket']);
        schedule(['ticket-timeline']);
        schedule(['ticket-duplicates']);
        schedule(['ticket-assist-deliveries']);
        schedule(['ticket-runs']);
        schedule(['ticket-model-usage']);
      }
      if (change.kind === 'kb_import' || change.kind === 'refresh') {
        schedule(['kb-imports']);
      }
    };
    es.addEventListener('status', (event) => {
      let change: LiveChange = { kind: 'refresh' };
      try {
        change = JSON.parse((event as MessageEvent<string>).data) as LiveChange;
      } catch {
        change = { kind: 'refresh' };
      }
      refresh(change);
    });
    es.addEventListener('flow', (event: MessageEvent<string>) => {
      try {
        const flow = JSON.parse(event.data) as RuntimeFlow;
        if (typeof flow?.project_id === 'string' && typeof flow.from === 'string' && typeof flow.to === 'string') {
          runtimeFlows.dispatchEvent(new CustomEvent<RuntimeFlow>('flow', { detail: flow }));
        }
      } catch {
        // A malformed transient event can be dropped.
      }
    });
    es.onopen = () => {
      if (!closed) refresh({ kind: 'refresh' });
    };
    return () => {
      closed = true;
      window.clearTimeout(timer);
      es.close();
    };
  }, [qc]);
}
