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

const failedWhileAuthenticated = '本次设备码授权未完成，当前账号仍可用';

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
    if (data) setSession(data.login_session ?? null);
  }, [data]);

  const active = session?.status === 'starting' || session?.status === 'waiting_user';
  const activeSessionID = active ? session.id : null;

  useEffect(() => {
    if (!activeSessionID) return;
    let stopped = false;
    let timer: number;
    async function poll() {
      try {
        const res = await api.getDwsDeviceLogin();
        if (stopped) return;
        const next = res.login_session ?? null;
        if (next?.status === 'failed' && res.status?.authenticated) {
          setSession(null);
          message.info(failedWhileAuthenticated);
          qc.invalidateQueries({ queryKey: ['dws-status'] });
          return;
        }
        setSession(next);
        if (next?.status === 'completed') {
          message.success('dws 助理账号已授权');
          qc.invalidateQueries({ queryKey: ['dws-status'] });
          qc.invalidateQueries({ queryKey: ['agent-runtime'] });
          return;
        }
        if (next?.status === 'failed') {
          message.error(next.error || 'dws 设备码登录失败');
          qc.invalidateQueries({ queryKey: ['dws-status'] });
          return;
        }
        if (next?.status !== 'starting' && next?.status !== 'waiting_user') return;
      } catch {
        // ignore transient polling error
      }
      if (!stopped) timer = window.setTimeout(poll, 2000);
    }
    timer = window.setTimeout(poll, 2000);
    return () => {
      stopped = true;
      window.clearTimeout(timer);
    };
  }, [activeSessionID, qc]);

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
      if (s.status === 'failed' || s.status === 'completed') {
        qc.invalidateQueries({ queryKey: ['dws-status'] });
      }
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
  const failureType = st?.authenticated ? 'info' : 'error';
  const failureText = st?.authenticated ? failedWhileAuthenticated : session?.error || '设备码登录失败';

  return (
    <Card
      size="small"
      title="钉钉助理账号授权（dws）"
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
            description={st.message || '请在运行 NiuMa 后端的环境中安装钉钉 CLI。'}
          />
        )}

        {st && (
          <Descriptions size="small" column={{ xs: 1, sm: 1, md: 2 }} bordered labelStyle={{ minWidth: 88 }}>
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
              {[st.corp_name, st.user_name].filter(Boolean).join(' / ') || '-'}
            </Descriptions.Item>
            {st.message && st.installed && (
              <Descriptions.Item label="状态说明" span={2}>
                <Typography.Text type="secondary">{st.message}</Typography.Text>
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
            使用设备码登录
          </Button>
          {active && (
            <Button danger icon={<StopOutlined />} loading={cancelMut.isPending} onClick={() => cancelMut.mutate()}>
              取消登录
            </Button>
          )}
          <Checkbox checked={recommend} onChange={(e) => setRecommend(e.target.checked)}>
            授权推荐权限
          </Checkbox>
          <Checkbox checked={intl} onChange={(e) => setIntl(e.target.checked)}>
            国际版
          </Checkbox>
        </Space>

        {session && (
          <Alert
            type={
              session.status === 'completed'
                ? 'success'
                : session.status === 'failed'
                  ? failureType
                  : session.status === 'cancelled'
                    ? 'warning'
                    : 'info'
            }
            showIcon
            message={
              session.status === 'completed'
                ? 'dws 助理账号已授权'
                : session.status === 'failed'
                  ? failureText
                  : session.status === 'cancelled'
                    ? '已取消设备码登录'
                    : session.status === 'starting' ? '正在获取设备码' : '请打开授权页，输入设备码并在钉钉确认'
            }
            description={active && (
              <Space direction="vertical" size={6} style={{ width: '100%' }}>
                {session.user_code && (
                  <div>
                    设备码：
                    <Typography.Text strong code copyable={{ text: session.user_code }} style={{ fontSize: 16 }}>
                      {session.user_code}
                    </Typography.Text>
                  </div>
                )}
                {session.verification_url && (
                  <a href={session.verification_url} target="_blank" rel="noreferrer">
                    打开钉钉授权页 <LinkOutlined />
                  </a>
                )}
              </Space>
            )}
          />
        )}
      </Space>
    </Card>
  );
}
