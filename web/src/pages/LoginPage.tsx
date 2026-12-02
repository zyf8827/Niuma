import { LockOutlined, UserOutlined } from '@ant-design/icons';
import { Alert, Button, Card, Form, Input, Radio, Typography } from 'antd';
import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { api } from '../api/client';
import { NiuMaLogo } from '../components/NiuMaLogo';
import type { AuthSource, User } from '../types/domain';

export function LoginPage({ onSuccess }: { onSuccess: (u: User) => void }) {
  const { data: options } = useQuery({ queryKey: ['login-options'], queryFn: api.loginOptions });
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const onFinish = async (values: { username: string; password: string; source?: AuthSource }) => {
    setLoading(true);
    setError(null);
    try {
      const source = options?.ldap_enabled ? values.source ?? 'ldap' : 'local';
      const res = await api.login(values.username, values.password, source);
      onSuccess(res.user);
    } catch (e) {
      setError(e instanceof Error ? e.message : '登录失败');
    } finally {
      setLoading(false);
    }
  };

  return (
    <div className="niuma-hero-bg">
      <Card
        style={{
          width: '100%',
          maxWidth: 400,
          borderRadius: 16,
          border: '1px solid var(--niuma-border)',
          boxShadow: '0 12px 32px rgba(15, 23, 42, 0.08)',
        }}
      >
        <div style={{ display: 'flex', justifyContent: 'center', marginBottom: 14 }}>
          <NiuMaLogo size={46} />
        </div>
        <Typography.Title level={3} className="niuma-login-title">
          <span className="niuma-wordmark">牛馬</span>
        </Typography.Title>
        <Typography.Paragraph type="secondary" style={{ textAlign: 'center', marginBottom: 24, fontSize: 13 }}>
          多智能体研发支持与工单排查工作台
        </Typography.Paragraph>
        {error && <Alert type="error" message={error} showIcon style={{ marginBottom: 16 }} />}
        <Form layout="vertical" onFinish={onFinish}>
          {options?.ldap_enabled && (
            <Form.Item name="source" label="登录方式" initialValue="ldap">
              <Radio.Group options={[
                { label: 'LDAP', value: 'ldap' },
                { label: '内部账号', value: 'local' },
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
        {import.meta.env.DEV && options?.dev_seed && (
          <Typography.Paragraph type="secondary" style={{ fontSize: 12, marginTop: 16, marginBottom: 0 }}>
            开发环境可用 <code>admin / admin123</code>（管理员）或 <code>dev1 / dev123</code>（研发）登录
          </Typography.Paragraph>
        )}
      </Card>
    </div>
  );
}
