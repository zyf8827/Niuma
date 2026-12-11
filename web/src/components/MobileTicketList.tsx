import { MoreOutlined } from '@ant-design/icons';
import { Button, Dropdown, Empty, Pagination, Spin, Typography, type MenuProps } from 'antd';
import type { KeyboardEvent } from 'react';
import type { Ticket } from '../types/domain';
import { formatTicketTime } from '../utils/ticketHelpers';
import { HandlingModeTag, PriorityTag, TicketStatusTag } from './TicketBadges';

const platforms: Record<string, string> = { web: 'Web', dingtalk: '钉钉', feishu: '飞书', wecom: '企业微信' };

// The platform and who or where the ticket came from. The bot repeats on every ticket of a
// project, so it stays out.
function shortSource(ticket: Ticket): string {
  const conversation = ticket.source?.conversation_name?.trim();
  const reporter = ticket.reporter_name?.trim();
  return [
    ticket.source ? (platforms[ticket.source.platform] ?? ticket.source.platform) : undefined,
    conversation,
    reporter !== conversation ? reporter : undefined,
  ]
    .filter(Boolean)
    .join(' · ');
}

// The table's row menu greys out what the ticket's state rules out; the phone menu leaves it out.
function availableItems(items: MenuProps['items']): NonNullable<MenuProps['items']> {
  return (items ?? []).filter((item) => item && item.type !== 'divider' && !('disabled' in item && item.disabled));
}

interface MobileTicketListProps {
  tickets: Ticket[];
  loading?: boolean;
  page: number;
  pageSize: number;
  onPageChange: (page: number) => void;
  onOpen: (ticket: Ticket) => void;
  menuItems: (ticket: Ticket) => MenuProps['items'];
}

// The ticket list of a project at phone width: one card per ticket with what triage needs, the
// status changes behind one menu, and a tap opening the ticket page instead of the side preview.
export function MobileTicketList({
  tickets,
  loading = false,
  page,
  pageSize,
  onPageChange,
  onOpen,
  menuItems,
}: MobileTicketListProps) {
  if (loading && tickets.length === 0) {
    return (
      <div className="niuma-mticket-list__state">
        <Spin />
      </div>
    );
  }
  if (tickets.length === 0) {
    return <Empty className="niuma-mticket-list__state" image={Empty.PRESENTED_IMAGE_SIMPLE} description="没有符合条件的工单" />;
  }

  const onKeyOpen = (ticket: Ticket) => (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key === 'Enter' || event.key === ' ') {
      event.preventDefault();
      onOpen(ticket);
    }
  };

  return (
    <div>
      <div className="niuma-mticket-list">
        {tickets.slice((page - 1) * pageSize, page * pageSize).map((ticket) => {
          const items = availableItems(menuItems(ticket));
          return (
            <div
              key={ticket.id}
              className="niuma-mticket"
              role="button"
              tabIndex={0}
              aria-label={`打开工单 ${ticket.number}`}
              onClick={() => onOpen(ticket)}
              onKeyDown={onKeyOpen(ticket)}
            >
              <div className="niuma-mticket__top">
                <span className="niuma-mticket__number">{ticket.number}</span>
                <TicketStatusTag status={ticket.status} resolution={ticket.resolution} />
                <PriorityTag priority={ticket.priority} />
                {/* 「人工处理中」和「已转人工」已经说明了由谁在处理。 */}
                {ticket.handling_mode === 'human' && !['human_handling', 'escalated'].includes(ticket.status) && (
                  <HandlingModeTag mode={ticket.handling_mode} />
                )}
                <span className="niuma-mticket__time">
                  {formatTicketTime(ticket.last_activity_at || ticket.updated_at || ticket.created_at, '')}
                </span>
              </div>
              <div className="niuma-mticket__title">{ticket.title}</div>
              <div className="niuma-mticket__meta">
                <span className="niuma-mticket__source">{shortSource(ticket)}</span>
                {items.length > 0 && (
                  <div
                    style={{ flex: 'none', marginLeft: 'auto' }}
                    onClick={(event) => event.stopPropagation()}
                    onKeyDown={(event) => event.stopPropagation()}
                  >
                    <Dropdown menu={{ items }} trigger={['click']} placement="bottomRight">
                      <Button
                        type="text"
                        size="small"
                        className="niuma-mticket__more"
                        aria-label={`${ticket.number} 的操作`}
                        icon={<MoreOutlined />}
                      />
                    </Dropdown>
                  </div>
                )}
              </div>
            </div>
          );
        })}
      </div>
      {tickets.length > pageSize && (
        <div className="niuma-mticket-list__pager">
          <Pagination
            simple
            size="small"
            total={tickets.length}
            pageSize={pageSize}
            current={page}
            onChange={onPageChange}
            showSizeChanger={false}
          />
        </div>
      )}
      {loading && tickets.length > 0 && (
        <Typography.Text className="niuma-mticket-list__refreshing" type="secondary">
          正在刷新…
        </Typography.Text>
      )}
    </div>
  );
}
