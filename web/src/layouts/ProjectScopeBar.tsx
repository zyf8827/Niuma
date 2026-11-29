import { ArrowLeftOutlined, SettingOutlined } from '@ant-design/icons';
import { Button } from 'antd';
import { NavLink, useNavigate } from 'react-router-dom';
import {
  PROJECT_OBJECT_SECTIONS,
  isProjectSettingsSection,
  parseProjectSectionPath,
  projectSectionPath,
} from './projectSections';

// The scope bar keeps the current project's sections one click away: move between its
// objects, or open one of its settings pages. The top bar's ProjectNav names the project
// and switches it.
export function ProjectScopeBar({ projectId, rest }: { projectId: string; rest?: string }) {
  const navigate = useNavigate();
  const section = parseProjectSectionPath(rest);
  const settingsSection = isProjectSettingsSection(section) ? section : undefined;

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
            to={projectSectionPath(projectId, 'im')}
            className={`niuma-scope-tab${settingsSection ? ' is-active' : ''}`}
          >
            <SettingOutlined className="niuma-scope-tab-icon" />
            项目设置
          </NavLink>
        </div>
      </div>
    </div>
  );
}
