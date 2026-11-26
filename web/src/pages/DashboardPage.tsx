import {
  BugOutlined,
  CheckCircleOutlined,
  CustomerServiceOutlined,
  RobotOutlined,
  RightOutlined,
} from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { Button, Card, Col, List, Row, Space, Tag, Typography } from 'antd';
import { useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import { HandlingModeTag, IssueKindTag, TicketStatusTag } from '../components/TicketBadges';
import type { Ticket } from '../types/domain';

function renderSourceBadge(t: Ticket) {
  if (t.source_channel === 'dingtalk' || (!!t.conversation_id && t.source_channel !== 'web')) {
    return t.conversation_type === 'direct' ? (
      <Tag color="purple" style={{ marginInlineEnd: 0 }}>钉钉单聊</Tag>
    ) : (
      <Tag color="blue" style={{ marginInlineEnd: 0 }}>钉钉群聊</Tag>
    );
  }
  return <Tag style={{ marginInlineEnd: 0 }}>Web</Tag>;
}

export function DashboardPage() {
  const navigate = useNavigate();
  const { data } = useQuery({ queryKey: ['tickets', 'all'], queryFn: () => api.listTickets() });
  const tickets = data?.items ?? [];

  const techAssist = tickets.filter((t) => t.status === 'waiting_tech_assist');
  const confirmedBugs = tickets.filter((t) => t.status === 'confirmed_issue');
  const humanTickets = tickets.filter((t) => t.handling_mode === 'human' && t.status !== 'closed');
  const aiActive = tickets.filter((t) => t.status === 'investigating' || t.status === 'waiting_info');

  const kpis = [
    {
      label: '待技术协助',
      value: techAssist.length,
      accent: '#7c3aed',
      bg: '#f5f3ff',
      icon: <CustomerServiceOutlined />,
      to: '/tickets?status=waiting_tech_assist',
    },
    {
      label: '已确认缺陷 / 待修复',
      value: confirmedBugs.length,
      accent: '#ea580c',
      bg: '#fff7ed',
      icon: <BugOutlined />,
      to: '/tickets?status=confirmed_issue',
    },
    {
      label: '人工处理中',
      value: humanTickets.length,
      accent: '#e11d48',
      bg: '#fff1f2',
      icon: <CheckCircleOutlined />,
      to: '/tickets?status=human_handling',
    },
    {
      label: 'AI 排查中',
      value: aiActive.length,
      accent: '#4f46e5',
      bg: '#eef2ff',
      icon: <RobotOutlined />,
      to: '/tickets?status=investigating',
    },
  ];

  return (
    <Space direction="vertical" size={18} style={{ width: '100%' }}>
      <div
        style={{
          display: 'flex',
          justifyContent: 'space-between',
          alignItems: 'center',
          gap: 12,
          flexWrap: 'wrap',
        }}
      >
        <div>
          <Typography.Title level={4} style={{ margin: 0, letterSpacing: '-0.01em' }}>
            支持概览
          </Typography.Title>
          <Typography.Text type="secondary" style={{ fontSize: 13 }}>
            实时关注待协助工单、缺陷进度与多通道接入动态
          </Typography.Text>
        </div>
        <Button onClick={() => navigate('/tickets')} icon={<RightOutlined />} iconPosition="end">
          查看全部工单
        </Button>
      </div>

      <Row gutter={[16, 16]}>
        {kpis.map((item) => (
          <Col key={item.label} xs={12} md={6}>
            <Card
              hoverable
              onClick={() => navigate(item.to)}
              className="mendora-kpi-accent mendora-card-hover"
              style={{ ['--kpi-accent' as string]: item.accent, height: '100%' }}
              styles={{ body: { padding: '16px 18px' } }}
            >
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', gap: 8 }}>
                <div>
                  <div style={{ fontSize: 13, color: 'var(--mendora-muted)', fontWeight: 500 }}>{item.label}</div>
                  <div
                    style={{
                      fontSize: 28,
                      fontWeight: 700,
                      color: item.accent,
                      marginTop: 6,
                      lineHeight: 1.15,
                      fontVariantNumeric: 'tabular-nums',
                    }}
                  >
                    {item.value}
                  </div>
                </div>
                <div
                  style={{
                    width: 36,
                    height: 36,
                    borderRadius: 10,
                    background: item.bg,
                    color: item.accent,
                    display: 'grid',
                    placeItems: 'center',
                    fontSize: 17,
                    flexShrink: 0,
                  }}
                >
                  {item.icon}
                </div>
              </div>
            </Card>
          </Col>
        ))}
      </Row>

      <Row gutter={[16, 16]} align="stretch">
        <Col xs={24} lg={12}>
          <Card
            title="待我协助"
            extra={
              <Tag color={techAssist.length > 0 ? 'purple' : 'default'}>
                {techAssist.length} 条待处理
              </Tag>
            }
            style={{ height: '100%' }}
          >
            <List
              dataSource={techAssist}
              locale={{ emptyText: '暂无待技术协助的工单' }}
              renderItem={(t) => (
                <List.Item
                  className="mendora-list-item"
                  style={{ cursor: 'pointer' }}
                  onClick={() => navigate(`/tickets/${t.id}`)}
                >
                  <List.Item.Meta
                    title={
                      <Space wrap size={6}>
                        <Typography.Text strong style={{ color: '#4f46e5' }}>
                          {t.number}
                        </Typography.Text>
                        <Typography.Text strong>{t.title}</Typography.Text>
                        {renderSourceBadge(t)}
                      </Space>
                    }
                    description={
                      <Typography.Paragraph type="secondary" ellipsis={{ rows: 2 }} style={{ marginBottom: 0, marginTop: 4 }}>
                        {t.tech_assist_prompt || t.summary}
                      </Typography.Paragraph>
                    }
                  />
                </List.Item>
              )}
            />
          </Card>
        </Col>

        <Col xs={24} lg={12}>
          <Card
            title="近期工单"
            extra={
              <Button type="link" size="small" onClick={() => navigate('/tickets')} style={{ paddingInline: 0 }}>
                全部
              </Button>
            }
            style={{ height: '100%' }}
          >
            <List
              dataSource={tickets.slice(0, 6)}
              locale={{ emptyText: '暂无工单' }}
              renderItem={(t) => (
                <List.Item
                  className="mendora-list-item"
                  style={{ cursor: 'pointer' }}
                  onClick={() => navigate(`/tickets/${t.id}`)}
                >
                  <List.Item.Meta
                    title={
                      <Space wrap size={6}>
                        <Typography.Text strong style={{ color: '#4f46e5' }}>
                          {t.number}
                        </Typography.Text>
                        <Typography.Text strong>{t.title}</Typography.Text>
                        <TicketStatusTag status={t.status} />
                        <HandlingModeTag mode={t.handling_mode} />
                        <IssueKindTag kind={t.issue_kind} />
                      </Space>
                    }
                    description={
                      <Space wrap size={8} style={{ marginTop: 4, fontSize: 12 }}>
                        {renderSourceBadge(t)}
                        <Typography.Text type="secondary" style={{ fontSize: 12 }}>
                          上报人：{t.reporter_name || '未知'} · 优先级：{t.priority}
                        </Typography.Text>
                      </Space>
                    }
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
