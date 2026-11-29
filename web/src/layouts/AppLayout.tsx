import {
  CustomerServiceOutlined,
  DownOutlined,
  LogoutOutlined,
  SearchOutlined,
  UserOutlined,
} from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { Avatar, Button, Dropdown, Tooltip, Typography, type MenuProps } from 'antd';
import { useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import { Outlet, matchPath, NavLink, useLocation, useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import { CommandPalette, SEARCH_SHORTCUT, isSearchShortcut } from '../components/CommandPalette';
import { NiuMaLogo } from '../components/NiuMaLogo';
import { useLiveUpdates } from '../live';
import type { User } from '../types/domain';
import { NAV_DESTINATIONS } from './navigation';
import { ProjectNav } from './ProjectNav';
import { ProjectScopeBar } from './ProjectScopeBar';
import { TicketScopeBar } from './TicketScopeBar';

interface Props {
  user: User;
  onLogout: () => void;
}

function TopNavItem({ to, icon, label }: { to: string; icon: ReactNode; label: string }) {
  return (
    <NavLink
      to={to}
      end={to === '/'}
      aria-label={label}
      className={({ isActive }) => `niuma-topnav-item${isActive ? ' is-active' : ''}`}
    >
      <span className="niuma-topnav-icon" aria-hidden="true">
        {icon}
      </span>
      <span className="niuma-topnav-label">{label}</span>
    </NavLink>
  );
}

// Shell without a sidebar: one top bar for global navigation, an optional scope
// bar underneath with the sections of the project in view or the ticket's
// breadcrumb, then the page itself.
export function AppLayout({ user, onLogout }: Props) {
  const location = useLocation();
  const navigate = useNavigate();
  const [paletteOpen, setPaletteOpen] = useState(false);

  useLiveUpdates();

  // Same key as the dashboard lists, so the live stream keeps the count fresh.
  const { data: ticketsData } = useQuery({ queryKey: ['tickets', 'all'], queryFn: () => api.listTickets() });
  const assistCount = ticketsData?.items.filter((t) => t.status === 'waiting_tech_assist').length ?? 0;

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (isSearchShortcut(event)) {
        event.preventDefault();
        setPaletteOpen((open) => !open);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, []);

  const isAdmin = user.role === 'super_admin';
  const userMenu: MenuProps = {
    items: [
      {
        key: 'who',
        disabled: true,
        label: (
          <div className="niuma-user-who">
            <Typography.Text strong>{user.display_name}</Typography.Text>
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              @{user.username} · {isAdmin ? '管理员' : '研发'}
            </Typography.Text>
          </div>
        ),
      },
      { type: 'divider' },
      {
        key: 'search',
        icon: <SearchOutlined />,
        label: '搜索工单、项目与页面',
        extra: <kbd className="niuma-kbd">{SEARCH_SHORTCUT}</kbd>,
      },
      { key: 'logout', icon: <LogoutOutlined />, label: '退出登录' },
    ],
    onClick: ({ key }) => {
      if (key === 'search') setPaletteOpen(true);
      if (key === 'logout') onLogout();
    },
  };

  const projectMatch = matchPath('/projects/:projectId/*', location.pathname);
  const ticketMatch = matchPath('/tickets/:id', location.pathname);

  return (
    <div className="niuma-shell">
      <header className="niuma-header">
        <div className="niuma-topbar">
          <div className="niuma-frame niuma-topbar-inner">
            <NavLink to="/" className="niuma-brand" aria-label="牛馬 首页">
              <NiuMaLogo size={26} />
              <span className="niuma-brand-name">牛馬</span>
            </NavLink>

            <nav className="niuma-topnav" aria-label="主导航">
              {NAV_DESTINATIONS.filter((item) => isAdmin || !item.adminOnly).map((item) =>
                // The projects entry opens the project menu instead of navigating.
                item.to === '/projects' ? (
                  <ProjectNav key={item.to} user={user} icon={item.icon} />
                ) : (
                  <TopNavItem key={item.to} to={item.to} icon={item.icon} label={item.label} />
                ),
              )}
            </nav>

            <div className="niuma-topbar-actions">
              <Button
                type="text"
                className="niuma-search-trigger"
                icon={<SearchOutlined />}
                onClick={() => setPaletteOpen(true)}
              >
                搜索
                <kbd className="niuma-kbd">{SEARCH_SHORTCUT}</kbd>
              </Button>
              <Tooltip title={assistCount > 0 ? `${assistCount} 张工单等待技术协助` : '暂无等待技术协助的工单'}>
                <Button
                  type="text"
                  className={`niuma-assist${assistCount > 0 ? ' niuma-assist--active' : ''}`}
                  icon={<CustomerServiceOutlined />}
                  aria-label={assistCount > 0 ? `${assistCount} 张工单等待技术协助` : '待协助'}
                  onClick={() => navigate('/')}
                >
                  <span className="niuma-assist-label">待协助</span>
                  {assistCount > 0 && <span className="niuma-assist-count">{assistCount}</span>}
                </Button>
              </Tooltip>
              <Dropdown menu={userMenu} trigger={['click']} placement="bottomRight">
                <button type="button" className="niuma-user" aria-label="账号菜单">
                  <Avatar size="small" style={{ backgroundColor: '#eef2ff', color: '#4338ca' }} icon={<UserOutlined />} />
                  <span className="niuma-user-name">{user.display_name}</span>
                  <DownOutlined className="niuma-scope-caret" />
                </button>
              </Dropdown>
            </div>
          </div>
        </div>

        {projectMatch?.params.projectId && (
          <ProjectScopeBar projectId={projectMatch.params.projectId} rest={projectMatch.params['*']} />
        )}
        {ticketMatch?.params.id && <TicketScopeBar ticketId={ticketMatch.params.id} />}
      </header>

      <main className="niuma-main">
        <div className="niuma-frame">
          <Outlet />
        </div>
      </main>

      <CommandPalette open={paletteOpen} onClose={() => setPaletteOpen(false)} user={user} />
    </div>
  );
}
