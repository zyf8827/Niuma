import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Alert, Button, Form, Input, Modal, Popconfirm, Select, Space, Switch, Table, Typography, message } from 'antd';
import { useState } from 'react';
import { api } from '../api/client';
import type { NewUserInput, UpdateUserInput, User } from '../types/domain';

const PASSWORD_HINT = '6 至 72 字符';

function formatCreatedAt(value?: string) {
  if (!value) return '-';
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return '-';
  return date.toLocaleString('zh-CN', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  });
}

function validatePassword(_: unknown, value?: string) {
  if (!value || (value.length >= 6 && value.length <= 72)) return Promise.resolve();
  return Promise.reject(new Error(`密码须为 ${PASSWORD_HINT}`));
}

export function AccountsPanel() {
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const [editing, setEditing] = useState<User | null>(null);
  const [editOpen, setEditOpen] = useState(false);
  const [form] = Form.useForm<NewUserInput>();
  const [editForm] = Form.useForm<UpdateUserInput>();
  const { data: me } = useQuery({ queryKey: ['me'], queryFn: api.me });
  const { data, isLoading, error } = useQuery({ queryKey: ['users'], queryFn: api.listUsers });
  const selfId = me?.user.id;

  const createUser = useMutation({
    mutationFn: api.createUser,
    onSuccess: () => {
      setOpen(false);
      form.resetFields();
      qc.invalidateQueries({ queryKey: ['users'] });
      message.success('账号已创建');
    },
    onError: (err: Error) => message.error(err.message),
  });

  const updateUser = useMutation({
    mutationFn: ({ id, body }: { id: string; body: UpdateUserInput }) => api.updateUser(id, body),
    onSuccess: () => {
      setEditOpen(false);
      qc.invalidateQueries({ queryKey: ['users'] });
      message.success('账号已更新');
    },
    onError: (err: Error) => message.error(err.message),
  });

  const deleteUser = useMutation({
    mutationFn: (id: string) => api.deleteUser(id),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['users'] });
      message.success('账号已删除');
    },
    onError: (err: Error) => message.error(err.message),
  });

  function openEdit(user: User) {
    editForm.setFieldsValue({
      display_name: user.display_name,
      role: user.role === 'super_admin' ? 'super_admin' : 'engineer',
      active: user.active,
      dingtalk_user_id: user.dingtalk_user_id ?? '',
      password: '',
    });
    setEditing(user);
    setEditOpen(true);
  }

  function closeEdit() {
    setEditOpen(false);
  }

  function submitEdit(values: UpdateUserInput) {
    if (!editing) return;
    const body: UpdateUserInput = {
      display_name: values.display_name,
      dingtalk_user_id: values.dingtalk_user_id,
      active: values.active,
    };
    if (editing.auth_source !== 'ldap') {
      body.role = values.role;
      if (values.password) body.password = values.password;
    }
    updateUser.mutate({ id: editing.id, body });
  }

  const ldapAccount = editing?.auth_source === 'ldap';
  const editingSelf = editing?.id === selfId;

  return (
    <>
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 16, marginBottom: 16 }}>
        <Typography.Text type="secondary" style={{ flex: 1 }}>
          所有账号均可查看和参与全部项目，仅管理员可进行系统设置与项目配置。
        </Typography.Text>
        <Button type="primary" style={{ flexShrink: 0 }} onClick={() => setOpen(true)}>
          新建账号
        </Button>
      </div>
      {error && <Alert type="error" showIcon style={{ marginBottom: 16 }} message={error.message} />}
      <Table<User>
        rowKey="id"
        size="small"
        scroll={{ x: 'max-content' }}
        loading={isLoading}
        dataSource={data?.items ?? []}
        pagination={false}
        columns={[
          { title: '姓名', dataIndex: 'display_name' },
          { title: '用户名', dataIndex: 'username' },
          {
            title: '认证方式',
            dataIndex: 'auth_source',
            render: (source: User['auth_source']) => (source === 'ldap' ? 'LDAP' : '内部账号'),
          },
          {
            title: '角色',
            dataIndex: 'role',
            render: (role: User['role']) => (role === 'super_admin' ? '管理员' : '普通账号'),
          },
          {
            title: '状态',
            dataIndex: 'active',
            render: (active: boolean) => (active ? '启用' : '停用'),
          },
          {
            title: '创建时间',
            dataIndex: 'created_at',
            render: (value?: string) => formatCreatedAt(value),
          },
          {
            title: '操作',
            key: 'actions',
            width: 120,
            render: (_, record) => {
              const isSelf = record.id === selfId;
              return (
                <Space size={0}>
                  <Button type="link" size="small" onClick={() => openEdit(record)}>
                    编辑
                  </Button>
                  <Popconfirm
                    title={`确定删除账号「${record.display_name || record.username}」？`}
                    okText="删除"
                    cancelText="取消"
                    okButtonProps={{ danger: true }}
                    disabled={isSelf}
                    onConfirm={() => deleteUser.mutate(record.id)}
                  >
                    <Button type="link" size="small" danger disabled={isSelf}>
                      删除
                    </Button>
                  </Popconfirm>
                </Space>
              );
            },
          },
        ]}
      />
      <Modal
        title="新建账号"
        open={open}
        okText="创建"
        confirmLoading={createUser.isPending}
        onOk={() => form.submit()}
        onCancel={() => {
          setOpen(false);
          form.resetFields();
        }}
      >
        <Form form={form} layout="vertical" initialValues={{ role: 'engineer' }} onFinish={(values) => createUser.mutate(values)}>
          <Form.Item name="username" label="用户名" rules={[{ required: true, whitespace: true, message: '请填写用户名' }]}>
            <Input autoComplete="off" />
          </Form.Item>
          <Form.Item name="display_name" label="显示名称" rules={[{ required: true, whitespace: true, message: '请填写显示名称' }]}>
            <Input />
          </Form.Item>
          <Form.Item
            name="password"
            label="初始密码"
            extra={PASSWORD_HINT}
            rules={[{ required: true, message: '请填写初始密码' }, { validator: validatePassword }]}
          >
            <Input.Password autoComplete="new-password" />
          </Form.Item>
          <Form.Item name="role" label="角色" rules={[{ required: true, message: '请选择角色' }]}>
            <Select
              options={[
                { value: 'engineer', label: '普通账号' },
                { value: 'super_admin', label: '管理员' },
              ]}
            />
          </Form.Item>
          <Form.Item name="dingtalk_user_id" label="钉钉 UserID">
            <Input />
          </Form.Item>
        </Form>
      </Modal>
      <Modal
        title={editing ? `编辑账号「${editing.username}」` : '编辑账号'}
        open={editOpen}
        okText="保存"
        confirmLoading={updateUser.isPending}
        onOk={() => editForm.submit()}
        onCancel={closeEdit}
        afterClose={() => {
          setEditing(null);
          editForm.resetFields();
        }}
      >
        <Form form={editForm} layout="vertical" onFinish={submitEdit}>
          <Form.Item name="display_name" label="显示名称" rules={[{ required: true, whitespace: true, message: '请填写显示名称' }]}>
            <Input />
          </Form.Item>
          <Form.Item
            name="role"
            label="角色"
            extra={ldapAccount ? 'LDAP 账号不能切换角色' : undefined}
            rules={[{ required: true, message: '请选择角色' }]}
          >
            <Select
              disabled={ldapAccount}
              options={[
                { value: 'engineer', label: '普通账号' },
                { value: 'super_admin', label: '管理员' },
              ]}
            />
          </Form.Item>
          <Form.Item
            name="active"
            label="启用状态"
            valuePropName="checked"
            extra={editingSelf ? '不能停用当前登录账号' : undefined}
          >
            <Switch disabled={editingSelf} checkedChildren="启用" unCheckedChildren="停用" />
          </Form.Item>
          <Form.Item name="dingtalk_user_id" label="钉钉 UserID">
            <Input />
          </Form.Item>
          {!ldapAccount && (
            <Form.Item
              name="password"
              label="重置密码"
              preserve={false}
              extra={`留空则不修改。${PASSWORD_HINT}`}
              rules={[{ validator: validatePassword }]}
            >
              <Input.Password autoComplete="new-password" placeholder="留空则不修改" />
            </Form.Item>
          )}
        </Form>
      </Modal>
    </>
  );
}
