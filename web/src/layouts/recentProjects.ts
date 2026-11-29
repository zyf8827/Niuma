import type { Project, User } from '../types/domain';

// The projects an account opened most recently, newest first. They are kept in localStorage
// under the account, so the top bar can name the last project before the project list arrives,
// and again on the next login.
export interface RecentProject {
  id: string;
  key: string;
  name: string;
}

export const RECENT_PROJECTS_LIMIT = 5;

const STORAGE_PREFIX = 'niuma:recent-projects:';

function storageKey(user: User) {
  return `${STORAGE_PREFIX}${user.id}`;
}

function parse(raw: string | null): RecentProject[] {
  let items: unknown;
  try {
    items = JSON.parse(raw ?? '[]');
  } catch {
    return [];
  }
  if (!Array.isArray(items)) return [];
  return items.flatMap((item: any) => {
    if (typeof item?.id !== 'string') return [];
    return [{ id: item.id, key: String(item.key ?? ''), name: String(item.name ?? '') }];
  });
}

// Returns an empty list when storage is blocked: the recents then last for the session only.
export function loadRecentProjects(user: User): RecentProject[] {
  try {
    return parse(window.localStorage.getItem(storageKey(user)));
  } catch {
    return [];
  }
}

export function saveRecentProjects(user: User, items: RecentProject[]) {
  try {
    window.localStorage.setItem(storageKey(user), JSON.stringify(items));
  } catch {
    // A full or blocked storage only means the list is not kept for the next login.
  }
}

// Puts a project first and caps the list. Returns the same array when it already leads.
export function withRecentProject(items: RecentProject[], project: Pick<Project, 'id' | 'key' | 'name'>): RecentProject[] {
  const [head] = items;
  if (head?.id === project.id && head.key === project.key && head.name === project.name) return items;
  const current: RecentProject = { id: project.id, key: project.key, name: project.name };
  return [current, ...items.filter((item) => item.id !== current.id)].slice(0, RECENT_PROJECTS_LIMIT);
}

// The recent projects first, then the others in list order.
function recentFirst(items: RecentProject[], projects: Pick<Project, 'id' | 'key' | 'name'>[]): RecentProject[] {
  const recent = new Set(items.map((item) => item.id));
  return [...items, ...projects.filter((project) => !recent.has(project.id))];
}

// The menu lists at most the limit: the recent projects first, then the rest in list order.
export function projectsForMenu(items: RecentProject[], projects: Project[]): RecentProject[] {
  return recentFirst(items, projects).slice(0, RECENT_PROJECTS_LIMIT);
}

// Every project whose key or name contains the query, already lower-cased, the recent projects
// first. Nothing is cut off: the menu scrolls the list instead.
export function searchProjects(query: string, items: RecentProject[], projects: Project[]): RecentProject[] {
  const matches = (project: Pick<Project, 'key' | 'name'>) =>
    project.key.toLowerCase().includes(query) || project.name.toLowerCase().includes(query);
  return recentFirst(items.filter(matches), projects.filter(matches));
}

// Drops projects that no longer exist and takes their current key and name. Returns the same
// array when nothing changed.
export function reconcileRecentProjects(items: RecentProject[], projects: Project[]): RecentProject[] {
  const byId = new Map(projects.map((project) => [project.id, project]));
  let changed = false;
  const next = items.flatMap((item) => {
    const project = byId.get(item.id);
    if (!project || project.key !== item.key || project.name !== item.name) changed = true;
    return project ? [{ id: project.id, key: project.key, name: project.name }] : [];
  });
  return changed ? next : items;
}
