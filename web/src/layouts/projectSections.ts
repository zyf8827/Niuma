// Sections of a project. Objects live on the scope bar; settings sit one level
// deeper under the "项目设置" menu. Paths are relative to /projects/:projectId.
export type ProjectSection = 'tickets' | 'runtime' | 'knowledge' | 'repos' | 'versions' | 'im' | 'notifications' | 'profile' | 'config' | 'memory';

interface ProjectSectionMeta {
  key: ProjectSection;
  label: string;
  path: string;
}

export const PROJECT_OBJECT_SECTIONS: ProjectSectionMeta[] = [
  { key: 'tickets', label: '工单', path: 'tickets' },
  { key: 'runtime', label: '运行状态', path: 'runtime' },
  { key: 'knowledge', label: '知识库', path: 'knowledge' },
  { key: 'repos', label: '代码仓库', path: 'repos' },
  { key: 'versions', label: '版本迭代', path: 'versions' },
];

export const PROJECT_SETTINGS_SECTIONS: ProjectSectionMeta[] = [
  { key: 'im', label: 'IM 接入', path: 'settings/im' },
  { key: 'notifications', label: '工单通知', path: 'settings/notifications' },
  { key: 'profile', label: '项目档案', path: 'settings/profile' },
  { key: 'config', label: 'Agent 设置', path: 'settings/agents' },
  { key: 'memory', label: '角色记忆', path: 'settings/memory' },
];

export const PROJECT_SECTIONS: ProjectSectionMeta[] = [...PROJECT_OBJECT_SECTIONS, ...PROJECT_SETTINGS_SECTIONS];

export const DEFAULT_PROJECT_SECTION: ProjectSection = 'tickets';

const metaByKey = new Map(PROJECT_SECTIONS.map((item) => [item.key, item]));
const keyByPath = new Map(PROJECT_SECTIONS.map((item) => [item.path, item.key]));

export function isProjectSection(key: string | null | undefined): key is ProjectSection {
  return !!key && metaByKey.has(key as ProjectSection);
}

export function isProjectSettingsSection(key: string | null | undefined): key is ProjectSection {
  return !!key && PROJECT_SETTINGS_SECTIONS.some((item) => item.key === key);
}

export function projectSectionMeta(key: ProjectSection): ProjectSectionMeta {
  return metaByKey.get(key)!;
}

export function projectSectionPath(projectId: string, section: ProjectSection): string {
  return `/projects/${projectId}/${projectSectionMeta(section).path}`;
}

// Returns null for a path that names no section. An empty path is the default section.
export function parseProjectSectionPath(rest: string | undefined): ProjectSection | null {
  const normalized = (rest ?? '').replace(/^\/+|\/+$/g, '');
  if (!normalized) return DEFAULT_PROJECT_SECTION;
  return keyByPath.get(normalized) ?? null;
}
