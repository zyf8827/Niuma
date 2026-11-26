import {
  AppstoreOutlined,
  ClusterOutlined,
  DashboardOutlined,
  LogoutOutlined,
  MenuFoldOutlined,
  MenuOutlined,
  MenuUnfoldOutlined,
  ProfileOutlined,
  SettingOutlined,
  UserOutlined,
} from '@ant-design/icons';
import { Avatar, Button, Drawer, Grid, Layout, Menu, Space, Tag, Typography } from 'antd';
import { useEffect, useState } from 'react';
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
  const screens = Grid.useBreakpoint();
  const isDesktop = screens.lg !== false;
  const [collapsed, setCollapsed] = useState(false);
  const [drawerOpen, setDrawerOpen] = useState(false);

  useLiveUpdates();

  useEffect(() => {
    setDrawerOpen(false);
  }, [location.pathname]);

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
      ? '项目空间'
      : selectedKey === '/tickets'
        ? '工单中心'
        : selectedKey === '/agents'
          ? '运行状态'
          : selectedKey === '/system'
            ? '系统设置'
            : '工作台';

  const menuItems = [
    { key: '/', icon: <DashboardOutlined />, label: '工作台' },
    { key: '/projects', icon: <AppstoreOutlined />, label: '项目' },
    { key: '/tickets', icon: <ProfileOutlined />, label: '工单中心' },
    { key: '/agents', icon: <ClusterOutlined />, label: '运行状态' },
    ...(user.role === 'super_admin' ? [{ key: '/system', icon: <SettingOutlined />, label: '系统设置' }] : []),
  ];

  const handleSelect = (key: string) => {
    navigate(key);
    setDrawerOpen(false);
  };

  const brandBlock = (isCompact: boolean) => (
    <div
      onClick={() => handleSelect('/')}
      style={{
        display: 'flex',
        alignItems: 'center',
        justifyContent: isCompact ? 'center' : 'flex-start',
        gap: 10,
        padding: isCompact ? '16px 8px' : '18px 18px 14px',
        cursor: 'pointer',
        borderBottom: '1px solid var(--mendora-border)',
      }}
    >
      <MendoraLogo size={28} />
      {!isCompact && (
        <div style={{ lineHeight: 1.15 }}>
          <div style={{ fontWeight: 700, fontSize: 16, color: 'var(--mendora-text)', letterSpacing: '-0.01em' }}>
            Mendora
          </div>
          <div style={{ fontSize: 11, color: 'var(--mendora-muted)', fontWeight: 500 }}>AI Support Desk</div>
        </div>
      )}
    </div>
  );

  return (
    <Layout style={{ minHeight: '100vh', background: 'var(--mendora-bg)' }}>
      {isDesktop ? (
        <Sider
          width={228}
          collapsedWidth={72}
          collapsed={collapsed}
          theme="light"
          style={{
            background: '#ffffff',
            borderRight: '1px solid var(--mendora-border)',
            position: 'sticky',
            top: 0,
            height: '100vh',
            overflow: 'auto',
          }}
        >
          {brandBlock(collapsed)}
          <Menu
            mode="inline"
            selectedKeys={[selectedKey]}
            onClick={({ key }) => handleSelect(key)}
            style={{ borderInlineEnd: 'none', padding: '10px 8px' }}
            items={menuItems}
          />
        </Sider>
      ) : (
        <Drawer
          placement="left"
          open={drawerOpen}
          onClose={() => setDrawerOpen(false)}
          width={248}
          styles={{ body: { padding: 0 }, header: { display: 'none' } }}
        >
          {brandBlock(false)}
          <Menu
            mode="inline"
            selectedKeys={[selectedKey]}
            onClick={({ key }) => handleSelect(key)}
            style={{ borderInlineEnd: 'none', padding: '10px 8px' }}
            items={menuItems}
          />
        </Drawer>
      )}

      <Layout style={{ minWidth: 0, background: 'var(--mendora-bg)' }}>
        <Header
          style={{
            position: 'sticky',
            top: 0,
            zIndex: 20,
            height: 58,
            lineHeight: '58px',
            background: 'rgba(255, 255, 255, 0.88)',
            backdropFilter: 'blur(8px)',
            padding: isDesktop ? '0 28px' : '0 14px',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 12,
            borderBottom: '1px solid var(--mendora-border)',
          }}
        >
          <Space size={10}>
            <Button
              type="text"
              aria-label="切换导航"
              icon={isDesktop ? (collapsed ? <MenuUnfoldOutlined /> : <MenuFoldOutlined />) : <MenuOutlined />}
              onClick={() => (isDesktop ? setCollapsed((c) => !c) : setDrawerOpen(true))}
            />
            <Typography.Text strong style={{ fontSize: 15, color: 'var(--mendora-text)' }}>
              {pageTitle}
            </Typography.Text>
          </Space>

          <Space size={isDesktop ? 10 : 6}>
            <Avatar size="small" style={{ backgroundColor: '#eef2ff', color: '#4338ca' }} icon={<UserOutlined />} />
            {screens.sm !== false && (
              <Typography.Text strong style={{ fontSize: 13 }}>
                {user.display_name}
              </Typography.Text>
            )}
            {isDesktop && (
              <Tag color={user.role === 'super_admin' ? 'geekblue' : 'default'} style={{ marginInlineEnd: 0 }}>
                {user.role === 'super_admin' ? '管理员' : '研发'}
              </Tag>
            )}
            <Button size="small" icon={<LogoutOutlined />} onClick={onLogout}>
              {screens.sm !== false ? '退出' : ''}
            </Button>
          </Space>
        </Header>

        <Content style={{ padding: isDesktop ? '22px 28px 32px' : '14px 12px 24px', minWidth: 0 }}>
          <div className="mendora-page-container">
            <Outlet />
          </div>
        </Content>
      </Layout>
    </Layout>
  );
}
