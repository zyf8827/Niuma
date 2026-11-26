import { useQuery } from '@tanstack/react-query';
import { Card, Input, Space, Table, Tabs, Typography } from 'antd';
import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import { HandlingModeTag, IssueKindTag, TicketStatusTag } from '../components/TicketBadges';
import type { Ticket } from '../types/domain';

export function TicketsPage() {
  const navigate = useNavigate();
  const [status, setStatus] = useState<string>('');
  const [q, setQ] = useState('');

  const { data, isLoading } = useQuery({
    queryKey: ['tickets', status, q],
    queryFn: () => api.listTickets({ status: status || undefined, q: q || undefined }),
  });

  return (
    <Card
      title="工单中心"
      extra={
        <Input.Search
          placeholder="搜索工单号 / 标题 / 上报人"
          allowClear
          style={{ width: 280 }}
          onSearch={setQ}
        />
      }
    >
      <Tabs
        activeKey={status}
        onChange={setStatus}
        items={[
          { key: '', label: '全部' },
          { key: 'waiting_tech_assist', label: '待技术协助 (HITL)' },
          { key: 'confirmed_issue', label: '已确认缺陷' },
          { key: 'investigating', label: 'AI 排查中' },
          { key: 'human_handling', label: '人工接管' },
          { key: 'answered', label: '已答复' },
          { key: 'closed', label: '已关闭' },
        ]}
      />
      <Table<Ticket>
        rowKey="id"
        loading={isLoading}
        dataSource={data?.items ?? []}
        onRow={(record) => ({ onClick: () => navigate(`/tickets/${record.id}`), style: { cursor: 'pointer' } })}
        columns={[
          {
            title: '工单号',
            dataIndex: 'number',
            width: 110,
            render: (v: string) => <Typography.Text strong>{v}</Typography.Text>,
          },
          {
            title: '标题',
            dataIndex: 'title',
            render: (v: string, r) => (
              <Space>
                <span>{v}</span>
                <IssueKindTag kind={r.issue_kind} />
              </Space>
            ),
          },
          { title: '状态', dataIndex: 'status', width: 160, render: (v) => <TicketStatusTag status={v} /> },
          { title: '处理模式', dataIndex: 'handling_mode', width: 140, render: (v) => <HandlingModeTag mode={v} /> },
          { title: '优先级', dataIndex: 'priority', width: 80 },
          { title: '上报人', dataIndex: 'reporter_name', width: 140 },
          { title: '解决版本', dataIndex: 'fixed_version', width: 110, render: (v?: string) => v || '-' },
        ]}
      />
    </Card>
  );
}
