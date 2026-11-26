import { useQuery } from '@tanstack/react-query';
import { Card, Col, List, Row, Space, Statistic, Typography } from 'antd';
import { useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import { HandlingModeTag, IssueKindTag, TicketStatusTag } from '../components/TicketBadges';

export function DashboardPage() {
  const navigate = useNavigate();
  const { data } = useQuery({ queryKey: ['tickets', 'all'], queryFn: () => api.listTickets() });
  const tickets = data?.items ?? [];

  const techAssist = tickets.filter((t) => t.status === 'waiting_tech_assist');
  const confirmedBugs = tickets.filter((t) => t.status === 'confirmed_issue');
  const humanTickets = tickets.filter((t) => t.handling_mode === 'human' && t.status !== 'closed');
  const aiActive = tickets.filter((t) => t.status === 'investigating' || t.status === 'waiting_info');

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Row gutter={16}>
        <Col span={6}>
          <Card>
            <Statistic title="待技术协助 (HITL)" value={techAssist.length} valueStyle={{ color: '#722ed1' }} />
          </Card>
        </Col>
        <Col span={6}>
          <Card>
            <Statistic title="已确认缺陷 / 待修复" value={confirmedBugs.length} valueStyle={{ color: '#fa541c' }} />
          </Card>
        </Col>
        <Col span={6}>
          <Card>
            <Statistic title="人工接管中 (AI静默)" value={humanTickets.length} valueStyle={{ color: '#cf1322' }} />
          </Card>
        </Col>
        <Col span={6}>
          <Card>
            <Statistic title="AI 排查中" value={aiActive.length} valueStyle={{ color: '#1677ff' }} />
          </Card>
        </Col>
      </Row>

      <Row gutter={16}>
        <Col span={12}>
          <Card title="待我协助（Human-in-the-Loop · 提交后 AI 自动续查）">
            <List
              dataSource={techAssist}
              locale={{ emptyText: '暂无待技术协助的工单' }}
              renderItem={(t) => (
                <List.Item style={{ cursor: 'pointer' }} onClick={() => navigate(`/tickets/${t.id}`)}>
                  <List.Item.Meta
                    title={
                      <Space>
                        <Typography.Text strong>{t.number}</Typography.Text>
                        <span>{t.title}</span>
                      </Space>
                    }
                    description={t.tech_assist_prompt || t.summary}
                  />
                </List.Item>
              )}
            />
          </Card>
        </Col>
        <Col span={12}>
          <Card title="近期工单">
            <List
              dataSource={tickets.slice(0, 6)}
              renderItem={(t) => (
                <List.Item style={{ cursor: 'pointer' }} onClick={() => navigate(`/tickets/${t.id}`)}>
                  <List.Item.Meta
                    title={
                      <Space wrap>
                        <Typography.Text strong>{t.number}</Typography.Text>
                        <span>{t.title}</span>
                        <TicketStatusTag status={t.status} />
                        <HandlingModeTag mode={t.handling_mode} />
                        <IssueKindTag kind={t.issue_kind} />
                      </Space>
                    }
                    description={`上报人：${t.reporter_name || '未知'} · 优先级：${t.priority}`}
                  />
                </List.Item>
              )}
            />
          </Card>
        </Col>
      </Row>
    </Space>
  );
}
