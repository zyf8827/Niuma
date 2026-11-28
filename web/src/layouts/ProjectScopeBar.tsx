import { AppstoreOutlined, ArrowLeftOutlined, DownOutlined, SettingOutlined } from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { Button, Dropdown, Tooltip } from 'antd';
import { NavLink, useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import type { Project } from '../types/domain';
import {
  DEFAULT_PROJECT_SECTION,
  PROJECT_OBJECT_SECTIONS,
  PROJECT_SETTINGS_SECTIONS,
  isProjectSection,
  parseProjectSectionPath,
  projectSectionMeta,
  projectSectionPath,
} from './projectSections';

function projectLabel(project: Project) {
  return (
    <span className="mendora-scope-option">
      <span className="mendora-key">{project.key}</span>
      <span className="mendora-scope-option-name">{project.name}</span>
    </span>
  );
}

// The scope bar keeps the current project visible above every section: switch
// the project, move between its objects, or open one of its settings pages.
export function ProjectScopeBar({ projectId, rest }: { projectId: string; rest?: string }) {
  const navigate = useNavigate();
  const { data } = useQuery({ queryKey: ['projects'], queryFn: api.listProjects });
  const section = parseProjectSectionPath(rest);
  const projects = data?.items ?? [];
  const current = projects.find((p) => p.id === projectId);
  const settingsSection =
    section && PROJECT_SETTINGS_SECTIONS.some((item) => item.key === section) ? section : undefined;
  const bot = current?.agent_config?.dingtalk_bot;

  const switchTo = (key: string) => {
    if (key === '__all') {
      navigate('/projects');
      return;
    }
    if (key !== projectId) navigate(projectSectionPath(key, section ?? DEFAULT_PROJECT_SECTION));
  };

  return (
    <div className="mendora-scope">
      <div className="mendora-frame mendora-scope-inner">
        <Button
          type="text"
          size="small"
          className="mendora-scope-back"
          icon={<ArrowLeftOutlined />}
          onClick={() => navigate('/projects')}
        >
          全部项目
        </Button>

        <Dropdown
          trigger={['click']}
          menu={{
            selectable: true,
            selectedKeys: [projectId],
            style: { maxHeight: 380, overflowY: 'auto', minWidth: 240 },
            items: [
              { key: '__all', icon: <AppstoreOutlined />, label: '全部项目' },
              { type: 'divider' },
              ...projects.map((p) => ({ key: p.id, label: projectLabel(p) })),
            ],
            onClick: ({ key }) => switchTo(key),
          }}
        >
          <button type="button" className="mendora-scope-switch" aria-label="切换项目">
            {current ? (
              <>
                <span className="mendora-key">{current.key}</span>
                <span className="mendora-scope-switch-name">{current.name}</span>
              </>
            ) : (
              <span className="mendora-scope-switch-name">{data ? '未找到项目' : '加载中…'}</span>
            )}
            <DownOutlined className="mendora-scope-caret" />
          </button>
        </Dropdown>

        <div className="mendora-scope-tabs">
          {PROJECT_OBJECT_SECTIONS.map((item) => (
            <NavLink
              key={item.key}
              to={projectSectionPath(projectId, item.key)}
              className={({ isActive }) => `mendora-scope-tab${isActive ? ' is-active' : ''}`}
            >
              {item.label}
            </NavLink>
          ))}

          <Dropdown
            trigger={['click']}
            menu={{
              selectable: true,
              selectedKeys: settingsSection ? [settingsSection] : [],
              items: PROJECT_SETTINGS_SECTIONS.map((item) => ({ key: item.key, label: item.label })),
              onClick: ({ key }) => {
                if (isProjectSection(key) && key !== settingsSection) navigate(projectSectionPath(projectId, key));
              },
            }}
          >
            <button
              type="button"
              className={`mendora-scope-tab mendora-scope-tab--button${settingsSection ? ' is-active' : ''}`}
              aria-haspopup="menu"
            >
              <SettingOutlined className="mendora-scope-tab-icon" />
              {settingsSection ? projectSectionMeta(settingsSection).label : '项目设置'}
              <DownOutlined className="mendora-scope-caret" />
            </button>
          </Dropdown>
        </div>

        {current && (
          <Tooltip title={bot?.enabled ? `钉钉机器人 · ${bot.mode === 'stream' ? 'Stream 长连接' : 'HTTP 回调'}` : '钉钉接入沿用系统默认'}>
            <NavLink
              to={projectSectionPath(projectId, 'dingtalk')}
              className={`mendora-scope-bot${bot?.enabled ? ' mendora-scope-bot--on' : ''}`}
            >
              <span className="mendora-beacon">
                <span className="mendora-beacon-dot" />
              </span>
              {bot?.enabled ? '钉钉机器人' : '钉钉 · 系统默认'}
            </NavLink>
          </Tooltip>
        )}
      </div>
    </div>
  );
}
