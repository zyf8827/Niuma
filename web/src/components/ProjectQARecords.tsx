import { useQuery } from '@tanstack/react-query';
import { Alert, Button, Card, Space, Table, Tag, Typography } from 'antd';
import { useState } from 'react';
import { Link } from 'react-router-dom';
import { api } from '../api/client';
import type { QARecord } from '../types/domain';

const statusLabels: Record<QARecord['status'], string> = {
  running: '问答中',
  answered: '可答复',
  clarify: '待补充',
  no_answer: '无可靠答案',
  needs_ticket: '需要排查',
};

export function ProjectQARecords({ projectId, active }: { projectId: string; active: boolean }) {
  const [page, setPage] = useState(1);
  const { data, isFetching, isError, refetch } = useQuery({
    queryKey: ['qa-records', projectId, page],
    queryFn: () => api.listQARecords(projectId, page),
    enabled: active && !!projectId,
    refetchInterval: active ? 15000 : false,
  });

  return (
    <Space direction="vertical" size="middle" style={{ width: '100%' }}>
      {isError && (
        <Alert
          type="error"
          message="无法加载问答记录"
          action={<Button size="small" onClick={() => refetch()}>重试</Button>}
        />
      )}
      <Card size="small" className="mendora-table-card" styles={{ body: { padding: 0 } }}>
        <Table<QARecord>
          size="small"
          rowKey="id"
          pagination={false}
          scroll={{ x: 860 }}
          loading={isFetching && !data}
          dataSource={data?.items ?? []}
          locale={{ emptyText: '暂无问答记录' }}
          columns={[
            {
              title: '输入问题',
              dataIndex: 'question',
              width: '33%',
              render: (question: string) => (
                <Typography.Paragraph ellipsis={{ rows: 2, expandable: true, symbol: '展开' }}>
                  {question || '无文字说明'}
                </Typography.Paragraph>
              ),
            },
            {
              title: '结论',
              width: '32%',
              render: (_, record) => (
                <>
                  <Tag>{statusLabels[record.status]}</Tag>
                  {record.conclusion && (
                    <Typography.Paragraph ellipsis={{ rows: 2, expandable: true, symbol: '展开' }}>
                      {record.conclusion}
                    </Typography.Paragraph>
                  )}
                </>
              ),
            },
            {
              title: '转工单',
              width: 130,
              render: (_, record) => record.ticket_id
                ? <Link to={`/tickets/${record.ticket_id}`}>{record.ticket_number}</Link>
                : record.transfer_failed ? <Tag color="error">转工单失败</Tag> : '未转工单',
            },
            {
              title: '模型 Token',
              width: 175,
              render: (_, record) => (
                <Space direction="vertical" size={0}>
                  <span>合计 {(record.tokens_in + record.tokens_out).toLocaleString()}</span>
                  <Typography.Text type="secondary">输入 {record.tokens_in.toLocaleString()} / 输出 {record.tokens_out.toLocaleString()}</Typography.Text>
                  {!!record.cached_tokens_in && <Typography.Text type="secondary">其中缓存 {record.cached_tokens_in.toLocaleString()}</Typography.Text>}
                </Space>
              ),
            },
          ]}
        />
      </Card>
      {(page > 1 || data?.has_more) && (
        <Space>
          <Button disabled={page <= 1} onClick={() => setPage(page - 1)}>上一页</Button>
          <Typography.Text>第 {page} 页</Typography.Text>
          <Button disabled={!data?.has_more} onClick={() => setPage(page + 1)}>下一页</Button>
        </Space>
      )}
    </Space>
  );
}
