import { BookOutlined, CodeOutlined, PlusOutlined, ProfileOutlined, SettingOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Button, Card, Col, Empty, Form, Input, Modal, Row, Space, Tag, Typography, message } from 'antd';
import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import { CodeEditor } from '../components/CodeEditor';

interface CreateProjectForm {
  key: string;
  name: string;
  description?: string;
}

export function ProjectsPage() {
  const navigate = useNavigate();
  const qc = useQueryClient();
  const { data: me } = useQuery({ queryKey: ['me'], queryFn: api.me });
  const { data: listData, isLoading } = useQuery({ queryKey: ['projects'], queryFn: api.listProjects });
  const { data: ticketsData } = useQuery({ queryKey: ['tickets', 'all'], queryFn: () => api.listTickets() });

  const isSuperAdmin = me?.user.role === 'super_admin';
  const projects = listData?.items ?? [];
  const allTickets = ticketsData?.items ?? [];

  const [createOpen, setCreateOpen] = useState(false);
  const [search, setSearch] = useState('');
  const [form] = Form.useForm<CreateProjectForm>();

  const createMut = useMutation({
    mutationFn: (vals: CreateProjectForm) =>
      api.createProject({
        key: vals.key.trim().toUpperCase(),
        name: vals.name.trim(),
        description: vals.description?.trim() ?? '',
      }),
    onSuccess: (created) => {
      message.success(`项目 ${created.name} 已创建`);
      setCreateOpen(false);
      form.resetFields();
      qc.invalidateQueries({ queryKey: ['projects'] });
      navigate(`/projects/${created.id}`);
    },
    onError: (e: Error) => message.error(e.message),
  });

  const filtered = projects.filter((p) => {
    const q = search.trim().toLowerCase();
    if (!q) return true;
    return p.name.toLowerCase().includes(q) || p.key.toLowerCase().includes(q) || (p.description ?? '').toLowerCase().includes(q);
  });

  return (
    <Space direction="vertical" size={16} style={{ width: '100%' }}>
      <Card size="small">
        <Row justify="space-between" align="middle" gutter={[12, 12]}>
          <Col flex="auto">
            <Input.Search
              allowClear
              style={{ maxWidth: 340 }}
              placeholder="搜索项目名称、代号或描述"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
          </Col>
          {isSuperAdmin && (
            <Col>
              <Button type="primary" icon={<PlusOutlined />} onClick={() => setCreateOpen(true)}>
                新建项目
              </Button>
            </Col>
          )}
        </Row>
      </Card>

      {isLoading ? (
        <Card loading />
      ) : filtered.length === 0 ? (
        <Card>
          <Empty description={projects.length === 0 ? '暂无项目' : '未找到匹配的项目'} />
        </Card>
      ) : (
        <Row gutter={[16, 16]}>
          {filtered.map((p) => {
            const pTickets = allTickets.filter((t) => t.project_id === p.id);
            const openCount = pTickets.filter((t) => t.status !== 'closed').length;
            return (
              <Col key={p.id} xs={24} md={12} xl={8}>
                <Card
                  hoverable
                  onClick={() => navigate(`/projects/${p.id}`)}
                  title={
                    <Space>
                      <Tag color="blue">{p.key}</Tag>
                      <Typography.Text strong>{p.name}</Typography.Text>
                    </Space>
                  }
                  extra={p.status !== 'active' ? <Tag>已归档</Tag> : <Tag color="green">活跃</Tag>}
                  actions={[
                    <span
                      key="tickets"
                      onClick={(e) => {
                        e.stopPropagation();
                        navigate(`/projects/${p.id}?tab=tickets`);
                      }}
                    >
                      <ProfileOutlined /> 工单 ({openCount}/{pTickets.length})
                    </span>,
                    <span
                      key="kb"
                      onClick={(e) => {
                        e.stopPropagation();
                        navigate(`/projects/${p.id}?tab=knowledge`);
                      }}
                    >
                      <BookOutlined /> 知识库
                    </span>,
                    <span
                      key="repos"
                      onClick={(e) => {
                        e.stopPropagation();
                        navigate(`/projects/${p.id}?tab=repos`);
                      }}
                    >
                      <CodeOutlined /> 代码仓库
                    </span>,
                    <span
                      key="config"
                      onClick={(e) => {
                        e.stopPropagation();
                        navigate(`/projects/${p.id}?tab=config`);
                      }}
                    >
                      <SettingOutlined /> 配置
                    </span>,
                  ]}
                >
                  <Typography.Paragraph
                    type="secondary"
                    ellipsis={{ rows: 2 }}
                    style={{ minHeight: 44, marginBottom: 0 }}
                  >
                    {p.description || '暂无项目描述'}
                  </Typography.Paragraph>
                </Card>
              </Col>
            );
          })}
        </Row>
      )}

      {isSuperAdmin && (
        <Modal
          title="新建项目"
          open={createOpen}
          okText="创建"
          confirmLoading={createMut.isPending}
          onOk={() => form.submit()}
          onCancel={() => {
            setCreateOpen(false);
            form.resetFields();
          }}
        >
          <Form form={form} layout="vertical" onFinish={(vals) => createMut.mutate(vals)}>
            <Form.Item
              name="key"
              label="项目代号"
              extra="用于工单编号前缀，例如 ERP、PAY，支持字母、数字、短横线和下划线"
              rules={[
                { required: true, message: '请输入项目代号' },
                { pattern: /^[A-Za-z0-9][A-Za-z0-9_-]*$/, message: '须以字母或数字开头，仅含字母、数字、短横线或下划线' },
              ]}
            >
              <Input placeholder="例如 ERP" />
            </Form.Item>
            <Form.Item name="name" label="项目名称" rules={[{ required: true, message: '请输入项目名称' }]}>
              <Input placeholder="例如 订单与库存平台" />
            </Form.Item>
            <Form.Item name="description" label="项目描述">
              <CodeEditor minHeight={96} placeholder="简要说明该项目的业务范围或系统定位" />
            </Form.Item>
          </Form>
        </Modal>
      )}
    </Space>
  );
}
