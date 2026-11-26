import { LockOutlined, UserOutlined } from '@ant-design/icons';
import { Alert, Button, Card, Form, Input, Radio, Typography } from 'antd';
import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { api } from '../api/client';
import type { AuthSource, User } from '../types/domain';

export function LoginPage({ onSuccess }: { onSuccess: (u: User) => void }) {
  const { data: options } = useQuery({ queryKey: ['login-options'], queryFn: api.loginOptions });
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const onFinish = async (values: { username: string; password: string; source?: AuthSource }) => {
    setLoading(true);
    setError(null);
    try {
      const res = await api.login(values.username, values.password, values.source);
      onSuccess(res.user);
    } catch (e) {
      setError(e instanceof Error ? e.message : '登录失败');
    } finally {
      setLoading(false);
    }
  };

  return (
    <div style={{ minHeight: '100vh', display: 'grid', placeItems: 'center', background: '#f0f2f5' }}>
      <Card style={{ width: 380, boxShadow: '0 8px 24px rgba(0,0,0,0.08)' }}>
        <Typography.Title level={3} style={{ marginBottom: 4, textAlign: 'center' }}>
          Mendora 控制台
        </Typography.Title>
        <Typography.Paragraph type="secondary" style={{ textAlign: 'center', marginBottom: 24 }}>
          基于多 Agent 架构的智能技术支持系统
        </Typography.Paragraph>
        {error && <Alert type="error" message={error} showIcon style={{ marginBottom: 16 }} />}
        <Form layout="vertical" onFinish={onFinish} initialValues={{ source: 'local' }}>
          {options?.ldap_enabled && (
            <Form.Item name="source" label="登录方式">
              <Radio.Group options={[
                { label: '内部账号', value: 'local' },
                { label: 'LDAP', value: 'ldap' },
              ]} />
            </Form.Item>
          )}
          <Form.Item name="username" label="用户名" rules={[{ required: true, message: '请输入用户名' }]}>
            <Input prefix={<UserOutlined />} autoComplete="username" />
          </Form.Item>
          <Form.Item name="password" label="密码" rules={[{ required: true, message: '请输入密码' }]}>
            <Input.Password prefix={<LockOutlined />} autoComplete="current-password" />
          </Form.Item>
          <Button type="primary" htmlType="submit" block loading={loading}>
            登录
          </Button>
        </Form>
        {options?.dev_seed && <Typography.Paragraph type="secondary" style={{ fontSize: 12, marginTop: 16, marginBottom: 0 }}>
          开发种子账号：<code>admin / admin123</code>（超管）或 <code>dev1 / dev123</code>（研发）
        </Typography.Paragraph>}
      </Card>
    </div>
  );
}
