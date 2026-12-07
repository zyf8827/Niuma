// Package kbspec holds the knowledge base structure rules in the form every
// writer of knowledge entries needs them: one prompt for the models that author
// entries, and the values for the code that renders their output.
//
// The prose twin of Prompt is docs/agents/知识库结构规范.md. Change the two
// together: the document explains the rules to people, Prompt states them to
// the curator and the KB migrator.
package kbspec

// PromptMaxRunes bounds Prompt. It is sent with every curation call and stays
// in the KB migrator's system prompt for a whole run, so it has to remain a
// summary rather than a copy of the document.
const PromptMaxRunes = 2600

// Prompt states how a knowledge base entry is structured. It says nothing about
// how the frontmatter reaches the file: the curator writes whole files itself,
// the KB migrator passes fields to write_kb_doc.
const Prompt = `## 知识库条目规范

写入知识库的每一篇条目都遵守下面的规范。背景：检索按整篇文档做词法匹配，标题、tags、symptoms 里的命中权重是正文的两倍；搜索结果只带正文前 220 字，全文要另外读。

### 目录与类型

| 目录 | type | 放什么 |
| --- | --- | --- |
| faq/ | faq | 一问一答的使用、配置、操作问题，一文一事 |
| runbooks/ | runbook | 处置流程：分流、判别、取证、反馈，一文一个流程 |
| known-issues/ | known_issue | 产品缺陷与已知限制，按现场现象逐条写，一篇不超过 6 条 |
| environment/ | environment | 非产品问题的现场处置：硬件、操作系统、驱动、第三方软件、网络，一篇不超过 6 条 |
| modules/ | module、glossary | 产品速览、业务规则表、口径边界、术语与口语对照，一文一个主题；术语表的 type 写 glossary |

- 路径固定为「目录/文件名.md」，type 与目录一致。一篇只写一个主题，不写「大全」；正文超过 3500 字符就按主题拆成多篇。
- 文件名用小写英文加连字符，不超过 48 个字符，不含日期、版本号、客户名。已知问题按状态加前缀：fixed-（已发版修复）、fixing-（开发线已修、未发版）、open-（未修复）、unverified-（只有群内口径、没有代码可核）、limits-（设计如此或外部限制）、legacy-（很早的修复）。环境问题按类别加前缀：hardware-、os-、driver-、third-party-、network-。已有文件的路径不改，主题变了就新建文件。

### 头部字段

- title：现象加结论，不超过 40 字，带上用户会说的词。
- tags：3～8 个标准名词。
- symptoms：3～10 条现场原话短句，每条 4～16 字，不加标点、不转述；同一现象的不同说法都列上。
- modules：1～3 个模块名。
- confidence：一律 high。未经核实的内容在正文里写「群内口径」「未经核实」，不要降低 confidence：medium 和 low 会让条目在自己的主题上被排到后面。
- status：写 active；只有内容作废时才写 deprecated。
- fix_state：仅已知问题，取值 open、fixing、fixed、by_design、external。一篇里各条状态相同时才写，各条状态不同时不写。

### 正文

首段不超过 220 字，脱离上下文也能看懂，直接给结论。

- faq、runbook、module：首段之后用固定的二级标题。faq：适用条件、操作步骤、不要做、何时转人工、依据。runbook：适用场景、判断、步骤、取证、反馈、不要做。module：首段概览，加每行自包含的规则表。
- known_issue、environment（条目型）：首段以「**摘要**：」开头，列出各条的状态和版本；每个二级标题是一条现场现象；要点行只用固定标签：- 状态：、- 影响：、- 原因：、- 报错原文：、- 处置：、- 证据：、- 边界：。每条都必须有「- 处置：」，写成可以直接放进对用户答复的完整句子。已知问题文档的最后一个二级标题就是最后一条，后面不再放别的小节。

### 写作规则

1. 用现场原话。产品名、按钮名、报错原文、错误码照原样写；每条自带主语，不写「同上」「见上」和代词。
2. 修复版本只认发版：已发版的写「已修复，首个版本 X」，处置写「升级到 X 或更新即可」；只在开发线上的写「修复中（开发线已修，未发版）」，不写版本号，处置写「下个版本修复，现场遇到了仍需登记反馈」。
3. 一个事实只写一处，其他地方用知识库相对路径指到具体文件，例如「见 runbooks/triage-flow.md」。
4. 不写客户单位、地名、人名、内网地址、账号、手机号；不写带日期的更新记录。
5. 更新已有条目时保留原有有效内容和原出处：把新的现场说法加进 symptoms，把新现象加成一条，不另建重复条目。
`
