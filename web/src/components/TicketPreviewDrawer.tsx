import { CheckCircleOutlined, CloseOutlined, ExportOutlined, RobotOutlined, StopOutlined } from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { Alert, Button, Card, Descriptions, Space, Spin, Tooltip, Typography } from 'antd';
import { api } from '../api/client';
import type { Ticket } from '../types/domain';
import { normalizeModelText } from '../utils/normalizeText';
import { HandlingModeTag, PriorityTag, TicketSourceTag, TicketStatusTag } from './TicketBadges';
import { TicketTimeline } from './TicketTimeline';

export type TicketQuickAction = 'takeover' | 'return_to_ai' | 'reopen' | 'close' | 'mark_resolved';

interface TicketPreviewDrawerProps {
  ticketId: string | null;
  initialTicket?: Ticket;
  open: boolean;
  onClose: () => void;
  onOpenFullPage: (ticketId: string) => void;
  onQuickAction: (ticket: Ticket, action: TicketQuickAction) => void;
  actionPending?: boolean;
}

function formatDateTime(value?: string) {
  if (!value) return '-';
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return '-';
  return d.toLocaleString('zh-CN', {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  });
}

export function TicketPreviewDrawer({
  ticketId,
  initialTicket,
  open,
  onClose,
  onOpenFullPage,
  onQuickAction,
  actionPending = false,
}: TicketPreviewDrawerProps) {
  const { data: fetchedTicket, isLoading, isError, error } = useQuery({
    queryKey: ['ticket', ticketId],
    queryFn: () => api.getTicket(ticketId!),
    enabled: open && Boolean(ticketId),
    placeholderData: initialTicket,
  });

  const { data: timelineData, isLoading: timelineLoading } = useQuery({
    queryKey: ['ticket-timeline', ticketId],
    queryFn: () => api.listTicketTimeline(ticketId!),
    enabled: open && Boolean(ticketId),
  });

  if (!open || !ticketId) {
    return null;
  }

  const ticket = fetchedTicket ?? initialTicket;

  const canReturnToAgent =
    ticket?.handling_mode === 'human' &&
    (ticket.status === 'human_handling' || ticket.status === 'escalated');

  const canMarkResolved =
    ticket &&
    (ticket.can_mark_resolved ??
      (ticket.status !== 'confirmed_issue' &&
        (ticket.status !== 'closed' ||
          ['', 'manual', 'auto_closed', 'unresolved', 'waiting_info_timeout'].includes(ticket.resolution ?? ''))));

  const answerText = normalizeModelText(
    ticket?.human_conclusion_md ||
      ticket?.ai_conclusion?.user_advice ||
      ticket?.ai_conclusion?.summary ||
      '',
  );

  const summaryText = normalizeModelText(
    ticket?.summary ||
      ticket?.symptom_text ||
      ticket?.ai_conclusion?.problem_phenomenon ||
      '',
  );

  const rootCauseText = normalizeModelText(ticket?.ai_conclusion?.root_cause);
  const conclusionSummaryText = normalizeModelText(ticket?.ai_conclusion?.summary);

  return (
    <aside className="niuma-ticket-split__preview" aria-label="工单详情预览">
      <div className="niuma-ticket-preview__header">
        <div style={{ minWidth: 0, flex: 1 }}>
          {ticket ? (
            <div style={{ display: 'flex', flexDirection: 'column', gap: 2 }}>
              <Typography.Text strong style={{ color: '#4f46e5', fontSize: 13 }}>
                {ticket.number}
              </Typography.Text>
              <Typography.Text strong style={{ fontSize: 15, lineHeight: 1.4, overflowWrap: 'anywhere' }}>
                {ticket.title}
              </Typography.Text>
            </div>
          ) : (
            <Typography.Text strong style={{ fontSize: 15 }}>
              工单预览
            </Typography.Text>
          )}
        </div>
        <Space size={6} style={{ flexShrink: 0 }}>
          <Button
            type="primary"
            size="small"
            icon={<ExportOutlined />}
            onClick={() => onOpenFullPage(ticketId)}
          >
            进入详情页
          </Button>
          <Tooltip title="关闭预览">
            <Button
              type="text"
              size="small"
              aria-label="关闭预览"
              className="niuma-row-action-btn"
              icon={<CloseOutlined />}
              onClick={onClose}
            />
          </Tooltip>
        </Space>
      </div>

      <div className="niuma-ticket-preview__body">
        {!ticket && isLoading ? (
          <div style={{ display: 'grid', placeItems: 'center', minHeight: 240 }}>
            <Spin />
          </div>
        ) : !ticket && isError ? (
          <Alert
            type="error"
            showIcon
            message={error instanceof Error ? error.message : '无法读取工单详情'}
          />
        ) : !ticket ? (
          <Alert type="error" showIcon message="无法读取工单详情" />
        ) : (
          <Space direction="vertical" size={16} style={{ width: '100%' }}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: 8 }}>
              <Space size={[6, 6]} wrap>
                <TicketStatusTag status={ticket.status} resolution={ticket.resolution} />
                <HandlingModeTag mode={ticket.handling_mode} />
                <PriorityTag priority={ticket.priority} />
                <TicketSourceTag source={ticket.source} />
              </Space>

              <Space size={6} wrap>
                {ticket.handling_mode === 'ai' && ticket.status !== 'closed' && (
                  <Button
                    size="small"
                    danger
                    icon={<StopOutlined />}
                    loading={actionPending}
                    onClick={() => onQuickAction(ticket, 'takeover')}
                  >
                    转为人工处理
                  </Button>
                )}
                {canReturnToAgent && (
                  <Button
                    size="small"
                    type="primary"
                    icon={<RobotOutlined />}
                    loading={actionPending}
                    onClick={() => onQuickAction(ticket, 'return_to_ai')}
                  >
                    智能体继续处理
                  </Button>
                )}
                {canMarkResolved && (
                  <Button
                    size="small"
                    type="primary"
                    icon={<CheckCircleOutlined />}
                    loading={actionPending}
                    onClick={() => onQuickAction(ticket, 'mark_resolved')}
                  >
                    标记已解决
                  </Button>
                )}
                {ticket.status !== 'closed' ? (
                  <Button
                    size="small"
                    loading={actionPending}
                    onClick={() => onQuickAction(ticket, 'close')}
                  >
                    关闭工单
                  </Button>
                ) : (
                  <Button
                    size="small"
                    loading={actionPending}
                    onClick={() => onQuickAction(ticket, 'reopen')}
                  >
                    重开工单
                  </Button>
                )}
              </Space>
            </div>

            <Descriptions size="small" column={2} bordered>
              <Descriptions.Item label="上报人">{ticket.reporter_name || '-'}</Descriptions.Item>
              <Descriptions.Item label="负责人">{ticket.assignee_name || '-'}</Descriptions.Item>
              <Descriptions.Item label="创建时间">{formatDateTime(ticket.created_at)}</Descriptions.Item>
              <Descriptions.Item label="最近活跃">{formatDateTime(ticket.last_activity_at || ticket.updated_at)}</Descriptions.Item>
            </Descriptions>

            <Card size="small" title="问题摘要">
              {summaryText ? (
                <Typography.Paragraph style={{ margin: 0, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
                  {summaryText}
                </Typography.Paragraph>
              ) : (
                <Typography.Text type="secondary">暂无摘要</Typography.Text>
              )}
            </Card>

            <Card size="small" title="处理结论 / 答复">
              <Space direction="vertical" size={8} style={{ width: '100%' }}>
                {ticket.fixed_version && (
                  <Typography.Text strong>修复版本：{ticket.fixed_version}</Typography.Text>
                )}
                {answerText ? (
                  <Typography.Paragraph style={{ margin: 0, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
                    {answerText}
                  </Typography.Paragraph>
                ) : (
                  <Typography.Text type="secondary">暂无处理结论</Typography.Text>
                )}
                {rootCauseText && rootCauseText !== conclusionSummaryText && (
                  <Typography.Paragraph
                    type="secondary"
                    style={{ margin: 0, whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', fontSize: 13 }}
                  >
                    根因分析：{rootCauseText}
                  </Typography.Paragraph>
                )}
              </Space>
            </Card>

            {timelineLoading && !timelineData ? (
              <Card size="small" title="事件时间线">
                <div style={{ display: 'flex', justifyContent: 'center', paddingBlock: 16 }}>
                  <Spin size="small" />
                </div>
              </Card>
            ) : (
              <TicketTimeline events={timelineData?.items ?? []} projectId={ticket.project_id} />
            )}
          </Space>
        )}
      </div>
    </aside>
  );
}
