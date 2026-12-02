package llm

import (
	"slices"
	"strings"
)

// piMessages applies Pi's default prompt while leaving ordinary user turns verbatim.
func piMessages(messages []Message, tools []ToolDefinition) []Message {
	var prompt strings.Builder
	prompt.WriteString("你是运行在 PI 编程助手框架中的编程助手。使用可用工具帮助用户查看文件、运行命令，并在权限允许时修改代码。请完成用户消息中的任务。\n\n<tools>\n")
	hasBash, hasFileSearch, hasSnippets := false, false, false
	for _, tool := range tools {
		switch tool.Function.Name {
		case "bash":
			hasBash = true
		case "grep", "find", "ls":
			hasFileSearch = true
		}
		snippet, _, _ := strings.Cut(strings.TrimSpace(tool.Function.Description), "\n")
		if snippet != "" {
			hasSnippets = true
			prompt.WriteString("- " + tool.Function.Name + ": " + strings.TrimSpace(snippet) + "\n")
		}
	}
	if !hasSnippets {
		prompt.WriteString("（无）\n")
	}
	prompt.WriteString("</tools>\n\n<rules>\n")
	if hasBash && !hasFileSearch {
		prompt.WriteString("- 使用 bash 执行文件操作，例如用 ls 列目录、rg 搜索、find 查找文件。\n")
	}
	prompt.WriteString("- 回应应简明。\n- 涉及文件时，清楚标明路径。\n</rules>")

	if len(messages) > 0 && messages[0].Role == "system" {
		result := slices.Clone(messages)
		result[0].Content = prompt.String() + "\n\n<addendum>\n" + messages[0].Content + "\n</addendum>"
		return result
	}
	return append([]Message{{Role: "system", Content: prompt.String()}}, messages...)
}
