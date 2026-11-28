import { AppstoreOutlined, DownOutlined } from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { Dropdown, type MenuProps } from 'antd';
import { useEffect, useState } from 'react';
import type { ReactNode } from 'react';
import { matchPath, NavLink, useLocation, useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import type { User } from '../types/domain';
import { DEFAULT_PROJECT_SECTION, parseProjectSectionPath, projectSectionPath } from './projectSections';
import {
  loadRecentProjects,
  projectsForMenu,
  reconcileRecentProjects,
  saveRecentProjects,
  withRecentProject,
  type RecentProject,
} from './recentProjects';

// Devices whose primary pointer can hover get the menu on hover. Touch-only devices report
// `(hover: none)`; their taps also synthesize stray hover events that would close the menu right
// after opening it, so there the menu follows clicks alone.
const HOVERABLE = window.matchMedia('(hover: hover)').matches;

// The top bar's projects entry is a split control. Hovering it opens a menu of up to five
// projects, the most recently opened first, ending with the full list; on touch devices, or for
// keyboard users, the caret opens the same menu. The label is a link to where it points: the
// project in view, the list page, or the last project opened.
export function ProjectNav({ user, icon }: { user: User; icon: ReactNode }) {
  const location = useLocation();
  const navigate = useNavigate();
  const { data } = useQuery({ queryKey: ['projects'], queryFn: api.listProjects });
  const [menuOpen, setMenuOpen] = useState(false);
  const projects = data?.items;

  const projectMatch = matchPath('/projects/:projectId/*', location.pathname);
  const routeProjectId = projectMatch?.params.projectId;
  const inProjects = matchPath('/projects/*', location.pathname) !== null;
  const onListPage = inProjects && !projectMatch;
  // Opening any page of a project selects it, once the project list can vouch for it.
  const routeProject = projects?.find((p) => p.id === routeProjectId);
  // Switching projects from inside one keeps the section, like the scope bar's switcher does.
  const section = parseProjectSectionPath(projectMatch?.params['*']) ?? DEFAULT_PROJECT_SECTION;

  const [recent, setRecent] = useState(() => ({ userId: user.id, items: loadRecentProjects(user) }));
  const recentProjects = recent.userId === user.id ? recent.items : loadRecentProjects(user);

  useEffect(() => {
    if (!projects) return;
    let next = reconcileRecentProjects(recentProjects, projects);
    if (routeProject) next = withRecentProject(next, routeProject);
    if (next === recentProjects && recent.userId === user.id) return;
    saveRecentProjects(user, next);
    setRecent({ userId: user.id, items: next });
  }, [projects, recent.userId, recentProjects, routeProject, user]);

  const defaultProject: RecentProject | undefined = projectMatch
    ? routeProject ?? recentProjects.find((item) => item.id === routeProjectId)
    : onListPage
      ? undefined
      : recentProjects[0];
  // The route names a project the list has not confirmed yet.
  const loading = !!projectMatch && !routeProject && !projects;
  const label = defaultProject?.name ?? (loading ? '加载中…' : '全部项目');
  // Clicking the label where it already leads does nothing, like any other active entry.
  const target = loading
    ? location.pathname
    : defaultProject
      ? projectSectionPath(defaultProject.id, projectMatch ? section : DEFAULT_PROJECT_SECTION)
      : '/projects';
  const selectedKeys = defaultProject ? [defaultProject.id] : ['__all'];

  const menuProjects = projectsForMenu(recentProjects, projects ?? []);
  const items: MenuProps['items'] = [
    ...menuProjects.map((item) => ({
      key: item.id,
      label: (
        <span className="niuma-scope-option">
          <span className="niuma-key">{item.key}</span>
          <span className="niuma-scope-option-name">{item.name}</span>
        </span>
      ),
    })),
    ...(menuProjects.length ? [{ type: 'divider' as const }] : []),
    { key: '__all', icon: <AppstoreOutlined />, label: '全部项目' },
  ];

  return (
    <Dropdown
      trigger={HOVERABLE ? ['hover'] : ['click']}
      placement="bottomLeft"
      open={menuOpen}
      onOpenChange={setMenuOpen}
      menu={{
        selectable: true,
        selectedKeys,
        style: { minWidth: 240 },
        items,
        onClick: ({ key }) => {
          const to = key === '__all' ? '/projects' : projectSectionPath(key, section);
          if (to !== location.pathname) navigate(to);
        },
      }}
    >
      <div className={`niuma-topnav-item niuma-topnav-split${inProjects ? ' is-active' : ''}`}>
        <NavLink
          to={target}
          className="niuma-topnav-split-main"
          onClick={(event) => {
            // With a click trigger (touch), the bubbled click would open the menu again; and
            // navigating dismisses the menu, whether hovering or the caret opened it.
            event.stopPropagation();
            setMenuOpen(false);
            if (target === location.pathname) event.preventDefault();
          }}
        >
          <span className="niuma-topnav-icon" aria-hidden="true">
            {icon}
          </span>
          <span
            className="niuma-topnav-label"
            style={{ maxWidth: 220, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}
          >
            {label}
          </span>
        </NavLink>
        <button
          type="button"
          className="niuma-topnav-split-caret"
          aria-label="切换项目"
          aria-haspopup="menu"
          aria-expanded={menuOpen}
          onClick={() => setMenuOpen(true)}
        >
          <DownOutlined className="niuma-scope-caret" />
        </button>
      </div>
    </Dropdown>
  );
}
