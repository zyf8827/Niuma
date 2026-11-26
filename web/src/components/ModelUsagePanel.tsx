import { useQuery } from '@tanstack/react-query';
import { Alert, Col, Empty, Row, Spin, Statistic, Table, Typography } from 'antd';
import { api } from '../api/client';
import type { ModelUsageReport, ModelUsageRow } from '../types/domain';

const roleLabel: Record<string, string> = {
  dispatcher: '调度 Agent',
  ticket: '工单 Agent',
  curator: '知识整理',
  memory_reflect: '记忆反思',
  kb_migrator: '知识库迁移',
};

function formatTokens(value: number) {
  return value.toLocaleString('zh-CN');
}

function rows(items: ModelUsageRow[] | undefined, labelOf: (key: string) => string) {
  return (items ?? []).map((row) => ({
    ...row,
    label: labelOf(row.key),
    total: row.tokens_in + row.tokens_out,
  }));
}

export function ModelUsagePanel({
  ticketId,
  showRoles,
  footnote,
}: {
  ticketId?: string;
  showRoles?: boolean;
  footnote: string;
}) {
  const query = useQuery({
    queryKey: ticketId ? ['ticket-model-usage', ticketId] : ['model-usage'],
    queryFn: () => (ticketId ? api.ticketModelUsage(ticketId) : api.modelUsage()),
    enabled: ticketId !== '',
  });

  if (query.isLoading) {
    return (
      <div style={{ display: 'grid', placeItems: 'center', minHeight: 120 }}>
        <Spin />
      </div>
    );
  }
  if (query.isError || !query.data) {
    return <Alert type="error" showIcon message={query.error instanceof Error ? query.error.message : '无法读取模型用量'} />;
  }
  return <ModelUsageBody report={query.data} showRoles={showRoles} footnote={footnote} />;
}

export function ModelUsageBody({
  report,
  showRoles,
  footnote,
}: {
  report: ModelUsageReport;
  showRoles?: boolean;
  footnote: string;
}) {
  const empty = report.totals.calls === 0 && report.totals.tokens_in === 0 && report.totals.tokens_out === 0;
  const columns = [
    { title: '调用次数', dataIndex: 'calls', width: 110, render: (value: number) => formatTokens(value) },
    { title: '输入 Token', dataIndex: 'tokens_in', width: 130, render: (value: number) => formatTokens(value) },
    { title: '输出 Token', dataIndex: 'tokens_out', width: 130, render: (value: number) => formatTokens(value) },
    { title: '合计', dataIndex: 'total', width: 120, render: (value: number) => formatTokens(value) },
  ];
  return (
    <div>
      <Row gutter={[12, 12]}>
        <Col xs={12} md={6}>
          <Statistic title="调用次数" value={report.totals.calls} />
        </Col>
        <Col xs={12} md={6}>
          <Statistic title="输入 Token" value={report.totals.tokens_in} />
        </Col>
        <Col xs={12} md={6}>
          <Statistic title="输出 Token" value={report.totals.tokens_out} />
        </Col>
        <Col xs={12} md={6}>
          <Statistic title="合计 Token" value={report.totals.tokens_in + report.totals.tokens_out} />
        </Col>
      </Row>
      {empty ? (
        <Empty style={{ marginTop: 24 }} description="还没有模型调用" />
      ) : (
        <>
          <Typography.Text strong style={{ display: 'block', margin: '16px 0 8px' }}>
            按模型
          </Typography.Text>
          <Table
            size="small"
            pagination={false}
            rowKey="key"
            dataSource={rows(report.models, (key) => key)}
            columns={[{ title: '模型', dataIndex: 'label', ellipsis: true }, ...columns]}
          />
          {showRoles ? (
            <>
              <Typography.Text strong style={{ display: 'block', margin: '16px 0 8px' }}>
                按 Agent
              </Typography.Text>
              <Table
                size="small"
                pagination={false}
                rowKey="key"
                dataSource={rows(report.roles, (key) => roleLabel[key] ?? key)}
                columns={[{ title: 'Agent', dataIndex: 'label' }, ...columns]}
              />
            </>
          ) : null}
        </>
      )}
      <Typography.Paragraph type="secondary" style={{ marginTop: 12, marginBottom: 0 }}>
        {footnote}
      </Typography.Paragraph>
    </div>
  );
}
