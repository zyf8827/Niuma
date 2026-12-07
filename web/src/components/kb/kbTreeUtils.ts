export interface KBTreeDoc {
  path: string;
  meta: {
    title: string;
    type: string;
    status?: string;
    confidence?: string;
    sources?: string[];
  };
}

export interface KBTreeNode {
  key: string;
  title: string;
  isLeaf: boolean;
  selectable?: boolean;
  children?: KBTreeNode[];
}

export const KB_DOC_TYPES = [
  { value: 'faq', label: '常见问题' },
  { value: 'runbook', label: '排查手册' },
  { value: 'known_issue', label: '已知问题' },
  { value: 'module', label: '模块说明' },
  { value: 'environment', label: '环境说明' },
] as const;

const EXTRA_TYPE_LABELS: Record<string, string> = {
  glossary: '术语',
};

export function kbTypeLabel(type: string): string {
  return KB_DOC_TYPES.find((item) => item.value === type)?.label ?? EXTRA_TYPE_LABELS[type] ?? type;
}

interface FolderBucket {
  name: string;
  path: string;
  folders: Map<string, FolderBucket>;
  files: KBTreeDoc[];
}

function fileLabel(doc: KBTreeDoc): string {
  const title = doc.meta.title.trim();
  if (title) return title;
  const name = doc.path.split('/').pop();
  return name || doc.path;
}

function compareText(a: string, b: string): number {
  return a.localeCompare(b, 'zh', { numeric: true, sensitivity: 'base' });
}

/** Drop a leading YAML frontmatter block and return the document body. */
export function stripFrontmatter(md: string): string {
  const source = md.replace(/^\uFEFF/, '');
  const normalized = source.replace(/\r\n/g, '\n');
  if (!normalized.startsWith('---\n')) return source;
  const rest = normalized.slice(4);
  const closed = rest.indexOf('\n---\n');
  if (closed >= 0) return rest.slice(closed + 5).trim();
  if (rest.endsWith('\n---')) return '';
  return source;
}

/** Append `.md` and reject paths the knowledge base will not accept. */
export function normalizeDocPath(input: string): string {
  let path = input.trim().replace(/\\/g, '/').replace(/^\/+/, '');
  if (!path) throw new Error('请填写文档路径');
  if (path.endsWith('/')) throw new Error('请使用类似 faq/new-doc.md 的相对路径');
  if (!path.toLowerCase().endsWith('.md')) path += '.md';
  const parts = path.split('/');
  const invalid =
    path.startsWith('..') ||
    path.startsWith('.git') ||
    parts.some((part) => part === '' || part === '.' || part === '..');
  if (invalid) throw new Error('请使用类似 faq/new-doc.md 的相对路径');
  return path;
}

const ENTRY_SKELETON = '**摘要**：\n\n## 现场现象的说法\n- 状态：\n- 影响：\n- 原因：\n- 处置：\n- 证据：\n';

/** Body skeletons per entry type, in the heading order the knowledge base spec fixes. */
const BODY_SKELETONS: Record<string, string> = {
  faq: '在这里用一两句话写出结论。\n\n## 适用条件\n\n## 操作步骤\n\n## 不要做\n\n## 何时转人工\n\n## 依据\n',
  runbook: '在这里用一两句话说明这个流程解决什么问题。\n\n## 适用场景\n\n## 判断\n\n## 步骤\n\n## 取证\n\n## 反馈\n\n## 不要做\n',
  known_issue: ENTRY_SKELETON,
  environment: ENTRY_SKELETON,
  module: '在这里用一两句话概述这个主题。\n\n## 子主题\n',
  glossary: '在这里说明这张表怎么用。\n\n| 说法 | 指的是 | 去查 |\n| --- | --- | --- |\n',
};

/** Quote a string the way YAML needs it; anything that could be read as another type or break the line is quoted. */
function yamlScalar(value: string): string {
  if (
    value === '' ||
    value !== value.trim() ||
    /^(?:true|false|null|yes|no|~)$/i.test(value) ||
    /^-?\d+(?:\.\d+)?$/.test(value) ||
    /[:#\n\r&*!|>%@`"'\\[\]{},?]/.test(value)
  ) {
    return JSON.stringify(value);
  }
  return value;
}

function today(): string {
  const date = new Date();
  const month = String(date.getMonth() + 1).padStart(2, '0');
  const day = String(date.getDate()).padStart(2, '0');
  return `${date.getFullYear()}-${month}-${day}`;
}

/**
 * Starting content of a new entry: the frontmatter in the field order the
 * knowledge base spec fixes, then the body skeleton of the entry's type.
 * The list fields are left empty for the author to fill in.
 */
export function buildInitialMarkdown(input: {
  projectKey: string;
  path: string;
  title: string;
  type: string;
  author: string;
}): string {
  const base = input.path.slice(input.path.lastIndexOf('/') + 1).replace(/\.md$/i, '');
  const slug = base.toLowerCase().replace(/[^a-z0-9]+/g, '_').replace(/^_|_$/g, '');
  const id = `kb_${input.projectKey.toLowerCase()}_${input.type}_${slug || Date.now().toString(36)}`;
  const author = input.author ? `human:${input.author}` : '';
  return `---
id: ${id}
type: ${input.type}
title: ${yamlScalar(input.title)}
tags: []
symptoms: []
modules: []
status: active
confidence: high
sources: []
author: ${/^[A-Za-z0-9_.@-]+$/.test(input.author) ? author : yamlScalar(author)}
updated_at: ${today()}
---

${BODY_SKELETONS[input.type] ?? BODY_SKELETONS.faq}`;
}

function matchesKeyword(doc: KBTreeDoc, tokens: string[]): boolean {
  if (tokens.length === 0) return true;
  const haystack = `${doc.path}\n${doc.meta.title}\n${doc.meta.type}\n${kbTypeLabel(doc.meta.type)}`.toLowerCase();
  return tokens.every((token) => haystack.includes(token));
}

function buildLevel(folder: FolderBucket): { nodes: KBTreeNode[]; count: number } {
  const folders = [...folder.folders.values()].sort((a, b) => compareText(a.name, b.name));
  const files = [...folder.files].sort((a, b) => compareText(fileLabel(a), fileLabel(b)) || compareText(a.path, b.path));
  const built = folders.map((child) => ({ child, ...buildLevel(child) }));
  const count = files.length + built.reduce((sum, item) => sum + item.count, 0);
  const nodes: KBTreeNode[] = [
    ...built.map((item) => ({
      key: `dir:${item.child.path}`,
      title: `${item.child.name}（${item.count}）`,
      isLeaf: false,
      selectable: false,
      children: item.nodes,
    })),
    ...files.map((doc) => ({
      key: doc.path,
      title: fileLabel(doc),
      isLeaf: true,
    })),
  ];
  return { nodes, count };
}

/** Nest a flat document list into a directory tree. Folders stay before files. */
export function buildKBTree(docs: KBTreeDoc[], keyword = ''): KBTreeNode[] {
  const tokens = keyword.trim().toLowerCase().split(/\s+/).filter(Boolean);
  const root: FolderBucket = { name: '', path: '', folders: new Map(), files: [] };
  const seen = new Set<string>();

  for (const doc of docs) {
    const path = doc.path.trim().replace(/\\/g, '/').replace(/^\/+|\/+$/g, '');
    if (!path || seen.has(path) || !matchesKeyword(doc, tokens)) continue;
    seen.add(path);
    const parts = path.split('/');
    let cursor = root;
    for (let i = 0; i < parts.length - 1; i += 1) {
      const name = parts[i];
      const folderPath = parts.slice(0, i + 1).join('/');
      let next = cursor.folders.get(name);
      if (!next) {
        next = { name, path: folderPath, folders: new Map(), files: [] };
        cursor.folders.set(name, next);
      }
      cursor = next;
    }
    cursor.files.push({ ...doc, path });
  }

  return buildLevel(root).nodes;
}

export function collectFolderKeys(nodes: KBTreeNode[]): string[] {
  const keys: string[] = [];
  const walk = (list: KBTreeNode[]) => {
    for (const node of list) {
      if (!node.isLeaf) {
        keys.push(node.key);
        if (node.children?.length) walk(node.children);
      }
    }
  };
  walk(nodes);
  return keys;
}
