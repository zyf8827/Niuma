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
