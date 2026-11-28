import { AppstoreOutlined, ArrowLeftOutlined, DownOutlined, SettingOutlined } from '@ant-design/icons';
import { useQuery } from '@tanstack/react-query';
import { Button, Dropdown, Tooltip } from 'antd';
import { NavLink, useNavigate } from 'react-router-dom';
import { api } from '../api/client';
import type { Project } from '../types/domain';
import {
  DEFAULT_PROJECT_SECTION,
  PROJECT_OBJECT_SECTIONS,
  isProjectSettingsSection,
  parseProjectSectionPath,
  projectSectionPath,
} from './projectSections';

function projectLabel(project: Project) {
  return (
    <span className="niuma-scope-option">
      <span className="niuma-key">{project.key}</span>
      <span className="niuma-scope-option-name">{project.name}</span>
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
  const settingsSection = isProjectSettingsSection(section) ? section : undefined;
  const bot = current?.agent_config?.dingtalk_bot;

  const switchTo = (key: string) => {
    if (key === '__all') {
      navigate('/projects');
      return;
    }
    if (key !== projectId) navigate(projectSectionPath(key, section ?? DEFAULT_PROJECT_SECTION));
  };

  return (
    <div className="niuma-scope">
      <div className="niuma-frame niuma-scope-inner">
        <Button
          type="text"
          size="small"
          className="niuma-scope-back"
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
          <button type="button" className="niuma-scope-switch" aria-label="切换项目">
            {current ? (
              <>
                <span className="niuma-key">{current.key}</span>
                <span className="niuma-scope-switch-name">{current.name}</span>
              </>
            ) : (
              <span className="niuma-scope-switch-name">{data ? '未找到项目' : '加载中…'}</span>
            )}
            <DownOutlined className="niuma-scope-caret" />
          </button>
        </Dropdown>

        <div className="niuma-scope-tabs">
          {PROJECT_OBJECT_SECTIONS.map((item) => (
            <NavLink
              key={item.key}
              to={projectSectionPath(projectId, item.key)}
              className={({ isActive }) => `niuma-scope-tab${isActive ? ' is-active' : ''}`}
            >
              {item.label}
            </NavLink>
          ))}

          {/* Settings live behind a left menu on the page itself (see ProjectDetailPage);
              this tab just opens the first settings page. */}
          <NavLink
            to={projectSectionPath(projectId, 'dingtalk')}
            className={`niuma-scope-tab${settingsSection ? ' is-active' : ''}`}
          >
            <SettingOutlined className="niuma-scope-tab-icon" />
            项目设置
          </NavLink>
        </div>

        {current && (
          <Tooltip title={bot?.enabled ? `钉钉机器人 · ${bot.mode === 'stream' ? 'Stream 长连接' : 'HTTP 回调'}` : '钉钉接入沿用系统默认'}>
            <NavLink
              to={projectSectionPath(projectId, 'dingtalk')}
              className={`niuma-scope-bot${bot?.enabled ? ' niuma-scope-bot--on' : ''}`}
            >
              <span className="niuma-beacon">
                <span className="niuma-beacon-dot" />
              </span>
              {bot?.enabled ? '钉钉机器人' : '钉钉 · 系统默认'}
            </NavLink>
          </Tooltip>
        )}
      </div>
    </div>
  );
}
