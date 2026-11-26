import { json } from '@codemirror/lang-json';
import { markdown } from '@codemirror/lang-markdown';
import { EditorView } from '@codemirror/view';
import CodeMirror from '@uiw/react-codemirror';
import { useCallback, useMemo, useState } from 'react';

function toCssSize(size: number | string): string {
  return typeof size === 'number' ? `${size}px` : size;
}

export interface CodeEditorProps {
  value?: string;
  onChange?: (value: string) => void;
  placeholder?: string;
  readOnly?: boolean;
  minHeight?: number | string;
  maxHeight?: number | string;
  language?: 'markdown' | 'json' | 'plain';
  id?: string;
}

export function CodeEditor({
  value,
  onChange,
  placeholder,
  readOnly = false,
  minHeight = 160,
  maxHeight,
  language = 'markdown',
  id,
}: CodeEditorProps) {
  const [focused, setFocused] = useState(false);
  const handleChange = useCallback(
    (next: string) => {
      onChange?.(next);
    },
    [onChange],
  );
  const basicSetup = useMemo(
    () => ({
      lineNumbers: true,
      foldGutter: true,
      highlightActiveLine: !readOnly,
      highlightActiveLineGutter: !readOnly,
    }),
    [readOnly],
  );
  const extensions = useMemo(() => {
    const theme = EditorView.theme({
      '&': {
        backgroundColor: readOnly ? '#fafafa' : '#fff',
        color: 'rgba(0, 0, 0, 0.88)',
        fontSize: '14px',
      },
      '&.cm-focused': {
        outline: 'none',
      },
      '.cm-scroller': {
        fontFamily:
          'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", monospace',
      },
      '.cm-content': {
        padding: '6px 11px',
      },
      '.cm-gutters': {
        backgroundColor: '#fafafa',
        color: 'rgba(0, 0, 0, 0.45)',
        borderRight: '1px solid #f0f0f0',
        paddingRight: '4px',
      },
      '.cm-activeLine': {
        backgroundColor: '#f5f9ff',
      },
      '.cm-activeLineGutter': {
        backgroundColor: '#f5f9ff',
      },
      '.cm-placeholder': {
        color: 'rgba(0, 0, 0, 0.25)',
      },
    });
    const lang = language === 'markdown' ? markdown() : language === 'json' ? json() : null;
    return lang ? [EditorView.lineWrapping, theme, lang] : [EditorView.lineWrapping, theme];
  }, [language, readOnly]);

  return (
    <div
      id={id}
      style={{
        border: `1px solid ${focused && !readOnly ? '#1677ff' : '#d9d9d9'}`,
        borderRadius: 6,
        overflow: 'hidden',
        background: readOnly ? '#fafafa' : '#fff',
        boxShadow: focused && !readOnly ? '0 0 0 2px rgba(5, 145, 255, 0.1)' : 'none',
        transition: 'border-color 0.2s, box-shadow 0.2s',
      }}
    >
      <CodeMirror
        value={value ?? ''}
        placeholder={placeholder}
        readOnly={readOnly}
        editable={!readOnly}
        minHeight={toCssSize(minHeight)}
        maxHeight={maxHeight === undefined ? undefined : toCssSize(maxHeight)}
        basicSetup={basicSetup}
        extensions={extensions}
        onChange={handleChange}
        onFocus={() => setFocused(true)}
        onBlur={() => setFocused(false)}
      />
    </div>
  );
}
