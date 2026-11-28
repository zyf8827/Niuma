import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Button, Card, Input, Select, Space, Tag, Typography, message } from 'antd';
import { useState } from 'react';
import type { Evidence, Ticket, TicketEvent } from '../types/domain';
import { api } from '../api/client';

/** GET /tickets/{id} 上父级稍后并入 Ticket 的可选字段。 */
export type TicketCaseView = Ticket & {
  symptom_text?: string;
  symptom_version?: number;
  latest_finding?: {
    event_id?: string;
    id?: string;
    text?: string;
    public_text?: string;
    evidence?: Evidence[];
  };
  revision?: number;
  active_assist_id?: string;
};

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
  source_event_ids: string[];
  reason: string;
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

function sourceText(event: TicketEvent): string {
  const text = event.payload?.text ?? event.payload?.content_md;
  return typeof text === 'string' ? text.trim() : '';
}

export function TicketCasePanels({
  ticket,
  timeline,
}: {
  ticket: TicketCaseView;
  timeline: TicketEvent[];
}) {
  const id = ticket.id;
  const qc = useQueryClient();
  const [symptomText, setSymptomText] = useState<string | null>(null);
  const [symptomReason, setSymptomReason] = useState('');
  const [sourceIds, setSourceIds] = useState<string[]>([]);
  const [findingText, setFindingText] = useState('');
  const [findingEvidence, setFindingEvidence] = useState<string[]>([]);
  const evidenceEvents = timeline.filter((event) =>
    ['tech_assist_replied', 'supplement_received', 'im_message', 'web_question'].includes(event.type) && sourceText(event));
  const selectedEvidence = (): Evidence[] => evidenceEvents.flatMap((event) =>
    findingEvidence.includes(event.id) ? [{
      type: event.type === 'tech_assist_replied' ? 'tech_assist' : 'reported_observation', source: event.id, excerpt: sourceText(event).slice(0, 200),
    }] : []);
  const findingID = ticket.latest_finding?.event_id ?? ticket.latest_finding?.id;
  const [supersede, setSupersede] = useState(true);
  const [dupTarget, setDupTarget] = useState('');
  const [dupEditing, setDupEditing] = useState(false);
  const [dupReason, setDupReason] = useState('');
  const [reviewAction, setReviewAction] = useState('recheck');
  const [reviewReasons, setReviewReasons] = useState('');

  const duplicates = useQuery({
    queryKey: ['ticket-duplicates', id],
    queryFn: () => request<DuplicatesPayload>(`/api/v1/tickets/${id}/duplicates`),
  });
  const resolvedTickets = useQuery({
    queryKey: ['duplicate-targets', ticket.project_id],
    queryFn: () => api.listTickets({ project_id: ticket.project_id, status: 'closed' }),
    enabled: dupEditing,
  });
  const deliveries = useQuery({
    queryKey: ['ticket-assist-deliveries', id],
    queryFn: () => request<{ items?: AssistDelivery[] }>(`/api/v1/tickets/${id}/assist-deliveries`),
  });

  const refresh = () => {
    qc.invalidateQueries({ queryKey: ['ticket', id] });
    qc.invalidateQueries({ queryKey: ['ticket-timeline', id] });
    qc.invalidateQueries({ queryKey: ['ticket-duplicates', id] });
    qc.invalidateQueries({ queryKey: ['ticket-assist-deliveries', id] });
    qc.invalidateQueries({ queryKey: ['tickets'] });
  };

  const symptomMut = useMutation({
    mutationFn: (body: SymptomBody) =>
      request<Ticket>(`/api/v1/tickets/${id}/symptom`, { method: 'PUT', body: JSON.stringify(body) }),
    onSuccess: () => {
      setSymptomText(null);
      setSymptomReason('');
      message.success('已更新问题描述');
      refresh();
    },
    onError: (e: Error) => { message.error(e.message); refresh(); },
  });

  const findingMut = useMutation({
    mutationFn: () => {
      const evidence = selectedEvidence();
      const body: Record<string, unknown> = {
        public_text: findingText.trim(),
        evidence,
        expected_revision: ticket.revision ?? 0,
        client_request_id: newRequestId(),
      };
      if (supersede && findingID) {
        body.supersedes_event_id = findingID;
      }
      return request<Ticket>(`/api/v1/tickets/${id}/findings`, { method: 'POST', body: JSON.stringify(body) });
    },
    onSuccess: () => {
      setFindingText('');
      setFindingEvidence([]);
      message.success('已提交问题研判');
      refresh();
    },
    onError: (e: Error) => { message.error(e.message); refresh(); },
  });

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
          evidence: target ? selectedEvidence().filter((item) => item.type === 'tech_assist') : undefined,
          client_request_id: newRequestId(),
        }),
      });
    },
    onSuccess: () => {
      setDupTarget('');
      setDupReason('');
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

  const retryMut = useMutation({
    mutationFn: (deliveryId: string) =>
      request(`/api/v1/tickets/${id}/assist-deliveries/${deliveryId}/retry`, { method: 'POST' }),
    onSuccess: () => {
      message.success('已安排重试');
      refresh();
    },
    onError: (e: Error) => { message.error(e.message); refresh(); },
  });

  const shownSymptom = symptomText ?? ticket.symptom_text ?? '';
  const dup = duplicates.data;
  const deliveryItems = deliveries.data?.items ?? [];
  const closed = ticket.status === 'closed';

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Card title="问题描述" extra={ticket.symptom_version != null ? <Tag>v{ticket.symptom_version}</Tag> : null}>
        <Space direction="vertical" size={8} style={{ width: '100%' }}>
          <Input.TextArea
            aria-label="问题描述"
            value={shownSymptom}
            onChange={(e) => setSymptomText(e.target.value)}
            autoSize={{ minRows: 3, maxRows: 10 }}
            disabled={closed}
          />
          <Select
            mode="multiple"
            allowClear
            placeholder="依据的时间线事件"
            value={sourceIds}
            onChange={setSourceIds}
            options={timeline.filter((ev) => ['im_message', 'web_question', 'tech_assist_replied', 'supplement_received'].includes(ev.type)).map((ev) => ({
              value: ev.id,
              label: sourceText(ev).slice(0, 80) || `附件 · ${ev.created_at}`,
            }))}
            style={{ width: '100%' }}
            disabled={closed}
          />
          <Input
            aria-label="修改原因"
            placeholder="修改原因"
            value={symptomReason}
            onChange={(e) => setSymptomReason(e.target.value)}
            disabled={closed}
          />
          <Button
            type="primary"
            disabled={closed || !shownSymptom.trim() || !symptomReason.trim() || sourceIds.length === 0}
            loading={symptomMut.isPending}
            onClick={() =>
              symptomMut.mutate({
                text: shownSymptom.trim(),
                source_event_ids: sourceIds,
                reason: symptomReason.trim(),
                expected_symptom_version: ticket.symptom_version ?? 0,
                client_request_id: newRequestId(),
              })
            }
          >
            保存问题描述
          </Button>
        </Space>
      </Card>

      <Card title="问题研判">
        <Space direction="vertical" size={8} style={{ width: '100%' }}>
          {(ticket.latest_finding?.public_text || ticket.latest_finding?.text) ? (
            <Typography.Paragraph style={{ margin: 0, whiteSpace: 'pre-wrap' }}>
              {ticket.latest_finding?.public_text || ticket.latest_finding?.text}
            </Typography.Paragraph>
          ) : (
            <Typography.Text type="secondary">暂无研判</Typography.Text>
          )}
          {(ticket.latest_finding?.evidence ?? []).map((ev, i) => (
            <Typography.Text key={i} type="secondary" style={{ display: 'block' }}>
              {ev.type}{ev.excerpt ? `：${ev.excerpt}` : ''}
            </Typography.Text>
          ))}
          {!closed && (
            <>
              <Input.TextArea
                aria-label="研判说明"
                placeholder="对外可见的研判说明"
                value={findingText}
                onChange={(e) => setFindingText(e.target.value)}
                autoSize={{ minRows: 2, maxRows: 8 }}
              />
              <Select
                mode="multiple"
                aria-label="研判依据"
                placeholder="选择本单材料。用户自述请写明是其反馈"
                value={findingEvidence}
                onChange={setFindingEvidence}
                options={evidenceEvents.map((event) => ({ value: event.id, label: sourceText(event).slice(0, 80) }))}
                style={{ width: '100%' }}
              />
              {findingID && (
                <Select
                  value={supersede ? 'yes' : 'no'}
                  onChange={(v) => setSupersede(v === 'yes')}
                  options={[
                    { value: 'yes', label: '替代当前研判' },
                    { value: 'no', label: '另记一条' },
                  ]}
                  style={{ width: 180 }}
                />
              )}
              <Button
                type="primary"
                disabled={!findingText.trim() || findingEvidence.length === 0}
                loading={findingMut.isPending}
                onClick={() => findingMut.mutate()}
              >
                提交研判
              </Button>
            </>
          )}
        </Space>
      </Card>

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
                loading={resolvedTickets.isFetching}
                style={{ width: '100%' }}
              />
              <Input
                aria-label="关联原因"
                placeholder="关联或撤销原因"
                value={dupReason}
                onChange={(e) => setDupReason(e.target.value)}
              />
              <Space wrap>
                <Button
                  type="primary"
                  disabled={!dupTarget.trim() || !dupReason.trim() || !selectedEvidence().some((item) => item.type === 'tech_assist')}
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
          <Typography.Text strong>知识复核</Typography.Text>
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
    </Space>
  );
}
