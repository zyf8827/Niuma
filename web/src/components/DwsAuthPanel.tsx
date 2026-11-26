import {
  CheckCircleOutlined,
  CloseCircleOutlined,
  LinkOutlined,
  LoginOutlined,
  LogoutOutlined,
  ReloadOutlined,
  StopOutlined,
} from '@ant-design/icons';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Alert, Button, Card, Checkbox, Descriptions, Popconfirm, Space, Tag, Typography, message } from 'antd';
import { useEffect, useState } from 'react';
import { api } from '../api/client';
import type { DwsLoginSession } from '../types/domain';

export function DwsAuthPanel({ configDir }: { configDir?: string }) {
  const qc = useQueryClient();
  const [intl, setIntl] = useState(false);
  const [recommend, setRecommend] = useState(true);
  const [session, setSession] = useState<DwsLoginSession | null>(null);

  const { data, isFetching, refetch } = useQuery({
    queryKey: ['dws-status'],
    queryFn: api.getDwsStatus,
  });

  useEffect(() => {
    if (data?.login_session) {
      setSession(data.login_session);
    }
  }, [data?.login_session]);

  const active = session?.status === 'starting' || session?.status === 'waiting_user';

  useEffect(() => {
    if (!active) return;
    const timer = window.setInterval(async () => {
      try {
        const res = await api.getDwsDeviceLogin();
        if (res.login_session) {
          setSession(res.login_session);
          if (res.login_session.status === 'completed') {
            message.success('dws 钉钉登录成功');
            qc.invalidateQueries({ queryKey: ['dws-status'] });
            qc.invalidateQueries({ queryKey: ['agent-runtime'] });
          } else if (res.login_session.status === 'failed') {
            message.error(res.login_session.error || 'dws 设备码登录失败');
          }
        }
      } catch {
        // ignore transient polling error
      }
    }, 2000);
    return () => window.clearInterval(timer);
  }, [active, qc]);

  const startMut = useMutation({
    mutationFn: () =>
      api.startDwsDeviceLogin({
        intl,
        recommend,
        config_dir: configDir?.trim() || undefined,
      }),
    onSuccess: (s) => {
      setSession(s);
      qc.invalidateQueries({ queryKey: ['system-config'] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const cancelMut = useMutation({
    mutationFn: () => api.cancelDwsDeviceLogin(),
    onSuccess: (res) => {
      if (res.login_session) setSession(res.login_session);
      message.info('已取消设备码登录');
    },
    onError: (e: Error) => message.error(e.message),
  });

  const logoutMut = useMutation({
    mutationFn: () => api.logoutDws(),
    onSuccess: () => {
      message.success('已退出 dws 登录');
      setSession(null);
      qc.invalidateQueries({ queryKey: ['dws-status'] });
      qc.invalidateQueries({ queryKey: ['agent-runtime'] });
    },
    onError: (e: Error) => message.error(e.message),
  });

  const st = data?.status;

  return (
    <Card
      size="small"
      title="钉钉 CLI（dws）助理账号与设备流登录"
      style={{ marginTop: 12 }}
      extra={
        <Space>
          <Button size="small" icon={<ReloadOutlined />} loading={isFetching} onClick={() => refetch()}>
            刷新状态
          </Button>
          {st?.installed && st.authenticated && (
            <Popconfirm title="确认退出当前 dws 助理账号登录？" onConfirm={() => logoutMut.mutate()}>
              <Button size="small" danger icon={<LogoutOutlined />} loading={logoutMut.isPending}>
                退出登录
              </Button>
            </Popconfirm>
          )}
        </Space>
      }
    >
      <Space direction="vertical" size={12} style={{ width: '100%' }}>
        {st && !st.installed && (
          <Alert
            type="warning"
            showIcon
            message="运行环境未检测到 dws CLI"
            description={st.message || '请先在服务器或容器镜像中安装 @dingtalk-real-ai/dws 后再进行设备流登录。'}
          />
        )}

        {st && (
          <Descriptions size="small" column={2} bordered>
            <Descriptions.Item label="CLI 状态">
              {st.installed ? (
                <Tag color="green" icon={<CheckCircleOutlined />}>
                  已安装 {st.version ? `(${st.version})` : ''}
                </Tag>
              ) : (
                <Tag color="red" icon={<CloseCircleOutlined />}>
                  未安装
                </Tag>
              )}
            </Descriptions.Item>
            <Descriptions.Item label="登录状态">
              {st.authenticated ? <Tag color="green">已登录</Tag> : <Tag color="orange">未登录</Tag>}
            </Descriptions.Item>
            <Descriptions.Item label="配置目录">
              <Typography.Text code>{st.config_dir}</Typography.Text>
            </Descriptions.Item>
            <Descriptions.Item label="当前账号">
              {[st.corp_name, st.user_name, st.profile].filter(Boolean).join(' / ') || '-'}
            </Descriptions.Item>
            {(st.message || st.hint) && (
              <Descriptions.Item label="状态说明" span={2}>
                <Typography.Text type="secondary">{[st.message, st.hint].filter(Boolean).join('；')}</Typography.Text>
              </Descriptions.Item>
            )}
          </Descriptions>
        )}

        <Space wrap>
          <Button
            type="primary"
            icon={<LoginOutlined />}
            disabled={st ? !st.installed : false}
            loading={startMut.isPending}
            onClick={() => startMut.mutate()}
          >
            使用设备码登录（dws auth login --device）
          </Button>
          {active && (
            <Button danger icon={<StopOutlined />} loading={cancelMut.isPending} onClick={() => cancelMut.mutate()}>
              取消登录
            </Button>
          )}
          <Checkbox checked={recommend} onChange={(e) => setRecommend(e.target.checked)}>
            自动授权推荐权限（--recommend）
          </Checkbox>
          <Checkbox checked={intl} onChange={(e) => setIntl(e.target.checked)}>
            国际版入口（--intl）
          </Checkbox>
        </Space>

        {session && (
          <Alert
            type={
              session.status === 'completed'
                ? 'success'
                : session.status === 'failed'
                  ? 'error'
                  : session.status === 'cancelled'
                    ? 'warning'
                    : 'info'
            }
            showIcon
            message={
              session.status === 'completed'
                ? '设备流登录已完成'
                : session.status === 'failed'
                  ? `登录失败：${session.error || '未知错误'}`
                  : session.status === 'cancelled'
                    ? '设备流登录已取消'
                    : '请在浏览器打开下方授权链接并输入设备码完成钉钉确认'
            }
            description={
              <Space direction="vertical" size={6} style={{ width: '100%' }}>
                {session.user_code && (
                  <div>
                    设备码（User Code）：
                    <Typography.Text strong code copyable={{ text: session.user_code }} style={{ fontSize: 16 }}>
                      {session.user_code}
                    </Typography.Text>
                  </div>
                )}
                {session.verification_url && (
                  <div>
                    授权链接：
                    <a href={session.verification_url} target="_blank" rel="noreferrer">
                      {session.verification_url} <LinkOutlined />
                    </a>
                  </div>
                )}
                {session.output && (
                  <pre
                    style={{
                      margin: 0,
                      padding: 8,
                      fontSize: 12,
                      background: '#fafafa',
                      borderRadius: 6,
                      maxHeight: 160,
                      overflow: 'auto',
                      whiteSpace: 'pre-wrap',
                    }}
                  >
                    {session.output}
                  </pre>
                )}
              </Space>
            }
          />
        )}
      </Space>
    </Card>
  );
}
