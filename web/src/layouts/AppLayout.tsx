import {
  AppstoreOutlined,
  BookOutlined,
  ClusterOutlined,
  DashboardOutlined,
  LogoutOutlined,
  ProfileOutlined,
  SettingOutlined,
  UserOutlined,
} from '@ant-design/icons';
import { Avatar, Button, Layout, Menu, Space, Tag, Typography } from 'antd';
import { Outlet, useLocation, useNavigate } from 'react-router-dom';
import type { User } from '../types/domain';

const { Header, Sider, Content } = Layout;

interface Props {
  user: User;
  onLogout: () => void;
}

export function AppLayout({ user, onLogout }: Props) {
  const location = useLocation();
  const navigate = useNavigate();

  const selectedKey = location.pathname.startsWith('/tickets')
    ? '/tickets'
    : location.pathname.startsWith('/agents')
      ? '/agents'
      : location.pathname.startsWith('/knowledge')
        ? '/knowledge'
        : location.pathname.startsWith('/projects')
          ? '/projects'
          : location.pathname.startsWith('/system')
            ? '/system'
            : '/';

  return (
    <Layout style={{ minHeight: '100vh' }}>
      <Sider width={220} theme="dark">
        <div style={{ padding: '18px 20px', color: '#fff', fontWeight: 700, fontSize: 18, letterSpacing: 0.5 }}>
          Mendora
          <div style={{ fontSize: 11, fontWeight: 400, color: 'rgba(255,255,255,0.65)', marginTop: 2 }}>
            智能技术支持多 Agent 平台
          </div>
        </div>
        <Menu
          theme="dark"
          mode="inline"
          selectedKeys={[selectedKey]}
          onClick={({ key }) => navigate(key)}
          items={[
            { key: '/', icon: <DashboardOutlined />, label: '工作台' },
            { key: '/agents', icon: <ClusterOutlined />, label: 'Agent 运行' },
            { key: '/tickets', icon: <ProfileOutlined />, label: '工单中心' },
            { key: '/knowledge', icon: <BookOutlined />, label: '知识库管理' },
            { key: '/projects', icon: <AppstoreOutlined />, label: 'Project 与 Agent' },
            ...(user.role === 'super_admin' ? [{ key: '/system', icon: <SettingOutlined />, label: '系统设置' }] : []),
          ]}
        />
      </Sider>
      <Layout>
        <Header
          style={{
            background: '#fff',
            padding: '0 24px',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            borderBottom: '1px solid #f0f0f0',
          }}
        >
          <Typography.Text type="secondary">
            客观证据优先 · 非技术视角回复 · HITL 协作 · 私有记忆自学习
          </Typography.Text>
          <Space>
            <Avatar size="small" icon={<UserOutlined />} />
            <Typography.Text strong>{user.display_name}</Typography.Text>
            <Tag>{user.role === 'super_admin' ? '管理员' : '普通账号'}</Tag>
            <Button size="small" icon={<LogoutOutlined />} onClick={onLogout}>
              退出
            </Button>
          </Space>
        </Header>
        <Content style={{ padding: 24, background: '#f5f7fa' }}>
          <Outlet />
        </Content>
      </Layout>
    </Layout>
  );
}
