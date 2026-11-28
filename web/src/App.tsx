import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query';
import { ConfigProvider, Spin } from 'antd';
import zhCN from 'antd/locale/zh_CN';
import { BrowserRouter, Navigate, Route, Routes } from 'react-router-dom';
import { api } from './api/client';
import { AppLayout } from './layouts/AppLayout';
import { DashboardPage } from './pages/DashboardPage';
import { LoginPage } from './pages/LoginPage';
import { ProjectDetailPage } from './pages/ProjectDetailPage';
import { PublicTicketPage } from './pages/PublicTicketPage';
import { ProjectsPage } from './pages/ProjectsPage';
import { SystemSettingsPage } from './pages/SystemSettingsPage';
import { TicketDetailPage } from './pages/TicketDetailPage';

const queryClient = new QueryClient({
  defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } },
});

function AuthGate() {
  const { data, isLoading, refetch } = useQuery({
    queryKey: ['me'],
    queryFn: api.me,
  });

  if (isLoading) {
    return (
      <div style={{ minHeight: '100vh', display: 'grid', placeItems: 'center' }}>
        <Spin size="large" />
      </div>
    );
  }

  if (!data?.user) {
    return <LoginPage onSuccess={() => refetch()} />;
  }

  const handleLogout = async () => {
    await api.logout();
    queryClient.clear();
    refetch();
  };

  return (
    <Routes>
      <Route element={<AppLayout user={data.user} onLogout={handleLogout} />}>
        <Route path="/" element={<DashboardPage />} />
        <Route path="/agents" element={<Navigate to="/projects" replace />} />
        <Route path="/tickets" element={<Navigate to="/projects" replace />} />
        <Route path="/tickets/:id" element={<TicketDetailPage />} />
        <Route path="/projects" element={<ProjectsPage />} />
        <Route path="/projects/:projectId/*" element={<ProjectDetailPage />} />
        <Route path="/knowledge" element={<Navigate to="/projects" replace />} />
        <Route path="/system" element={data.user.role === 'super_admin' ? <SystemSettingsPage /> : <Navigate to="/" replace />} />
        <Route path="*" element={<Navigate to="/" replace />} />
      </Route>
    </Routes>
  );
}

export default function App() {
  return (
    <ConfigProvider
      locale={zhCN}
      theme={{
        token: {
          colorPrimary: '#4f46e5',
          colorInfo: '#4f46e5',
          colorBgLayout: '#f4f6fa',
          colorBgContainer: '#ffffff',
          colorBorderSecondary: '#e5e9f2',
          colorText: '#0f172a',
          colorTextSecondary: '#475569',
          borderRadius: 10,
          borderRadiusLG: 12,
          fontFamily:
            "'Inter', -apple-system, BlinkMacSystemFont, 'PingFang SC', 'Microsoft YaHei', sans-serif",
        },
        components: {
          Card: {
            headerBg: 'transparent',
            boxShadowTertiary: '0 1px 2px rgba(15, 23, 42, 0.04), 0 4px 12px rgba(15, 23, 42, 0.03)',
          },
          Menu: {
            itemBg: 'transparent',
            itemColor: '#475569',
            itemHoverBg: '#f1f5f9',
            itemHoverColor: '#0f172a',
            itemSelectedBg: '#eef2ff',
            itemSelectedColor: '#4338ca',
            itemBorderRadius: 8,
          },
          Table: {
            headerBg: '#f8fafc',
            headerColor: '#475569',
          },
        },
      }}
    >
      <QueryClientProvider client={queryClient}>
        <BrowserRouter>
          <Routes>
            <Route path="/public/tickets/*" element={<PublicTicketPage />} />
            <Route path="*" element={<AuthGate />} />
          </Routes>
        </BrowserRouter>
      </QueryClientProvider>
    </ConfigProvider>
  );
}
