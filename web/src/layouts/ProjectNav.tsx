import { AppstoreOutlined, DownOutlined, SearchOutlined } from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { Dropdown, Input, type InputRef, type MenuProps } from 'antd';
import { useEffect, useRef, useState } from 'react';
import type { CSSProperties, KeyboardEvent, ReactNode } from 'react';
import { matchPath, NavLink, useLocation, useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import type { User } from '../types/domain';
import { COMPACT_LAYOUT_QUERY, useMediaQuery } from '../utils/useMediaQuery';
import { DEFAULT_PROJECT_SECTION, parseProjectSectionPath, projectSectionPath } from './projectSections';
import {
  RECENT_PROJECTS_LIMIT,
  loadRecentProjects,
  projectsForMenu,
  reconcileRecentProjects,
  saveRecentProjects,
  searchProjects,
  withRecentProject,
  type RecentProject,
} from './recentProjects';

// Devices whose primary pointer can hover get the menu on hover. Touch-only devices report
// `(hover: none)`; their taps also synthesize stray hover events that would close the menu right
// after opening it, so there the menu follows clicks alone.
const HOVERABLE = window.matchMedia('(hover: hover)').matches;

// antd opens the menu 0.15s after the pointer reaches the trigger. A click on the label inside
// that time dismisses the menu, only for the opening scheduled before the click to reopen it.
// An opening reported this soon after a dismissal is that one, and is dropped.
const DISMISS_GRACE_MS = 200;

// The top bar's projects entry is a split control. Hovering it opens a menu of up to five
// projects, the most recently opened first, a search box under the list that narrows it to every
// project by name or key, and the full list at the end; on touch devices, or for keyboard users,
// the caret opens the same menu. The label is a link to where it points: the project in view, the
// list page, or the last project opened. The compact layout has no label, so there the whole
// entry opens the menu, and always on click: a desktop browser emulating a phone still reports
// `(hover: hover)`.
export function ProjectNav({ user, icon }: { user: User; icon: ReactNode }) {
  const location = useLocation();
  const navigate = useNavigate();
  const { data } = useQuery({ queryKey: ['projects'], queryFn: api.listProjects });
  const [menuOpen, setMenuOpen] = useState(false);
  const projects = data?.items;
  const compact = useMediaQuery(COMPACT_LAYOUT_QUERY);
  const menuOnHover = HOVERABLE && !compact;

  const projectMatch = matchPath('/projects/:projectId/*', location.pathname);
  const routeProjectId = projectMatch?.params.projectId;
  const inProjects = matchPath('/projects/*', location.pathname) !== null;
  const onListPage = inProjects && !projectMatch;
  // Opening any page of a project selects it, once the project list can vouch for it.
  const routeProject = projects?.find((p) => p.id === routeProjectId);
  // Switching projects from inside one keeps the section.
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

  const [query, setQuery] = useState('');
  const [searchFocused, setSearchFocused] = useState(false);
  // Index in the list of the project the arrow keys point at; -1 is none.
  const [highlight, setHighlight] = useState(-1);
  const inputRef = useRef<InputRef>(null);
  const triggerEl = useRef<HTMLDivElement>(null);
  const dismissedAt = useRef(0);
  const rowEl = useRef(new Map<string, HTMLSpanElement>());

  // Typing in the search keeps the menu open when the pointer leaves it.
  const open = menuOpen || searchFocused;

  // Reopening starts from the recent projects again.
  useEffect(() => {
    if (open) return;
    setQuery('');
    setHighlight(-1);
  }, [open]);

  const searched = query.trim().toLowerCase();
  const listed = searched
    ? searchProjects(searched, recentProjects, projects ?? [])
    : projectsForMenu(recentProjects, projects ?? []);
  // The list is a window as tall as it is when the menu opens. A search changes what is in it,
  // not how tall it is, so the search box under it stays under the pointer.
  const rows = Math.max(1, Math.min(projects?.length ?? recentProjects.length, RECENT_PROJECTS_LIMIT));

  const openKey = (key: string) => {
    const to = key === '__all' ? '/projects' : projectSectionPath(key, section);
    if (to !== location.pathname) navigate(to);
  };
  // Closes the menu and keeps it closed, until the pointer comes back or the caret is clicked.
  const dismiss = () => {
    dismissedAt.current = Date.now();
    inputRef.current?.blur();
    setMenuOpen(false);
  };
  const changeOpen = (next: boolean) => {
    if (next && Date.now() - dismissedAt.current < DISMISS_GRACE_MS) return;
    setMenuOpen(next);
  };

  const onSearchKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    // The menu must not react to what is typed in the box: not move its own focus on the arrow,
    // Home or End keys, pick its item on Enter, or close on Escape.
    event.stopPropagation();
    const { key } = event;
    if (key !== 'ArrowDown' && key !== 'ArrowUp' && key !== 'Enter' && key !== 'Escape') return;
    // Enter and Escape also end an IME composition; that must neither open a result nor close.
    if (event.nativeEvent.isComposing) return;
    event.preventDefault();
    if (key === 'ArrowDown' || key === 'ArrowUp') {
      if (!listed.length) return;
      const next =
        key === 'ArrowDown' ? (highlight + 1) % listed.length : (highlight <= 0 ? listed.length : highlight) - 1;
      setHighlight(next);
      // The row may sit outside the list's window.
      rowEl.current.get(listed[next].id)?.closest('li')?.scrollIntoView({ block: 'nearest' });
    } else if (key === 'Enter') {
      const target = listed[Math.max(highlight, 0)];
      if (target) {
        dismiss();
        openKey(target.id);
      }
    } else if (query) {
      setQuery('');
    } else {
      dismiss();
    }
  };

  const items: MenuProps['items'] = [
    {
      key: '__projects',
      type: 'group',
      children: listed.length
        ? listed.map((item, index) => ({
            key: item.id,
            // The menu's own hover look, for the row the arrow keys point at.
            className: index === highlight ? 'ant-dropdown-menu-item-active' : undefined,
            label: (
              <span
                className="niuma-scope-option"
                ref={(el) => {
                  if (el) rowEl.current.set(item.id, el);
                  else rowEl.current.delete(item.id);
                }}
                onMouseEnter={() => setHighlight(index)}
              >
                <span className="niuma-key">{item.key}</span>
                <span className="niuma-scope-option-name">{item.name}</span>
              </span>
            ),
          }))
        : [
            {
              key: '__empty',
              disabled: true,
              className: 'niuma-project-menu-empty',
              label: searched ? '没有匹配的项目' : '还没有项目',
            },
          ],
    },
    {
      key: '__search',
      className: 'niuma-project-search-item',
      style: { padding: 0 },
      label: (
        <div
          className="niuma-project-search"
          onClick={(event) => {
            // A click on a menu item picks it and closes the menu. This one only moves focus
            // into the box; `disabled` would keep the menu open too, but the box then counts as
            // disabled for assistive technology.
            event.stopPropagation();
            inputRef.current?.focus();
          }}
        >
          <Input
            ref={inputRef}
            prefix={<SearchOutlined style={{ color: 'var(--niuma-muted)' }} />}
            allowClear
            value={query}
            placeholder="搜索项目"
            aria-label="搜索项目"
            onChange={(event) => {
              setQuery(event.target.value);
              setHighlight(-1);
            }}
            onFocus={() => setSearchFocused(true)}
            onBlur={() => {
              setSearchFocused(false);
              // Focus kept the menu open, so antd never reported the pointer coming back onto
              // it. Ask directly: the pointer being on the menu is what keeps a hover menu open.
              const popup = inputRef.current?.input?.closest('.ant-dropdown');
              if (triggerEl.current?.matches(':hover') || popup?.matches(':hover')) setMenuOpen(true);
            }}
            onKeyDown={onSearchKeyDown}
          />
        </div>
      ),
    },
    { type: 'divider' },
    { key: '__all', icon: <AppstoreOutlined />, label: '全部项目' },
  ];

  return (
    <Dropdown
      trigger={menuOnHover ? ['hover'] : ['click']}
      placement="bottomLeft"
      open={open}
      onOpenChange={changeOpen}
      menu={{
        selectable: true,
        selectedKeys,
        className: 'niuma-project-menu',
        style: { minWidth: 280, '--niuma-project-rows': rows } as CSSProperties,
        items,
        onClick: ({ key }) => openKey(key),
      }}
    >
      <div
        ref={triggerEl}
        className={`niuma-topnav-item niuma-topnav-split${inProjects ? ' is-active' : ''}`}
      >
        <NavLink
          to={target}
          className="niuma-topnav-split-main"
          onClick={(event) => {
            event.stopPropagation();
            if (compact) {
              // Nothing shows where the label leads; the icon opens the menu, which lists the rest.
              event.preventDefault();
              if (open) dismiss();
              else changeOpen(true);
              return;
            }
            // With a click trigger (touch), the bubbled click would open the menu again; and
            // navigating dismisses the menu, whether hovering or the caret opened it.
            dismiss();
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
          aria-expanded={open}
          onClick={() => setMenuOpen(true)}
        >
          <DownOutlined className="niuma-scope-caret" />
        </button>
      </div>
    </Dropdown>
  );
}
