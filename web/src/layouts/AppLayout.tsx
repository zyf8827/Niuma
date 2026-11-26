import {
  AppstoreOutlined,
  ClusterOutlined,
  DashboardOutlined,
  LogoutOutlined,
  ProfileOutlined,
  SettingOutlined,
  UserOutlined,
} from '@ant-design/icons';
import { Avatar, Button, Layout, Menu, Space, Tag, Typography } from 'antd';
import { Outlet, useLocation, useNavigate } from 'react-router-dom';
import { MendoraLogo } from '../components/MendoraLogo';
import { useLiveUpdates } from '../live';
import type { User } from '../types/domain';

const { Header, Sider, Content } = Layout;

interface Props {
  user: User;
  onLogout: () => void;
}

export function AppLayout({ user, onLogout }: Props) {
  const location = useLocation();
  const navigate = useNavigate();
  useLiveUpdates();

  const selectedKey = location.pathname.startsWith('/projects')
    ? '/projects'
    : location.pathname.startsWith('/tickets')
      ? '/tickets'
      : location.pathname.startsWith('/agents')
        ? '/agents'
        : location.pathname.startsWith('/system')
          ? '/system'
          : '/';

  const pageTitle =
    selectedKey === '/projects'
      ? '项目'
      : selectedKey === '/tickets'
        ? '工单中心'
        : selectedKey === '/agents'
          ? '运行状态'
          : selectedKey === '/system'
            ? '系统设置'
            : '工作台';

  return (
    <Layout style={{ minHeight: '100vh' }}>
      <Sider width={220} theme="dark">
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 10,
            padding: '18px 20px',
            color: '#fff',
            fontWeight: 700,
            fontSize: 18,
            letterSpacing: 0.5,
          }}
        >
          <MendoraLogo size={28} />
          Mendora
        </div>
        <Menu
          theme="dark"
          mode="inline"
          selectedKeys={[selectedKey]}
          onClick={({ key }) => navigate(key)}
          items={[
            { key: '/', icon: <DashboardOutlined />, label: '工作台' },
            { key: '/projects', icon: <AppstoreOutlined />, label: '项目' },
            { key: '/tickets', icon: <ProfileOutlined />, label: '工单中心' },
            { key: '/agents', icon: <ClusterOutlined />, label: '运行状态' },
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
          <Typography.Text strong style={{ fontSize: 15 }}>
            {pageTitle}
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
