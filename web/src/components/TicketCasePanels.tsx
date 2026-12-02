import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Button, Card, Input, Select, Space, Tag, Typography, message } from 'antd';
import { useState } from 'react';
import type { Ticket, TicketEvent } from '../types/domain';
import { api } from '../api/client';
import { TicketSymptom } from './TicketSymptom';

type DuplicateRef = {
  ticket_id: string;
  target_id: string;
  reason: string;
  state: string;
  number?: string;
  title?: string;
};

type KnowledgeReview = {
  wanted_version: number;
  state: string;
  kb_path?: string;
  last_result?: string;
};

type DuplicatesPayload = {
  duplicate_of?: DuplicateRef | null;
  duplicates?: DuplicateRef[];
  total?: number;
  active_count?: number;
  last_report_at?: string | null;
  knowledge_review?: KnowledgeReview | null;
};

type AssistDelivery = {
  id: string;
  state: string;
  channel: string;
  last_error_code?: string;
  updated_at: string;
  attempts: number;
};

type SymptomBody = {
  text: string;
  expected_symptom_version: number;
  client_request_id: string;
};

async function request<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    credentials: 'include',
    ...init,
    headers: {
      ...(init?.body instanceof FormData ? {} : { 'Content-Type': 'application/json' }),
      ...(init?.headers ?? {}),
    },
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new Error((data as { error?: string }).error || `请求失败 (${res.status})`);
  }
  return data as T;
}

export function newRequestId(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, '0')).join('');
}

export function submitExplicitTechAssist(
  id: string,
  contentMD: string,
  files: File[],
  gate: { assist_request_id: string; expected_revision: number },
) {
  const fd = new FormData();
  fd.append('content_md', contentMD);
  fd.append('assist_request_id', gate.assist_request_id);
  fd.append('expected_revision', String(gate.expected_revision));
  fd.append('client_request_id', newRequestId());
  for (const f of files) fd.append('files', f);
  return request<{ ticket: Ticket; uploaded_files: string[]; message: string }>(`/api/v1/tickets/${id}/tech-assist`, {
    method: 'POST',
    body: fd,
  });
}

export function submitSupplement(id: string, contentMD: string, files: File[]) {
  const fd = new FormData();
  fd.append('content_md', contentMD);
  fd.append('client_request_id', newRequestId());
  for (const file of files) fd.append('files', file);
  return request<{ ticket: Ticket; uploaded_files: string[]; message: string }>(`/api/v1/tickets/${id}/supplements`, { method: 'POST', body: fd });
}

export function postExplicitAction(
  id: string,
  action: string,
  reason: string | undefined,
  gate: { assist_request_id?: string; expected_revision: number },
) {
  return request<Ticket>(`/api/v1/tickets/${id}/actions`, {
    method: 'POST',
    body: JSON.stringify({
      action,
      reason,
      ...(gate.assist_request_id ? { assist_request_id: gate.assist_request_id } : {}),
      expected_revision: gate.expected_revision,
      client_request_id: newRequestId(),
    }),
  });
}

function refLabel(item: DuplicateRef): string {
  return [item.number, item.title].filter(Boolean).join(' ') || item.target_id;
}

export function TicketPhenomenonPanel({ ticket }: { ticket: Ticket }) {
  const id = ticket.id;
  const qc = useQueryClient();
  const [symptomDraft, setSymptomDraft] = useState<{ text: string; version: number }>();
  const refresh = () => {
    const detail = qc.invalidateQueries({ queryKey: ['ticket', id] });
    qc.invalidateQueries({ queryKey: ['ticket-timeline', id] });
    qc.invalidateQueries({ queryKey: ['ticket-duplicates', id] });
    qc.invalidateQueries({ queryKey: ['tickets'] });
    return detail;
  };

  const symptomMut = useMutation({
    mutationFn: (body: SymptomBody) =>
      request(`/api/v1/tickets/${id}/symptom`, { method: 'PUT', body: JSON.stringify(body) }),
    onSuccess: async () => {
      await refresh();
      setSymptomDraft(undefined);
      message.success('已更新问题描述');
    },
    onError: (e: Error) => { message.error(e.message); refresh(); },
  });

  const symptom = ticket.symptom_text ?? '';
  const phenomenon = ticket.ai_conclusion?.problem_phenomenon?.trim();
  const finding = ticket.latest_finding;
  const findingText = (typeof finding === 'string' ? finding : finding?.public_text || finding?.text)?.trim();
  const closed = ticket.status === 'closed';

  return (
    <>
      <Card title="问题现象" extra={!closed && !symptomDraft && (
        <Button type="link" aria-label="编辑问题描述" onClick={() => setSymptomDraft({ text: symptom, version: ticket.symptom_version ?? 0 })}>
          编辑
        </Button>
      )}>
        {phenomenon && (
          <Typography.Paragraph style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
            {phenomenon}
          </Typography.Paragraph>
        )}
        {!closed && symptomDraft ? (
          <Space direction="vertical" size={8} style={{ width: '100%' }}>
            <Input.TextArea
              aria-label="问题描述"
              autoFocus
              value={symptomDraft.text}
              onChange={(e) => setSymptomDraft({ ...symptomDraft, text: e.target.value })}
              autoSize={{ minRows: 3, maxRows: 10 }}
              disabled={symptomMut.isPending}
            />
            <Space>
              <Button
                type="primary"
                disabled={!symptomDraft.text.trim()}
                loading={symptomMut.isPending}
                onClick={() => symptomMut.mutate({
                  text: symptomDraft.text.trim(),
                  expected_symptom_version: symptomDraft.version,
                  client_request_id: newRequestId(),
                })}
              >
                保存
              </Button>
              <Button disabled={symptomMut.isPending} onClick={() => setSymptomDraft(undefined)}>取消</Button>
            </Space>
          </Space>
        ) : symptom || ticket.symptom_images?.length ? (
          phenomenon && symptom && phenomenon !== symptom ? (
            <details>
              <summary>查看原始描述与截图</summary>
              <TicketSymptom text={symptom} images={ticket.symptom_images} />
            </details>
          ) : <TicketSymptom text={phenomenon ? '' : symptom} images={ticket.symptom_images} />
        ) : !phenomenon && (
          <Typography.Text type="secondary">暂无问题描述</Typography.Text>
        )}
      </Card>

      {findingText && !ticket.ai_conclusion && (
        <Card title="问题研判">
          <Typography.Paragraph style={{ margin: 0, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
            {findingText}
          </Typography.Paragraph>
        </Card>
      )}
    </>
  );
}

export function TicketRelationsPanel({ ticket, timeline }: { ticket: Ticket; timeline: TicketEvent[] }) {
  const id = ticket.id;
  const qc = useQueryClient();
  const [dupTarget, setDupTarget] = useState('');
  const [dupEditing, setDupEditing] = useState(false);
  const [dupReason, setDupReason] = useState('');
  const [dupEvidenceIds, setDupEvidenceIds] = useState<string[]>([]);
  const [reviewAction, setReviewAction] = useState('recheck');
  const [reviewReasons, setReviewReasons] = useState('');

  const duplicateEvidence = dupEditing ? timeline.flatMap((event) => {
    const content = event.payload?.content_md;
    if (event.type !== 'tech_assist_replied' || typeof content !== 'string' || !content.trim()) return [];
    return [{ type: 'tech_assist', source: event.id, excerpt: Array.from(content.trim()).slice(0, 200).join('') }];
  }) : [];
  const selectedDupEvidence = duplicateEvidence.filter((item) => dupEvidenceIds.includes(item.source));

  const duplicates = useQuery({
    queryKey: ['ticket-duplicates', id],
    queryFn: () => request<DuplicatesPayload>(`/api/v1/tickets/${id}/duplicates`),
  });
  const resolvedTickets = useQuery({
    queryKey: ['tickets', 'duplicate-targets', ticket.project_id],
    queryFn: () => api.listTickets({ project_id: ticket.project_id, status: 'closed' }),
    enabled: dupEditing,
  });
  const refresh = () => {
    const detail = qc.invalidateQueries({ queryKey: ['ticket', id] });
    qc.invalidateQueries({ queryKey: ['ticket-timeline', id] });
    qc.invalidateQueries({ queryKey: ['ticket-duplicates', id] });
    qc.invalidateQueries({ queryKey: ['tickets'] });
    return detail;
  };

  const dupMut = useMutation({
    mutationFn: async (target: string | null) => {
      const original = target ? await request<Ticket>(`/api/v1/tickets/${encodeURIComponent(target)}`) : undefined;
      return request(`/api/v1/tickets/${id}/duplicate`, {
        method: 'PUT',
        body: JSON.stringify({
          target_id: target,
          target_revision: original?.revision,
          expected_revision: ticket.revision,
          reason: dupReason.trim(),
          evidence: target ? selectedDupEvidence : undefined,
          client_request_id: newRequestId(),
        }),
      });
    },
    onSuccess: () => {
      setDupTarget('');
      setDupReason('');
      setDupEvidenceIds([]);
      setDupEditing(false);
      message.success('已更新工单关联');
      refresh();
    },
    onError: (e: Error) => { message.error(e.message); refresh(); },
  });

  const reviewMut = useMutation({
    mutationFn: () => {
      const review = duplicates.data?.knowledge_review;
      return request(`/api/v1/tickets/${id}/knowledge-review`, {
        method: 'POST',
        body: JSON.stringify({
          expected_input_version: review?.wanted_version,
          action: reviewAction,
          reason: reviewReasons.trim(),
          client_request_id: newRequestId(),
        }),
      });
    },
    onSuccess: () => {
      message.success('已提交知识复核');
      setReviewReasons('');
      refresh();
    },
    onError: (e: Error) => { message.error(e.message); refresh(); },
  });

  const dup = duplicates.data;

  return (
    <Card title="工单关联" extra={dup?.active_count ? <Tag>有效重复 {dup.active_count} 单</Tag> : null}>
      <Space direction="vertical" size={8} style={{ width: '100%' }}>
        {duplicates.isError && duplicates.error instanceof Error && (
          <Typography.Text type="danger">{duplicates.error.message}</Typography.Text>
        )}
        {dup?.duplicate_of && (
          <Typography.Text>
            重复于{' '}
            <Typography.Link href={`/tickets/${dup.duplicate_of.target_id}`}>{refLabel(dup.duplicate_of)}</Typography.Link>
          </Typography.Text>
        )}
        {(dup?.duplicates ?? []).map((item) => (
          <Typography.Link key={item.ticket_id} href={`/tickets/${item.ticket_id}`}>
            {refLabel(item)}{item.state === 'needs_review' ? '（待复核）' : ''}
          </Typography.Link>
        ))}
        {!dup?.duplicate_of && (dup?.duplicates ?? []).length === 0 && !duplicates.isLoading && (
          <Typography.Text type="secondary">暂无关联工单</Typography.Text>
        )}
        {dup?.last_report_at && <Typography.Text type="secondary">最近报告 {new Date(dup.last_report_at).toLocaleString('zh-CN')}</Typography.Text>}
        {!dupEditing && ticket.revision !== undefined && (
          <Button onClick={() => setDupEditing(true)}>编辑重复关联</Button>
        )}
        {dupEditing && (
          <>
            <Select
              allowClear
              showSearch
              optionFilterProp="label"
              aria-label="关联工单"
              placeholder="选择同项目已解决工单"
              value={dupTarget || undefined}
              onChange={(id) => setDupTarget(id ?? '')}
              options={(resolvedTickets.data?.items ?? [])
                .filter((item) => item.id !== id && ['resolved', 'reporter_confirmed', 'fixed'].includes(item.resolution ?? ''))
                .map((item) => ({ value: item.id, label: `${item.number} ${item.title}` }))}
              notFoundContent="暂无符合条件的已解决工单"
              loading={resolvedTickets.isFetching}
              style={{ width: '100%' }}
            />
            <Input
              aria-label="关联原因"
              placeholder="关联或撤销原因"
              value={dupReason}
              onChange={(e) => setDupReason(e.target.value)}
            />
            <Select
              mode="multiple"
              allowClear
              aria-label="重复关联依据"
              placeholder="选择本单技术协助回复"
              notFoundContent="本单暂无可选的技术协助回复"
              value={dupEvidenceIds}
              onChange={setDupEvidenceIds}
              options={duplicateEvidence.map((item) => ({ value: item.source, label: item.excerpt }))}
              style={{ width: '100%' }}
            />
            <Space wrap>
              <Button disabled={dupMut.isPending} onClick={() => {
                setDupEditing(false);
                setDupTarget('');
                setDupReason('');
                setDupEvidenceIds([]);
              }}>取消</Button>
              <Button
                type="primary"
                disabled={!dupTarget.trim() || !dupReason.trim() || selectedDupEvidence.length === 0}
                loading={dupMut.isPending}
                onClick={() => dupMut.mutate(dupTarget.trim())}
              >
                标记重复
              </Button>
              <Button
                disabled={!dup?.duplicate_of || !dupReason.trim()}
                loading={dupMut.isPending}
                onClick={() => dupMut.mutate(null)}
              >
                撤销关联
              </Button>
            </Space>
          </>
        )}
        {dup?.knowledge_review && <Typography.Text strong>知识复核</Typography.Text>}
        {dup?.knowledge_review?.last_result && <Typography.Text>{dup.knowledge_review.last_result}</Typography.Text>}
        {dup?.knowledge_review?.kb_path && <Typography.Text type="secondary">{dup.knowledge_review.kb_path}</Typography.Text>}
        {dup?.knowledge_review?.state === 'needs_review' && ticket.status === 'closed' && (
          <>
            <Select
              aria-label="复核动作"
              value={reviewAction}
              onChange={setReviewAction}
              options={[
                { value: 'recheck', label: '重新核验' },
                { value: 'keep_suspended', label: '继续停用' },
              ]}
              style={{ width: 140 }}
            />
            <Input.TextArea
              aria-label="复核理由"
              placeholder="理由，每行一条"
              value={reviewReasons}
              onChange={(e) => setReviewReasons(e.target.value)}
              autoSize={{ minRows: 2, maxRows: 6 }}
            />
            <Button
              disabled={!reviewReasons.trim()}
              loading={reviewMut.isPending}
              onClick={() => reviewMut.mutate()}
            >
              提交复核
            </Button>
          </>
        )}
      </Space>
    </Card>
  );
}

export function TicketAssistDeliveryPanel({ ticket }: { ticket: Ticket }) {
  const id = ticket.id;
  const qc = useQueryClient();
  const deliveries = useQuery({
    queryKey: ['ticket-assist-deliveries', id],
    queryFn: () => request<{ items?: AssistDelivery[] }>(`/api/v1/tickets/${id}/assist-deliveries`),
  });

  const refresh = () => qc.invalidateQueries({ queryKey: ['ticket-assist-deliveries', id] });

  const retryMut = useMutation({
    mutationFn: (deliveryId: string) =>
      request(`/api/v1/tickets/${id}/assist-deliveries/${deliveryId}/retry`, { method: 'POST' }),
    onSuccess: () => {
      message.success('已安排重试');
      refresh();
    },
    onError: (e: Error) => { message.error(e.message); refresh(); },
  });

  const deliveryItems = deliveries.data?.items ?? [];
  return (
    <Card title="技术协助投递">
      <Space direction="vertical" size={10} style={{ width: '100%' }}>
        {deliveries.isError && deliveries.error instanceof Error && (
          <Typography.Text type="danger">{deliveries.error.message}</Typography.Text>
        )}
        {deliveryItems.length === 0 && !deliveries.isLoading && (
          <Typography.Text type="secondary">暂无投递</Typography.Text>
        )}
        {deliveryItems.map((item) => (
          <Space key={item.id} wrap>
            <Typography.Text>{item.channel || item.id}</Typography.Text>
            <Tag>{({ accepted: '已受理', failed: '失败', unknown: '结果未知', pending: '待发送', sending: '发送中', cancelled: '已取消' })[item.state] || item.state}</Tag>
            {item.last_error_code && <Typography.Text type="danger">{item.last_error_code}</Typography.Text>}
            <Button
              size="small"
              disabled={!ticket.active_assist_id || !['failed', 'unknown', 'cancelled'].includes(item.state)}
              loading={retryMut.isPending && retryMut.variables === item.id}
              onClick={() => retryMut.mutate(item.id)}
            >
              重试
            </Button>
          </Space>
        ))}
      </Space>
    </Card>
  );
}
