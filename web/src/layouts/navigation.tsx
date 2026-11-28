import { AppstoreOutlined, DashboardOutlined, SettingOutlined } from '@ant-design/icons';
import type { ReactNode } from 'react';

// Top-level destinations, shared by the top bar and the command palette.
export interface NavDestination {
  to: string;
  label: string;
  icon: ReactNode;
  // Space separated words the command palette matches on, on top of the label.
  keywords: string;
  adminOnly?: boolean;
}

export const NAV_DESTINATIONS: NavDestination[] = [
  { to: '/', label: '工作台', icon: <DashboardOutlined />, keywords: '首页 概览 待协助 dashboard home' },
  { to: '/projects', icon: <AppstoreOutlined />, label: '项目', keywords: 'projects 空间' },
  { to: '/system', icon: <SettingOutlined />, label: '系统设置', keywords: '后台 配置 模型 账号 settings', adminOnly: true },
];
