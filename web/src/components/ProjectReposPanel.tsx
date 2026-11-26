import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  Alert,
  Button,
  Checkbox,
  Form,
  Input,
  Modal,
  Popconfirm,
  Radio,
  Space,
  Table,
  Tag,
  Tooltip,
  Typography,
  message,
} from 'antd';
import type { ColumnsType } from 'antd/es/table';
import { useState } from 'react';
import { api } from '../api/client';
import type { ProjectRepo, ProjectRepoInput, RepoAuthType } from '../types/domain';

const AUTH_LABEL: Record<RepoAuthType, string> = {
  none: '无需认证',
  http_basic: '账号密码',
  token: '访问令牌',
};

interface ProjectReposPanelProps {
  projectId: string;
  readonly?: boolean;
}

export function ProjectReposPanel({ projectId, readonly = false }: ProjectReposPanelProps) {
  const qc = useQueryClient();
  const [form] = Form.useForm<ProjectRepoInput>();
  const [open, setOpen] = useState(false);
  const [editing, setEditing] = useState<ProjectRepo | null>(null);
  const authType = Form.useWatch('auth_type', form) ?? 'none';
  const clearSecret = Form.useWatch('clear_secret', form) === true;

  const repos = useQuery({
    queryKey: ['project-repos', projectId],
    queryFn: () => api.listProjectRepos(projectId),
    enabled: projectId.length > 0,
  });

  const saveMut = useMutation({
    mutationFn: (vars: { repoId?: string; body: ProjectRepoInput }) =>
      vars.repoId
        ? api.updateProjectRepo(projectId, vars.repoId, vars.body)
        : api.createProjectRepo(projectId, vars.body),
    onSuccess: (saved, vars) => {
      message.success(vars.repoId ? `已更新 ${saved.name}` : `已添加 ${saved.name}`);
      setOpen(false);
      setEditing(null);
      form.resetFields();
      void qc.invalidateQueries({ queryKey: ['project-repos', projectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const deleteMut = useMutation({
    mutationFn: (repoId: string) => api.deleteProjectRepo(projectId, repoId),
    onSuccess: () => {
      message.success('仓库已删除');
      void qc.invalidateQueries({ queryKey: ['project-repos', projectId] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  function openCreate() {
    setEditing(null);
    form.resetFields();
    setOpen(true);
  }

  function openEdit(repo: ProjectRepo) {
    setEditing(repo);
    form.setFieldsValue({
      name: repo.name,
      description: repo.description,
      url: repo.url,
      prod_branch: repo.prod_branch || 'main',
      auth_type: repo.auth_type,
      username: repo.username ?? '',
      secret: '',
      clear_secret: false,
    });
    setOpen(true);
  }

  function closeModal() {
    setOpen(false);
    setEditing(null);
    form.resetFields();
  }

  function submit(values: ProjectRepoInput) {
    const body: ProjectRepoInput = {
      name: values.name.trim(),
      description: (values.description ?? '').trim(),
      url: values.url.trim(),
      prod_branch: (values.prod_branch ?? '').trim() || 'main',
      auth_type: values.auth_type,
    };
    if (values.auth_type !== 'none') {
      body.username = (values.username ?? '').trim();
      if (editing && values.clear_secret) {
        body.clear_secret = true;
      } else {
        const secret = (values.secret ?? '').trim();
        if (secret) body.secret = secret;
      }
    }
    saveMut.mutate({ repoId: editing?.id, body });
  }

  const columns: ColumnsType<ProjectRepo> = [
    { title: '仓库名称', dataIndex: 'name', width: 160, ellipsis: true },
    {
      title: '用途备注',
      dataIndex: 'description',
      ellipsis: true,
      render: (description: string) => description || '—',
    },
    {
      title: 'Git 地址',
      dataIndex: 'url',
      width: 280,
      ellipsis: { showTitle: false },
      render: (url: string) => (
        <Tooltip placement="topLeft" title={url}>
          {url}
        </Tooltip>
      ),
    },
    { title: '默认分支', dataIndex: 'prod_branch', width: 120 },
    {
      title: '认证方式',
      dataIndex: 'auth_type',
      width: 220,
      render: (value: RepoAuthType, record) => (
        <Space size={4} wrap>
          <span>{AUTH_LABEL[value] ?? value}</span>
          {record.has_secret ? <Tag color="green">已配置凭证</Tag> : null}
        </Space>
      ),
    },
  ];

  if (!readonly) {
    columns.push({
      title: '操作',
      key: 'actions',
      width: 140,
      render: (_, record) => (
        <Space size={0}>
          <Button type="link" size="small" onClick={() => openEdit(record)}>
            编辑
          </Button>
          <Popconfirm
            title={`确定删除仓库「${record.name}」？`}
            okText="删除"
            cancelText="取消"
            okButtonProps={{ danger: true }}
            onConfirm={() => deleteMut.mutate(record.id)}
          >
            <Button type="link" size="small" danger>
              删除
            </Button>
          </Popconfirm>
        </Space>
      ),
    });
  }

  const needsAuth = authType !== 'none';

  return (
    <div>
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', gap: 16, marginBottom: 16 }}>
        <div>
          <Typography.Title level={5} style={{ margin: 0 }}>
            代码仓库
          </Typography.Title>
          <Typography.Text type="secondary" style={{ display: 'block', marginTop: 4 }}>
            登记项目关联的 Git 仓库、默认分支和访问方式。
          </Typography.Text>
        </div>
        {!readonly && (
          <Button type="primary" style={{ flex: 'none' }} onClick={openCreate}>
            添加仓库
          </Button>
        )}
      </div>

      {repos.error ? (
        <Alert type="error" showIcon style={{ marginBottom: 12 }} message={repos.error.message || '无法读取代码仓库'} />
      ) : null}

      <Table<ProjectRepo>
        rowKey="id"
        size="small"
        scroll={{ x: 'max-content' }}
        loading={repos.isLoading}
        dataSource={repos.data?.items ?? []}
        columns={columns}
        locale={{ emptyText: '尚未添加代码仓库' }}
        pagination={false}
      />

      <Modal
        title={editing ? '编辑仓库' : '添加仓库'}
        open={open}
        width={560}
        okText={editing ? '保存' : '添加'}
        cancelText="取消"
        confirmLoading={saveMut.isPending}
        onOk={() => form.submit()}
        onCancel={closeModal}
        forceRender
      >
        <Form
          form={form}
          layout="vertical"
          initialValues={{ prod_branch: 'main', auth_type: 'none', clear_secret: false }}
          onFinish={submit}
        >
          <Form.Item name="name" label="仓库名称" rules={[{ required: true, whitespace: true, message: '请填写仓库名称' }]}>
            <Input placeholder="erp-backend" autoComplete="off" />
          </Form.Item>
          <Form.Item name="description" label="备注说明">
            <Input placeholder="订单与库存核心服务" />
          </Form.Item>
          <Form.Item name="url" label="Git 地址" rules={[{ required: true, whitespace: true, message: '请填写 Git 地址' }]}>
            <Input placeholder="https://git.example.com/team/repo.git" autoComplete="off" />
          </Form.Item>
          <Form.Item name="prod_branch" label="默认分支">
            <Input placeholder="main" />
          </Form.Item>
          <Form.Item name="auth_type" label="认证方式" rules={[{ required: true, message: '请选择认证方式' }]}>
            <Radio.Group
              options={[
                { value: 'none', label: '无需认证' },
                { value: 'http_basic', label: '账号密码' },
                { value: 'token', label: '访问令牌' },
              ]}
            />
          </Form.Item>
          {needsAuth ? (
            <>
              <Form.Item
                name="username"
                label="用户名"
                preserve={false}
                dependencies={['auth_type']}
                extra={authType === 'http_basic' ? '账号密码认证需要填写用户名' : '选填'}
                rules={[
                  ({ getFieldValue }) => ({
                    validator(_, value: unknown) {
                      const text = typeof value === 'string' ? value.trim() : '';
                      if (getFieldValue('auth_type') === 'http_basic' && !text) {
                        return Promise.reject(new Error('请填写用户名'));
                      }
                      return Promise.resolve();
                    },
                  }),
                ]}
              >
                <Input autoComplete="off" placeholder={authType === 'http_basic' ? 'git 用户名' : '可选'} />
              </Form.Item>
              <Form.Item
                name="secret"
                label={authType === 'token' ? '访问令牌' : '密码'}
                preserve={false}
                extra={editing ? (clearSecret ? '将删除已保存的凭证' : '留空则保持原凭证不变') : undefined}
              >
                <Input.Password autoComplete="new-password" disabled={editing ? clearSecret : false} />
              </Form.Item>
              {editing ? (
                <Form.Item name="clear_secret" valuePropName="checked" preserve={false}>
                  <Checkbox>清除已保存凭证</Checkbox>
                </Form.Item>
              ) : null}
            </>
          ) : null}
        </Form>
      </Modal>
    </div>
  );
}
