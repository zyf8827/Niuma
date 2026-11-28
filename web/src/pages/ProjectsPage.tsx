import { ApiOutlined, BookOutlined, CodeOutlined, PlusOutlined, ProfileOutlined, SettingOutlined } from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Button, Card, Col, Empty, Form, Input, Modal, Row, Space, Tag, Typography, message } from 'antd';
import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import { CodeEditor } from '../components/CodeEditor';
import { PageHead } from '../components/PageHead';
import { projectSectionPath } from '../layouts/projectSections';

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
      <PageHead
        title="项目"
        description="每个项目有独立的工单、知识库、代码仓库与 Agent 配置"
        extra={
          <>
            <Input.Search
              allowClear
              style={{ width: 280 }}
              placeholder="搜索项目名称、代号或描述"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
            {isSuperAdmin && (
              <Button type="primary" icon={<PlusOutlined />} onClick={() => setCreateOpen(true)}>
                新建项目
              </Button>
            )}
          </>
        }
      />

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
            const hasBot = Boolean(p.agent_config?.dingtalk_bot?.enabled);
            return (
              <Col key={p.id} xs={24} md={12} xl={8}>
                <Card
                  hoverable
                  className="niuma-card-hover"
                  style={{ height: '100%', display: 'flex', flexDirection: 'column' }}
                  styles={{ body: { flex: 1, display: 'flex', flexDirection: 'column', justifyContent: 'space-between' } }}
                  onClick={() => navigate(`/projects/${p.id}`)}
                  title={
                    <Space size={8} wrap>
                      <Tag color="geekblue" style={{ marginInlineEnd: 0, fontWeight: 600 }}>
                        {p.key}
                      </Tag>
                      <Typography.Text strong>{p.name}</Typography.Text>
                    </Space>
                  }
                  extra={
                    <Space size={4}>
                      {hasBot && <Tag color="blue">钉钉机器人</Tag>}
                      {p.status !== 'active' ? <Tag>已归档</Tag> : <Tag color="green">活跃</Tag>}
                    </Space>
                  }
                >
                  <Typography.Paragraph
                    type="secondary"
                    ellipsis={{ rows: 2 }}
                    style={{ minHeight: 44, marginBottom: 14, flex: 1 }}
                  >
                    {p.description || '暂无项目描述'}
                  </Typography.Paragraph>

                  <div
                    style={{
                      display: 'flex',
                      flexWrap: 'wrap',
                      gap: 6,
                      paddingTop: 12,
                      borderTop: '1px solid var(--niuma-border)',
                    }}
                    onClick={(e) => e.stopPropagation()}
                  >
                    <Button
                      size="small"
                      type="text"
                      icon={<ProfileOutlined />}
                      style={{ whiteSpace: 'nowrap' }}
                      onClick={() => navigate(projectSectionPath(p.id, 'tickets'))}
                    >
                      工单 {openCount}/{pTickets.length}
                    </Button>
                    <Button
                      size="small"
                      type="text"
                      icon={<BookOutlined />}
                      style={{ whiteSpace: 'nowrap' }}
                      onClick={() => navigate(projectSectionPath(p.id, 'knowledge'))}
                    >
                      知识库
                    </Button>
                    <Button
                      size="small"
                      type="text"
                      icon={<CodeOutlined />}
                      style={{ whiteSpace: 'nowrap' }}
                      onClick={() => navigate(projectSectionPath(p.id, 'repos'))}
                    >
                      代码库
                    </Button>
                    <Button
                      size="small"
                      type="text"
                      icon={<ApiOutlined />}
                      style={{ whiteSpace: 'nowrap' }}
                      onClick={() => navigate(projectSectionPath(p.id, 'dingtalk'))}
                    >
                      钉钉
                    </Button>
                    <Button
                      size="small"
                      type="text"
                      icon={<SettingOutlined />}
                      style={{ whiteSpace: 'nowrap' }}
                      onClick={() => navigate(projectSectionPath(p.id, 'config'))}
                    >
                      配置
                    </Button>
                  </div>
                </Card>
              </Col>
            );
          })}
        </Row>
      )}

      <Modal
        title="新建项目"
        open={createOpen}
        onCancel={() => setCreateOpen(false)}
        onOk={() => form.submit()}
        confirmLoading={createMut.isPending}
      >
        <Form form={form} layout="vertical" onFinish={(v) => createMut.mutate(v)}>
          <Form.Item
            name="key"
            label="项目代号（2-16 位，字母开头，可含数字和下划线，保存时转为大写；用于生成工单号如 ERP-1）"
            rules={[
              { required: true, message: '请输入项目代号' },
              { pattern: /^[A-Za-z][A-Za-z0-9_]{1,15}$/, message: '2-16 位，字母开头，可含数字和下划线' },
            ]}
          >
            <Input placeholder="例如 ERP" />
          </Form.Item>
          <Form.Item name="name" label="项目名称" rules={[{ required: true, message: '请输入项目名称' }]}>
            <Input placeholder="例如 企业 ERP 订单与库存平台" />
          </Form.Item>
          <Form.Item name="description" label="项目简介">
            <CodeEditor minHeight={120} placeholder="简述系统定位、主要服务群体和常见问题域" />
          </Form.Item>
        </Form>
      </Modal>
    </Space>
  );
}
