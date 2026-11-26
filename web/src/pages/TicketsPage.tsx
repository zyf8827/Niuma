import { useQuery } from '@tanstack/react-query';
import { Card, Input, Space, Table, Tabs, Tag, Typography } from 'antd';
import { useEffect, useState } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { HandlingModeTag, IssueKindTag, TicketStatusTag } from '../components/TicketBadges';
import type { Ticket } from '../types/domain';

function renderSourceTag(t: Ticket) {
  if (t.source_channel === 'dingtalk' || (!!t.conversation_id && t.source_channel !== 'web')) {
    return t.conversation_type === 'direct' ? <Tag color="purple">钉钉单聊</Tag> : <Tag color="blue">钉钉群聊</Tag>;
  }
  return <Tag>Web</Tag>;
}

export function TicketsPage() {
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();
  const [status, setStatus] = useState<string>(searchParams.get('status') || '');
  const [q, setQ] = useState('');

  useEffect(() => {
    setStatus(searchParams.get('status') || '');
  }, [searchParams]);

  const handleStatusChange = (next: string) => {
    setStatus(next);
    if (next) {
      setSearchParams({ status: next }, { replace: true });
    } else {
      setSearchParams({}, { replace: true });
    }
  };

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
          style={{ width: '100%', maxWidth: 280 }}
          onSearch={setQ}
        />
      }
    >
      <Tabs
        activeKey={status}
        onChange={handleStatusChange}
        items={[
          { key: '', label: '全部' },
          { key: 'waiting_tech_assist', label: '待技术协助' },
          { key: 'confirmed_issue', label: '已确认缺陷' },
          { key: 'investigating', label: 'AI 排查中' },
          { key: 'human_handling', label: '人工处理' },
          { key: 'answered', label: '已答复' },
          { key: 'closed', label: '已关闭' },
        ]}
      />
      <Table<Ticket>
        rowKey="id"
        loading={isLoading}
        dataSource={data?.items ?? []}
        scroll={{ x: 'max-content' }}
        onRow={(record) => ({ onClick: () => navigate(`/tickets/${record.id}`), style: { cursor: 'pointer' } })}
        columns={[
          {
            title: '工单号',
            dataIndex: 'number',
            width: 110,
            render: (v: string) => (
              <Typography.Text strong style={{ color: '#4f46e5' }}>
                {v}
              </Typography.Text>
            ),
          },
          {
            title: '标题',
            dataIndex: 'title',
            render: (v: string, r) => (
              <Space wrap size={6}>
                <span>{v}</span>
                <IssueKindTag kind={r.issue_kind} />
              </Space>
            ),
          },
          { title: '状态', dataIndex: 'status', width: 130, render: (v) => <TicketStatusTag status={v} /> },
          { title: '来源', key: 'source_channel', width: 100, render: (_: unknown, r) => renderSourceTag(r) },
          { title: '处理模式', dataIndex: 'handling_mode', width: 115, render: (v) => <HandlingModeTag mode={v} /> },
          { title: '优先级', dataIndex: 'priority', width: 80 },
          { title: '上报人', dataIndex: 'reporter_name', width: 130, render: (v: string) => v || '-' },
          { title: '解决版本', dataIndex: 'fixed_version', width: 100, render: (v?: string) => v || '-' },
        ]}
      />
    </Card>
  );
}
