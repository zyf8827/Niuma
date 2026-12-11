import {
  CheckCircleOutlined,
  DownloadOutlined,
  DownOutlined,
  RobotOutlined,
  SendOutlined,
  StopOutlined,
  UploadOutlined,
} from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  Button,
  Card,
  Checkbox,
  Col,
  Collapse,
  Descriptions,
  Divider,
  Dropdown,
  Form,
  Image,
  Input,
  Modal,
  Row,
  Select,
  Space,
  Tabs,
  Tag,
  Typography,
  Upload,
  message,
} from 'antd';
import type { UploadFile } from 'antd/es/upload/interface';
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { useParams } from 'react-router-dom';
import { api } from '../api/client';
import { AgentExecutionRecords } from '../components/AgentExecutionRecords';
import { CodeEditor } from '../components/CodeEditor';
import { ModelUsagePanel } from '../components/ModelUsagePanel';
import { TicketHandoffCard, TicketTimeline, attachmentDisplayName, formatTimelineTime, resolutionLabel } from '../components/TicketTimeline';
import { HandlingModeTag, IssueKindTag, PriorityTag, TicketSourceTag, TicketStatusTag, priorityLevel } from '../components/TicketBadges';
import { TicketAssistDeliveryPanel, TicketPhenomenonPanel, TicketRelationsPanel, newRequestId, postExplicitAction, submitExplicitTechAssist, submitSupplement } from '../components/TicketCasePanels';
import type { AgentEvent } from '../types/domain';
import { COMPACT_LAYOUT_QUERY, useMediaQuery } from '../utils/useMediaQuery';

function formatFileSize(size: number): string {
  if (size < 1024) return `${size} B`;
  if (size < 1024 * 1024) return `${(size / 1024).toFixed(1)} KB`;
  return `${(size / 1024 / 1024).toFixed(1)} MB`;
}

function formatShortTime(value?: string): string {
  if (!value) return '-';
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return '-';
  return d.toLocaleString('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  });
}

const closeOutcomes = [
  { value: 'unresolved', label: '未解决' },
  { value: 'duplicate', label: '重复工单' },
  { value: 'invalid', label: '无需处理' },
];

interface TicketAction {
  key: string;
  label: string;
  icon?: ReactNode;
  href?: string;
  danger?: boolean;
  primary?: boolean;
  disabled?: boolean;
  loading?: boolean;
  onClick?: () => void;
}

function actionButton(action: TicketAction) {
  return (
    <Button
      key={action.key}
      type={action.primary ? 'primary' : 'default'}
      danger={action.danger}
      icon={action.icon}
      href={action.href}
      loading={action.loading}
      disabled={action.disabled}
      onClick={action.onClick}
    >
      {action.label}
    </Button>
  );
}

export function TicketDetailPage() {
  const { id = '' } = useParams();
  const qc = useQueryClient();
  const compact = useMediaQuery(COMPACT_LAYOUT_QUERY);
  const [assistText, setAssistText] = useState('');
  const [assistFiles, setAssistFiles] = useState<UploadFile[]>([]);
  const [textPreviewName, setTextPreviewName] = useState('');
  const [imagePreview, setImagePreview] = useState<{ ticketId: string; name: string }>();
  const imagePreviewName = imagePreview?.ticketId === id ? imagePreview.name : undefined;
  const [outcomeDialog, setOutcomeDialog] = useState<'close' | 'resolve' | 'edit'>();
  const [outcomeForm] = Form.useForm<{ resolution: string; human_conclusion_md?: string }>();
  const [fixModalOpen, setFixModalOpen] = useState(false);
  const [fixForm] = Form.useForm();
  const [relayModalOpen, setRelayModalOpen] = useState(false);
  const [relayForm] = Form.useForm();
  const [relayRequest, setRelayRequest] = useState<{ id: string; content: string }>();
  const [relayDelivery, setRelayDelivery] = useState<{ ticketId: string; deliveryId: string }>();
  const delivery = useQuery({
    queryKey: ['im-delivery', relayDelivery?.ticketId, relayDelivery?.deliveryId],
    queryFn: () => api.getIMDelivery(relayDelivery!.ticketId, relayDelivery!.deliveryId),
    enabled: Boolean(relayDelivery && relayDelivery.ticketId === id),
    refetchInterval: (query) => {
      const state = query.state.data?.state;
      return !state || state === 'pending' || state === 'sending' ? 1000 : false;
    },
  });

  const { data: ticket } = useQuery({
    queryKey: ['ticket', id],
    queryFn: () => api.getTicket(id),
    enabled: !!id,
  });
  const { data: imDeliveries } = useQuery({
    queryKey: ['ticket-im-deliveries', id],
    queryFn: () => api.listIMDeliveries(id),
    enabled: Boolean(ticket?.source_account_id && (ticket.status === 'answered' || ticket.status === 'waiting_info')),
    refetchInterval: 5000,
  });
  const customerDelivery = imDeliveries?.items.find((item) => item.kind === ticket?.status);
  const { data: timeline } = useQuery({
    queryKey: ['ticket-timeline', id],
    queryFn: () => api.listTicketTimeline(id),
    enabled: !!id,
  });
  const { data: runs } = useQuery({
    queryKey: ['ticket-runs', id],
    queryFn: () => api.listAgentRuns(id),
    enabled: !!id,
  });
  const { data: assistFileList, error: assistFileError, isLoading: assistFilesLoading } = useQuery({
    queryKey: ['ticket-tech-assist-files', id],
    queryFn: () => api.listTechAssistFiles(id),
    enabled: !!id,
  });
  // Attachments the retention cleanup deleted. The list keeps their names, marked as expired.
  const expiredFiles = useMemo(
    () => (assistFileList?.items ?? []).filter((file) => file.preview === 'expired').map((file) => file.name),
    [assistFileList],
  );
  const textPreviewFile = assistFileList?.items.find((file) => file.name === textPreviewName && file.preview === 'text');
  const textPreview = useQuery({
    queryKey: ['ticket-tech-assist-text', id, textPreviewName],
    queryFn: () => api.readTechAssistText(id, textPreviewName),
    enabled: !!id && !!textPreviewFile,
  });

  const latestRun = runs?.items?.[0];
  const latestRunId = latestRun?.id ?? '';
  const [selectedRunId, setSelectedRunId] = useState('');
  const activeRunId = selectedRunId && runs?.items?.some((r) => r.id === selectedRunId) ? selectedRunId : latestRunId;
  const { data: runEvents, isLoading: runEventsLoading } = useQuery({
    queryKey: ['agent-events', activeRunId],
    queryFn: () => api.listAgentEvents(activeRunId),
    enabled: !!activeRunId,
  });
  const [liveEvents, setLiveEvents] = useState<AgentEvent[]>([]);

  useEffect(() => {
    setLiveEvents([]);
    if (!activeRunId || activeRunId !== latestRunId || latestRun?.status !== 'running') return;
    const es = new EventSource(`/api/v1/agent-runs/${activeRunId}/stream`, { withCredentials: true });
    function onEvent(e: MessageEvent<string>) {
      try {
        const parsed = JSON.parse(e.data) as AgentEvent;
        setLiveEvents((prev) => (prev.some((x) => x.id === parsed.id) ? prev : [...prev, parsed]));
      } catch {
        // ignore malformed heartbeat
      }
    }
    for (const type of ['llm_request', 'llm_response', 'tool_call', 'tool_result', 'compaction', 'inbox_message', 'error']) {
      es.addEventListener(type, onEvent as EventListener);
    }
    return () => es.close();
  }, [activeRunId, latestRunId, latestRun?.status]);

  const displayedEvents = activeRunId === latestRunId && liveEvents.length > 0 ? liveEvents : (runEvents?.items ?? []);

  const refreshAll = () => {
    qc.invalidateQueries({ queryKey: ['ticket', id] });
    qc.invalidateQueries({ queryKey: ['ticket-timeline', id] });
    qc.invalidateQueries({ queryKey: ['ticket-runs', id] });
    qc.invalidateQueries({ queryKey: ['ticket-model-usage', id] });
    qc.invalidateQueries({ queryKey: ['ticket-tech-assist-files', id] });
    qc.invalidateQueries({ queryKey: ['ticket-tech-assist-text', id] });
    qc.invalidateQueries({ queryKey: ['ticket-duplicates', id] });
    qc.invalidateQueries({ queryKey: ['ticket-assist-deliveries', id] });
    qc.invalidateQueries({ queryKey: ['ticket-im-deliveries', id] });
    qc.invalidateQueries({ queryKey: ['tickets'] });
  };

  const actionMut = useMutation({
    mutationFn: ({ action, reason, outcome }: {
      action: string; reason?: string; outcome?: { resolution: string; human_conclusion_md?: string };
    }) => {
      if (action === 'takeover') {
        return postExplicitAction(id, action, reason, {
          assist_request_id: ticket?.active_assist_id,
          expected_revision: ticket?.revision ?? 0,
        });
      }
      return api.ticketAction(id, action, reason, outcome);
    },
    onSuccess: (updated, variables) => {
      qc.setQueryData(['ticket', id], updated);
      if (variables.action === 'close' || variables.action === 'mark_resolved') setOutcomeDialog(undefined);
      message.success(variables.action === 'return_to_ai' ? '已交回智能体继续处理' : '工单状态已更新');
      refreshAll();
    },
    onError: (e: Error) => message.error(e.message),
  });

  const outcomeMut = useMutation({
    mutationFn: (content: string) => api.saveHumanConclusion(id, content),
    onSuccess: (updated) => {
      qc.setQueryData(['ticket', id], updated);
      setOutcomeDialog(undefined);
      message.success('已保存人工结论');
      refreshAll();
    },
    onError: (e: Error) => message.error(e.message),
  });

  const assistMut = useMutation({
    mutationFn: (resume: boolean) => {
      const rawFiles: File[] = assistFiles.flatMap<File>((f) => f.originFileObj ? [f.originFileObj] : f instanceof File ? [f] : []);
      if (resume && ticket?.active_assist_id) {
        return submitExplicitTechAssist(id, assistText, rawFiles, {
          assist_request_id: ticket.active_assist_id,
          expected_revision: ticket.revision ?? 0,
        });
      }
      return submitSupplement(id, assistText, rawFiles);
    },
    onSuccess: (res) => {
      qc.setQueryData(['ticket', id], res.ticket);
      message.success(res.message || '已收到补充材料');
      setAssistText('');
      setAssistFiles([]);
      refreshAll();
    },
    onError: (e: Error) => message.error(e.message),
  });

  const fixMut = useMutation({
    mutationFn: (vals: { fixed_version: string; fix_ref?: string; note_md?: string; notify_reporter?: boolean }) =>
      api.markFixed(id, vals),
    onSuccess: () => {
      message.success('已记录解决版本');
      setFixModalOpen(false);
      fixForm.resetFields();
      refreshAll();
    },
    onError: (e: Error) => message.error(e.message),
  });

  const relayMut = useMutation({
    mutationFn: (content: string) => {
      const requestId = relayRequest?.content === content ? relayRequest.id : newRequestId();
      setRelayRequest({ id: requestId, content });
      return api.relayTicketReply(id, content, requestId);
    },
    onSuccess: (result) => {
      setRelayRequest(undefined);
      setRelayDelivery({ ticketId: id, deliveryId: result.delivery_id });
      message.info('代发请求已受理');
      setRelayModalOpen(false);
      relayForm.resetFields();
      refreshAll();
    },
    onError: (e: Error) => message.error(e.message),
  });

  useEffect(() => {
    if (delivery.data?.state === 'sent') {
      qc.invalidateQueries({ queryKey: ['ticket-timeline', id] });
    }
  }, [delivery.data?.state, id, qc]);

  if (!ticket) return <Card loading />;

  const aiConclusion = ticket.ai_conclusion;
  const hasAIConclusion = Boolean(aiConclusion?.evidence?.length && (aiConclusion.summary?.trim() || aiConclusion.user_advice?.trim()));
  const answer = ticket.human_conclusion_md?.trim() || aiConclusion?.user_advice?.trim();
  const outcomeLabel = ticket.resolution ? resolutionLabel(ticket.resolution)
    : ticket.status === 'confirmed_issue' ? '已确认问题，待修复' : '';
  const showOutcomeDialog = (mode: 'close' | 'resolve' | 'edit') => {
    outcomeForm.setFieldsValue({ resolution: undefined, human_conclusion_md: ticket.human_conclusion_md ?? '' });
    setOutcomeDialog(mode);
  };

  const sourceTag = <TicketSourceTag source={ticket.source} />;

  const timelineItems = timeline?.items ?? [];
  const assistFilesItems = assistFileList?.items ?? [];
  const runItems = runs?.items ?? [];
  const fileCount = assistFilesItems.length;
  const collaborationPosts = timelineItems.filter((event) => ['tech_assist_replied', 'supplement_received'].includes(event.type));
  const canReturnToAgent = ticket.handling_mode === 'human' && (ticket.status === 'human_handling' || ticket.status === 'escalated');
  const latestHandoff = canReturnToAgent ? [...timelineItems].reverse().find((event) => event.type === 'agent_budget_exhausted') : undefined;

  // What the header offers for this ticket, in the order the wide layout lists the buttons.
  const headerActions = ([
    ticket.handling_mode === 'ai' && ticket.status !== 'closed'
      ? {
          key: 'takeover',
          label: '转为人工处理',
          icon: <StopOutlined />,
          danger: true,
          loading: actionMut.isPending,
          onClick: () => actionMut.mutate({ action: 'takeover', reason: '转为人工处理，停止自动回复' }),
        }
      : null,
    canReturnToAgent
      ? {
          key: 'return_to_ai',
          label: '智能体继续处理',
          icon: <RobotOutlined />,
          primary: true,
          loading: actionMut.isPending,
          disabled: assistMut.isPending,
          onClick: () => actionMut.mutate({ action: 'return_to_ai' }),
        }
      : null,
    (ticket.status === 'confirmed_issue' || ticket.status === 'human_handling')
      ? {
          key: 'mark_fixed',
          label: '标记已修复',
          icon: <CheckCircleOutlined />,
          primary: !canReturnToAgent,
          onClick: () => setFixModalOpen(true),
        }
      : null,
    ticket.source_account_id
      ? {
          key: 'relay',
          label: ticket.conversation_type === 'direct' ? '代发回复到单聊' : '代发回复到群聊',
          icon: <SendOutlined />,
          onClick: () => setRelayModalOpen(true),
        }
      : null,
    ticket.can_mark_resolved
      ? { key: 'mark_resolved', label: '标记已解决', icon: <CheckCircleOutlined />, primary: true, onClick: () => showOutcomeDialog('resolve') }
      : null,
    ticket.status !== 'closed'
      ? { key: 'close', label: '关闭工单', onClick: () => showOutcomeDialog('close') }
      : { key: 'reopen', label: '重开工单', onClick: () => actionMut.mutate({ action: 'reopen' }) },
    { key: 'export', label: '导出 Zip', icon: <DownloadOutlined />, href: `/api/v1/tickets/${ticket.id}/export` },
  ] as (TicketAction | null)[]).filter((action): action is TicketAction => action !== null);
  // The compact header keeps one action as a button and puts the rest in one menu: the primary
  // one where there is any, else the first, which is the one that changes who handles the ticket.
  const featuredAction = headerActions[Math.max(headerActions.findIndex((action) => action.primary), 0)];
  const menuActions = headerActions.filter((action) => action !== featuredAction);

  let latestWaitingInfo: { why?: string; questions: string[] } | null = null;
  for (let i = timelineItems.length - 1; i >= 0; i--) {
    const ev = timelineItems[i];
    if (ev.type === 'agent_report' && ev.payload && typeof ev.payload === 'object') {
      const p = ev.payload as { why?: unknown; questions?: unknown };
      const qs = Array.isArray(p.questions)
        ? p.questions.filter((q): q is string => typeof q === 'string' && q.trim() !== '')
        : [];
      if (qs.length > 0 || (typeof p.why === 'string' && p.why.trim() !== '')) {
        latestWaitingInfo = {
          why: typeof p.why === 'string' ? p.why.trim() : undefined,
          questions: qs,
        };
        break;
      }
    }
  }

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Card styles={{ body: { padding: '14px 20px' } }}>
        <div style={{ display: 'flex', alignItems: 'flex-start', justifyContent: 'space-between', gap: 16, flexWrap: 'wrap' }}>
          <div style={{ minWidth: 0 }}>
            <Typography.Title level={4} style={{ margin: 0 }}>
              {ticket.title}
            </Typography.Title>
            <Space wrap size={[6, 6]} style={{ marginTop: 8 }}>
              <Typography.Text strong style={{ color: '#4f46e5', fontSize: 15 }}>
                {ticket.number}
              </Typography.Text>
              <TicketStatusTag status={ticket.status} resolution={ticket.resolution} />
              <HandlingModeTag mode={ticket.handling_mode} />
              <IssueKindTag kind={ticket.issue_kind} />
              {compact && <PriorityTag priority={ticket.priority} />}
              {sourceTag}
            </Space>
            {/* The compact layout drops the attribute card, so who reported the ticket and when
                moves up here. */}
            {compact && (
              <div className="niuma-ticket-facts">
                <span className="niuma-ticket-fact">
                  <span className="niuma-ticket-fact__label">上报人</span>
                  {ticket.reporter_name || '-'}
                </span>
                <span className="niuma-ticket-fact">
                  <span className="niuma-ticket-fact__label">创建时间</span>
                  {formatShortTime(ticket.created_at)}
                </span>
                {!!ticket.assignee_name && (
                  <span className="niuma-ticket-fact">
                    <span className="niuma-ticket-fact__label">认领人</span>
                    {ticket.assignee_name}
                  </span>
                )}
                {!!ticket.fixed_version && (
                  <span className="niuma-ticket-fact">
                    <span className="niuma-ticket-fact__label">解决版本</span>
                    {ticket.fixed_version}
                  </span>
                )}
              </div>
            )}
          </div>
          {compact ? (
            <div className="niuma-ticket-actions">
              {actionButton(featuredAction)}
              {menuActions.length === 1 ? (
                actionButton(menuActions[0])
              ) : (
                <Dropdown
                  trigger={['click']}
                  menu={{
                    items: menuActions.map((action) => ({
                      key: action.key,
                      icon: action.icon,
                      label: action.href ? <a href={action.href}>{action.label}</a> : action.label,
                      danger: action.danger,
                      disabled: action.disabled,
                      onClick: action.href ? undefined : action.onClick,
                    })),
                  }}
                >
                  <Button icon={<DownOutlined />}>更多操作</Button>
                </Dropdown>
              )}
            </div>
          ) : (
            <Space wrap size={[8, 8]} style={{ marginLeft: 'auto', justifyContent: 'flex-end' }}>
              {headerActions.map(actionButton)}
            </Space>
          )}
        </div>
      </Card>

      {canReturnToAgent && (
        <Alert type="warning" showIcon message="当前工单由人工处理。协作补充会在恢复智能体处理时一并交给智能体。" />
      )}

      <Row gutter={[16, 16]} align="top">
        <Col xs={24} xl={16}>
          <Space direction="vertical" size={16} style={{ width: '100%' }}>
            <TicketPhenomenonPanel key={ticket.id} ticket={ticket} />
            {latestHandoff && <TicketHandoffCard event={latestHandoff} />}
            <Card title="给提问人的答复" extra={
              <Button type="link" onClick={() => showOutcomeDialog('edit')}>
                {ticket.human_conclusion_md ? '编辑人工结论' : '填写人工结论'}
              </Button>
            }>
              <Space direction="vertical" size={8} style={{ width: '100%' }}>
                {outcomeLabel && <Typography.Text strong>{outcomeLabel}</Typography.Text>}
                {ticket.fixed_version && <Typography.Text>修复版本 {ticket.fixed_version}</Typography.Text>}
                {answer ? (
                  <Typography.Paragraph style={{ margin: 0, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
                    {answer}
                  </Typography.Paragraph>
                ) : !ticket.fixed_version && ticket.resolution !== 'waiting_info_timeout' && (
                  <Typography.Text type="secondary">
                    {ticket.status === 'closed' ? '这张工单关闭时未记录结论。' : '暂无处理结论。'}
                  </Typography.Text>
                )}
              </Space>
            </Card>
            {ticket.status === 'waiting_info' && latestWaitingInfo && (
              <Card title="待补充信息">
                <Alert
                  type="warning"
                  showIcon
                  message="AI 排查需要以下补充信息"
                  description={
                    <Space direction="vertical" size={8} style={{ width: '100%', marginTop: 4 }}>
                      {latestWaitingInfo.questions.length > 0 && (
                        <ol style={{ paddingLeft: 20, margin: 0 }}>
                          {latestWaitingInfo.questions.map((q, idx) => (
                            <li key={idx} style={{ marginBottom: 4 }}>
                              {q}
                            </li>
                          ))}
                        </ol>
                      )}
                      {latestWaitingInfo.why && (
                        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                          说明：{latestWaitingInfo.why}
                        </Typography.Text>
                      )}
                    </Space>
                  }
                />
              </Card>
            )}
            {aiConclusion && (
              <Card title="排查结论与证据">
                {aiConclusion.summary && <Typography.Paragraph style={{ whiteSpace: 'pre-wrap' }}>{aiConclusion.summary}</Typography.Paragraph>}
                {aiConclusion.root_cause && aiConclusion.root_cause !== aiConclusion.summary && (
                  <Typography.Paragraph style={{ whiteSpace: 'pre-wrap' }}>{aiConclusion.root_cause}</Typography.Paragraph>
                )}
                {!!aiConclusion.unverified_gaps?.length && (
                  <>
                    <Typography.Text strong>待确认项</Typography.Text>
                    <ul>{aiConclusion.unverified_gaps.map((gap, idx) => <li key={idx}>{gap}</li>)}</ul>
                  </>
                )}
                {!!aiConclusion.evidence?.length && (
                  <Collapse defaultActiveKey={aiConclusion.evidence.length <= 3 ? ['evidence'] : []}
                    items={[{ key: 'evidence', label: `证据（${aiConclusion.evidence.length} 条）`, children: (
                      <ul style={{ paddingLeft: 18, marginTop: 6, marginBottom: 0 }}>
                        {aiConclusion.evidence.map((e, idx) => (
                          <li key={idx} style={{ marginBottom: 6 }}>
                            <Space wrap size={6}>
                              <Tag>{e.type}</Tag>
                              {e.repo && (
                                <Tag className="niuma-tag-wrap" color="default">
                                  {e.repo}/{e.path}:{e.lines}@{e.commit}
                                </Tag>
                              )}
                              {e.file_id && <Tag className="niuma-tag-wrap">file:{e.file_id} ({e.lines})</Tag>}
                            </Space>
                            {e.excerpt && (
                              <div style={{ color: 'var(--niuma-muted)', fontSize: 12, marginTop: 2 }}>{e.excerpt}</div>
                            )}
                          </li>
                        ))}
                      </ul>
                    ) }]} />
                )}
              </Card>
            )}
            {/* The phone layout keeps what moves the ticket on; the delivery log, the relations
                and the model usage stay on the wide one. */}
            {!compact && <TicketAssistDeliveryPanel ticket={ticket} />}

            <Card>
              <Tabs
                defaultActiveKey="assist"
                items={[
                  {
                    key: 'assist',
                    label: `协作与附件${fileCount > 0 ? ` (${fileCount})` : ''}`,
                    children: (
                      <Space direction="vertical" size={16} style={{ width: '100%' }}>
                        {ticket.status !== 'closed' && (
                          <div>
                            {ticket.tech_assist_prompt && (
                              <Alert
                                type="info"
                                showIcon
                                message="请补充以下信息"
                                description={ticket.tech_assist_prompt}
                                style={{ marginBottom: 12 }}
                              />
                            )}
                            <Input.TextArea
                              aria-label="补充说明"
                              value={assistText}
                              onChange={(event) => setAssistText(event.target.value)}
                              autoSize={{ minRows: 3, maxRows: 10 }}
                              placeholder="补充现象、排查进展或日志说明"
                            />
                            <div
                              style={{
                                marginTop: 12,
                                display: 'flex',
                                justifyContent: 'space-between',
                                alignItems: 'center',
                                gap: 10,
                                flexWrap: 'wrap',
                              }}
                            >
                              <Upload
                                multiple
                                beforeUpload={() => false}
                                fileList={assistFiles}
                                onChange={({ fileList }) => setAssistFiles(fileList)}
                              >
                                <Button icon={<UploadOutlined />}>上传日志、配置或截图</Button>
                              </Upload>
                              <Button
                                type="primary"
                                icon={<SendOutlined />}
                                loading={assistMut.isPending}
                                disabled={actionMut.isPending || (!assistText.trim() && assistFiles.length === 0)}
                                onClick={() => assistMut.mutate(false)}
                              >
                                提交补充
                              </Button>
                              {ticket.active_assist_id && (
                                <Button
                                  loading={assistMut.isPending}
                                  disabled={actionMut.isPending || (!assistText.trim() && assistFiles.length === 0)}
                                  onClick={() => assistMut.mutate(true)}
                                >
                                  补充并继续排查
                                </Button>
                              )}
                            </div>
                          </div>
                        )}

                        {collaborationPosts.length > 0 && (
                          <Space direction="vertical" size={8} style={{ width: '100%' }}>
                            {[...collaborationPosts].reverse().map((event) => {
                              const payload = event.payload as { user_name?: string; content_md?: string; files?: string[] } | undefined;
                              return (
                                <Card key={event.id} size="small">
                                  <Space direction="vertical" size={6} style={{ width: '100%' }}>
                                    <Space wrap>
                                      <Typography.Text strong>{payload?.user_name || event.actor.replace(/^human:/, '')}</Typography.Text>
                                      <Typography.Text type="secondary">{formatTimelineTime(event.created_at)}</Typography.Text>
                                    </Space>
                                    {payload?.content_md?.trim() && (
                                      <Typography.Text style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
                                        {payload.content_md}
                                      </Typography.Text>
                                    )}
                                    {!!payload?.files?.length && (
                                      <Space wrap>
                                        {payload.files.map((name, index) =>
                                          expiredFiles.includes(name) ? (
                                            <Tag key={`${name}-${index}`}>{attachmentDisplayName(name)}（已过期）</Tag>
                                          ) : (
                                            <Button key={`${name}-${index}`} size="small" icon={<DownloadOutlined />}
                                              href={api.techAssistFileURL(id, name)} download={attachmentDisplayName(name)}>
                                              {attachmentDisplayName(name)}
                                            </Button>
                                          ),
                                        )}
                                      </Space>
                                    )}
                                  </Space>
                                </Card>
                              );
                            })}
                          </Space>
                        )}

                        <div>
                          <Typography.Text strong style={{ display: 'block', marginBottom: 8 }}>
                            工单附件
                          </Typography.Text>
                          {assistFileError instanceof Error ? (
                            <Typography.Text type="danger">{assistFileError.message}</Typography.Text>
                          ) : assistFilesLoading ? (
                            <Typography.Text type="secondary">正在读取附件…</Typography.Text>
                          ) : fileCount === 0 ? (
                            <Typography.Text type="secondary">暂无工单附件</Typography.Text>
                          ) : (
                            <Space direction="vertical" size={12} style={{ width: '100%' }}>
                              {assistFilesItems.map((file) => (
                                <div
                                  key={file.name}
                                  style={{
                                    padding: 10,
                                    border: '1px solid var(--niuma-border)',
                                    borderRadius: 8,
                                    background: 'var(--niuma-surface-subtle)',
                                  }}
                                >
                                  <Space wrap>
                                    <Typography.Text style={{ wordBreak: 'break-all' }}>{attachmentDisplayName(file.name)}</Typography.Text>
                                    <Typography.Text type="secondary">{formatFileSize(file.size)}</Typography.Text>
                                    {file.preview === 'expired' && <Tag>已过期</Tag>}
                                    {file.preview === 'text' && (
                                      <Button
                                        size="small"
                                        onClick={() =>
                                          setTextPreviewName((current) => (current === file.name ? '' : file.name))
                                        }
                                      >
                                        {textPreviewName === file.name ? '收起' : '预览'}
                                      </Button>
                                    )}
                                    {file.preview === 'image' && (
                                      <Button
                                        size="small"
                                        aria-label={`预览图片 ${attachmentDisplayName(file.name)}`}
                                        onClick={() => setImagePreview({ ticketId: id, name: file.name })}
                                      >
                                        预览
                                      </Button>
                                    )}
                                    {file.preview !== 'expired' && (
                                      <Button
                                        size="small"
                                        icon={<DownloadOutlined />}
                                        href={api.techAssistFileURL(id, file.name)}
                                        download={file.name}
                                      >
                                        下载
                                      </Button>
                                    )}
                                  </Space>
                                  {file.name === textPreviewName && file.preview === 'text' && (
                                    textPreview.isFetching ? (
                                      <Typography.Text type="secondary">正在加载预览…</Typography.Text>
                                    ) : textPreview.error instanceof Error ? (
                                      <Typography.Text type="danger">{textPreview.error.message}</Typography.Text>
                                    ) : (
                                      <pre className="niuma-json-pre">{textPreview.data}</pre>
                                    )
                                  )}
                                </div>
                              ))}
                            </Space>
                          )}
                        </div>
                      </Space>
                    ),
                  },
                  {
                    key: 'timeline',
                    label: `工单时间线 (${timelineItems.length})`,
                    children:
                      timelineItems.length === 0 ? (
                        <Typography.Text type="secondary">暂无时间线记录</Typography.Text>
                      ) : (
                        <TicketTimeline events={timelineItems} projectId={ticket.project_id} expiredFiles={expiredFiles} />
                      ),
                  },
                  ...(!compact
                    ? [
                        {
                          key: 'runs',
                          label: (
                            <Space size={4}>
                              <RobotOutlined />
                              <span>执行记录 ({runItems.length})</span>
                            </Space>
                          ),
                          children: (
                            <AgentExecutionRecords
                              runs={runItems}
                              selectedRunId={activeRunId}
                              onSelectRun={setSelectedRunId}
                              events={displayedEvents}
                              loading={runEventsLoading}
                            />
                          ),
                        },
                      ]
                    : []),
                ]}
              />
            </Card>
          </Space>
        </Col>

        {!compact && (
          <Col xs={24} xl={8}>
            <Space direction="vertical" size={16} style={{ width: '100%' }}>
              <TicketRelationsPanel key={ticket.id} ticket={ticket} />
              <Card title="工单属性">
              <Descriptions column={1} size="small">
                <Descriptions.Item label="来源渠道">{sourceTag}</Descriptions.Item>
                <Descriptions.Item label="上报人">{ticket.reporter_name || '-'}</Descriptions.Item>
                {ticket.participants && ticket.participants.length > 0 && (
                  <Descriptions.Item label="相关讨论人">
                    <Space wrap size={4}>
                      {ticket.participants.map((p) => (
                        <Tag key={p.id} style={{ marginInlineEnd: 0 }}>
                          {p.name || p.id}
                        </Tag>
                      ))}
                    </Space>
                  </Descriptions.Item>
                )}
                <Descriptions.Item label="优先级">
                  <Space size={8}>
                    <PriorityTag priority={ticket.priority} />
                    <Typography.Text type="secondary">
                      {priorityLevel(ticket.priority).name}：{priorityLevel(ticket.priority).rule}
                    </Typography.Text>
                  </Space>
                </Descriptions.Item>
                <Descriptions.Item label="分类">{ticket.category}</Descriptions.Item>
                <Descriptions.Item label="认领人">{ticket.assignee_name || '-'}</Descriptions.Item>
                <Descriptions.Item label="影响版本">{ticket.affected_version || '-'}</Descriptions.Item>
                <Descriptions.Item label="解决版本">{ticket.fixed_version || '-'}</Descriptions.Item>
                <Descriptions.Item label="修复说明">{ticket.fix_ref || '-'}</Descriptions.Item>
              </Descriptions>
              {ticket.repo_snapshots && ticket.repo_snapshots.length > 0 && (
                <>
                  <Divider style={{ margin: '12px 0' }} />
                  <Typography.Text strong style={{ display: 'block', marginBottom: 8 }}>
                    建单时的代码版本
                  </Typography.Text>
                  <Space direction="vertical" size={6} style={{ width: '100%' }}>
                    {ticket.repo_snapshots.map((s, i) => (
                      <Tag key={i} className="niuma-tag-wrap" style={{ marginInlineEnd: 0 }}>
                        {s.repo_name} ({s.branch}@{s.commit_sha})
                      </Tag>
                    ))}
                  </Space>
                </>
              )}
              </Card>
              <Card title="模型消耗">
                <ModelUsagePanel ticketId={id} />
              </Card>
            </Space>
          </Col>
        )}
      </Row>

      <Image
        alt={imagePreviewName ? attachmentDisplayName(imagePreviewName) : undefined}
        wrapperStyle={{ display: 'none' }}
        preview={{
          visible: !!imagePreviewName,
          src: imagePreviewName ? api.techAssistFileURL(id, imagePreviewName) : undefined,
          onVisibleChange: (visible) => {
            if (!visible) setImagePreview(undefined);
          },
        }}
      />

      <Modal
        title={outcomeDialog === 'close' ? '记录处理结果并关闭' : outcomeDialog === 'resolve' ? '标记已解决' : '人工结论'}
        open={!!outcomeDialog}
        forceRender
        onCancel={() => setOutcomeDialog(undefined)}
        onOk={() => outcomeForm.submit()}
        okText={outcomeDialog === 'close' ? '保存并关闭' : outcomeDialog === 'resolve' ? '确认已解决' : '保存结论'}
        confirmLoading={actionMut.isPending || outcomeMut.isPending}
      >
        <Form form={outcomeForm} layout="vertical" preserve={false} onFinish={(outcome) => {
          if (outcomeDialog === 'close') {
            actionMut.mutate({ action: 'close', outcome });
          } else if (outcomeDialog === 'resolve') {
            actionMut.mutate({ action: 'mark_resolved', outcome: { resolution: 'resolved', human_conclusion_md: outcome.human_conclusion_md } });
          } else {
            outcomeMut.mutate(outcome.human_conclusion_md ?? '');
          }
        }}>
          {outcomeDialog === 'close' && (
            <Form.Item name="resolution" label="处理结果" rules={[{ required: true, message: '请选择处理结果' }]}>
              <Select options={closeOutcomes} placeholder="请选择处理结果" />
            </Form.Item>
          )}
          <Form.Item name="human_conclusion_md" label="处理结论" rules={[
            {
              validator: (_, value?: string) => {
                if (value?.trim() || (outcomeDialog === 'resolve' && hasAIConclusion)) {
                  return Promise.resolve();
                }
                return Promise.reject(new Error('请填写处理结论，说明结果和原因'));
              },
            },
          ]}>
            <Input.TextArea rows={4} placeholder="记录怎么处理、验证结果，或未解决的原因" />
          </Form.Item>
          {outcomeDialog === 'resolve' && (
            <Typography.Text type="secondary">
              {ticket.status === 'closed' ? '保存后将更正已关闭工单的处理结果。' : '确认后以已解决结案。'}
              {hasAIConclusion && '可以沿用已有的 AI 结论。'}
            </Typography.Text>
          )}
        </Form>
      </Modal>

      <Modal
        title="标记已修复"
        open={fixModalOpen}
        onCancel={() => setFixModalOpen(false)}
        onOk={() => fixForm.submit()}
        confirmLoading={fixMut.isPending}
      >
        <Form form={fixForm} layout="vertical" onFinish={(v) => fixMut.mutate(v)}>
          <Form.Item name="fixed_version" label="解决版本" rules={[{ required: true, message: '请填写解决版本，例如 v2.4.1' }]}>
            <Input placeholder="例如 v2.4.1" />
          </Form.Item>
          <Form.Item name="fix_ref" label="修复记录（可选）">
            <Input placeholder="例如提交号或发布单号" />
          </Form.Item>
          <Form.Item name="note_md" label="修复说明（记入知识库）">
            <CodeEditor placeholder="说明原因和修复内容" />
          </Form.Item>
          <Form.Item name="notify_reporter" valuePropName="checked" initialValue={false}>
            <Checkbox>通过项目通知渠道发送修复通知（Webhook / 邮箱）</Checkbox>
          </Form.Item>
        </Form>
      </Modal>

      {(customerDelivery?.state === 'failed' || customerDelivery?.state === 'unknown') && (
        <Alert
          showIcon
          type="warning"
          message={customerDelivery.state === 'failed' ? '机器人消息发送失败' : '机器人消息发送结果未知'}
          description="工单会保留。请核对机器人状态及原会话的消息记录。"
        />
      )}
      {relayDelivery?.ticketId === id && (
        <Alert
          showIcon
          type={delivery.data?.state === 'sent' ? 'success' : delivery.data?.state === 'failed' || delivery.data?.state === 'unknown' ? 'warning' : 'info'}
          message={delivery.isError ? '无法读取代发状态' : {
            pending: '代发等待发送',
            sending: '代发发送中',
            sent: '代发已发送',
            failed: '代发失败',
            unknown: '代发结果未知，请在原会话确认后再回复',
            cancelled: '代发已取消',
          }[delivery.data?.state ?? 'pending']}
        />
      )}
      <Modal
        title={ticket.conversation_type === 'direct' ? '代发回复到单聊' : '代发回复到群聊'}
        open={relayModalOpen}
        onCancel={() => setRelayModalOpen(false)}
        onOk={() => relayForm.submit()}
        confirmLoading={relayMut.isPending}
      >
        <Form form={relayForm} layout="vertical" onFinish={(v: { content: string }) => relayMut.mutate(v.content)}>
          <Form.Item
            name="content"
            label="回复内容"
            rules={[{ required: true, message: ticket.conversation_type === 'direct' ? '请输入要代发给提问人单聊的内容' : '请输入要代发到群聊的内容' }]}
          >
            <Input.TextArea
              rows={4}
              placeholder={ticket.conversation_type === 'direct' ? '面向提问人的单聊回复或处理进展' : '面向群内提问人的说明或处理进展'}
            />
          </Form.Item>
        </Form>
      </Modal>
    </Space>
  );
}
