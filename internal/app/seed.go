package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"mendora/internal/auth"
	"mendora/internal/domain"
	"mendora/internal/harness/memory"
	"mendora/internal/knowledge/builtin"
	"mendora/internal/store"
)

const (
	// BootstrapAdminUsername is the local super admin created on an empty deployment.
	BootstrapAdminUsername = "admin"
	// BootstrapAdminPassword is the initial password. An existing super admin keeps theirs.
	BootstrapAdminPassword = "admin123"
)

// EnsureBootstrapAdmin inserts admin/admin123 when the store has no super admin.
// A later start does not reset that password. created is true only when this call inserts the user.
func EnsureBootstrapAdmin(ctx context.Context, st store.Store) (bool, error) {
	users, err := st.ListUsers(ctx)
	if err != nil {
		return false, err
	}
	for _, u := range users {
		if u.Role == domain.RoleSuperAdmin {
			return false, nil
		}
	}
	if _, err := st.GetUserByUsername(ctx, BootstrapAdminUsername); err == nil {
		return false, fmt.Errorf("bootstrap admin: username %s exists but no super admin", BootstrapAdminUsername)
	} else if !errors.Is(err, store.ErrNotFound) {
		return false, err
	}

	hash, err := auth.HashPassword(BootstrapAdminPassword)
	if err != nil {
		return false, err
	}
	now := time.Now().UTC()
	err = st.CreateUser(ctx, &domain.User{
		ID: domain.NewID("usr"), Username: BootstrapAdminUsername, DisplayName: "系统管理员",
		PasswordHash: hash, Role: domain.RoleSuperAdmin, Active: true, CreatedAt: now, UpdatedAt: now,
	})
	if errors.Is(err, store.ErrConflict) {
		users, err = st.ListUsers(ctx)
		if err != nil {
			return false, err
		}
		for _, u := range users {
			if u.Role == domain.RoleSuperAdmin {
				return false, nil
			}
		}
		return false, fmt.Errorf("bootstrap admin: username %s exists but no super admin", BootstrapAdminUsername)
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// SeedDevData populates initial local users, a sample project, role memories, sample KB articles, and representative tickets
// covering all key states (HITL tech assist, confirmed bug, answered dual-view, and human-silenced).
func SeedDevData(ctx context.Context, st store.Store, mem *memory.Manager, kb *builtin.Service) error {
	now := time.Now().UTC()

	adminHash, _ := auth.HashPassword(BootstrapAdminPassword)
	devHash, _ := auth.HashPassword("dev123")
	_ = st.CreateUser(ctx, &domain.User{
		ID: domain.NewID("usr"), Username: BootstrapAdminUsername, DisplayName: "系统管理员",
		PasswordHash: adminHash, Role: domain.RoleSuperAdmin, Active: true, CreatedAt: now, UpdatedAt: now,
	})
	_ = st.CreateUser(ctx, &domain.User{
		ID: domain.NewID("usr"), Username: "dev1", DisplayName: "张工（研发）",
		PasswordHash: devHash, Role: domain.RoleEngineer, DingTalkUserID: "staff_zhang", Active: true, CreatedAt: now, UpdatedAt: now,
	})

	prj := &domain.Project{
		ID:          domain.NewID("prj"),
		Key:         "ERP",
		Name:        "企业 ERP 订单与库存平台",
		Description: "包含前端订单工作台与后端订单/库存/结算微服务",
		ProfileMD:   "# 项目档案\n\n- **业务范围**：销售订单提交、库存预占、发货与对账。\n- **核心模块**：`order-service`（订单）、`inventory-service`（库存）、`erp-web`（前端）。\n- **排查原则**：严禁猜测，必须以代码快照与日志/只读库查询为客观证据。",
		AgentConfig: domain.DefaultProjectAgentConfig(),
		Status:      "active",
		CreatedAt:   now.Add(-48 * time.Hour),
		UpdatedAt:   now,
	}
	if err := st.CreateProject(ctx, prj); err != nil {
		return nil // already seeded
	}

	for _, role := range []domain.AgentRole{domain.AgentRoleDispatcher, domain.AgentRoleTicket, domain.AgentRoleCurator} {
		sha, err := mem.SaveHuman(ctx, prj.Key, role, memory.DefaultTemplate(role), "system", "init default role memory")
		if err == nil {
			_ = st.RecordMemoryChange(ctx, &domain.AgentMemoryChange{
				ID: domain.NewID("mchg"), ProjectID: prj.ID, Role: role, GitCommit: sha,
				Actor: "system", Summary: "初始化默认私有记忆", CreatedAt: now,
			})
		}
	}

	if kb != nil {
		_, _ = kb.Write(prj.Key, "known-issues/order-export-oom.md", `---
id: kb_export_oom
type: known_issue
title: 批量导出超过 1 万条订单提示系统繁忙
tags: [订单, 导出, 内存溢出]
modules: [order-service]
symptoms: ["导出订单系统繁忙", "1万条导出失败"]
status: active
confidence: high
sources: [ERP-2]
author: curator
updated_at: 2026-11-26
---

## 现象
单次导出超过 1 万条订单明细时页面提示系统繁忙。

## 原因
导出服务未采用流式写入，一次性全量加载导致内存超限（internal/export/excel.go:58-76）。

## 临时规避建议（非技术视角）
建议缩短筛选时间范围，单次导出控制在 5000 条以内分批下载。
`, "system", "seed known issue")

		_, _ = kb.Write(prj.Key, "runbooks/wms-sync-stuck.md", `---
id: kb_wms_stuck
type: runbook
title: 调拨单同步 WMS 卡在“处理中”排查手册
tags: [调拨单, WMS, 同步]
modules: [order-service, wms-gateway]
status: active
confidence: high
author: human:dev1
updated_at: 2026-11-26
---

## 排查步骤
1. 先核实 erp-backend 代码快照中同步事件是否正常发出。
2. 如订单侧正常，由于 WMS 网关日志未接入只读库，**优先通过技术协助（HITL）向研发请求对应时间段的 wms-gateway.log**，不要猜测或直接转人工。
`, "system", "seed runbook")
	}

	// Ticket 1: waiting_tech_assist (HITL)
	t1Num, _ := st.NextTicketNumber(ctx, prj.ID, prj.Key)
	t1 := &domain.Ticket{
		ID:               domain.NewID("tkt"),
		ProjectID:        prj.ID,
		Number:           t1Num,
		Title:            "华东仓调拨单同步 WMS 一直显示处理中",
		Summary:          "现场售后反馈调拨单 TR-20261125-088 提交后 30 分钟仍卡在“同步中”，已核实订单侧代码状态机正常，需要研发协助提供 WMS 网关侧今日 14:00-14:30 日志。",
		Status:           domain.TicketStatusWaitingTechAssist,
		HandlingMode:     domain.HandlingModeAI,
		Kind:             "normal",
		Priority:         "P2",
		Category:         "env",
		IssueKind:        domain.IssueKindNone,
		ReporterName:     "李明（现场实施）",
		TechAssistPrompt: "已查证订单侧已发送同步事件（order/sync.go:88），当前缺少 WMS 网关回调日志，请协助上传今日 14:00-14:30 的 wms-gateway.log 或告知该单号在 WMS 侧状态。提交后我将自动继续排查。",
		RepoSnapshots:    []domain.RepoSnapshot{{RepoName: "erp-backend", Branch: "release/prod", CommitSHA: "a1b2c3d4", TakenAt: now.Add(-20 * time.Minute)}},
		LastActivityAt:   now.Add(-5 * time.Minute),
		CreatedAt:        now.Add(-20 * time.Minute),
		UpdatedAt:        now.Add(-5 * time.Minute),
	}
	_ = st.CreateTicket(ctx, t1)
	appendSeedEvent(ctx, st, t1.ID, "tech_assist_requested", "agent:ticket", map[string]any{
		"questions":      []string{"请确认单号 TR-20261125-088 在 WMS 网关是否收到推送？"},
		"needed_files":   []string{"wms-gateway.log (14:00-14:30)"},
		"verified_facts": []string{"已通过 erp-backend@a1b2c3d4 核实同步任务正常发出且无异常重试"},
	}, now.Add(-5*time.Minute))

	// Ticket 2: confirmed_issue (BUG awaiting fixed_version)
	t2Num, _ := st.NextTicketNumber(ctx, prj.ID, prj.Key)
	t2 := &domain.Ticket{
		ID:              domain.NewID("tkt"),
		ProjectID:       prj.ID,
		Number:          t2Num,
		Title:           "批量导出 1 万条以上订单明细时页面提示系统繁忙",
		Summary:         "已通过代码快照与日志确认为导出接口同步拼接内存溢出缺陷，已通知研发排期修复。",
		Status:          domain.TicketStatusConfirmedIssue,
		HandlingMode:    domain.HandlingModeAI,
		Kind:            "normal",
		Priority:        "P2",
		Category:        "bug",
		IssueKind:       domain.IssueKindBug,
		AffectedVersion: "erp-backend@a1b2c3d4",
		ReporterName:    "王芳（售后）",
		AIConclusion: &domain.Conclusion{
			Summary:       "订单导出未流式分批写入，超过 10000 行触发内存上限",
			Category:      "bug",
			IssueKind:     domain.IssueKindBug,
			VerifiedFacts: []string{"源码 export/excel.go:64 将全量行一次性加载进内存切片", "附件截图显示导出的日期区间共 14280 条记录"},
			Evidence: []domain.Evidence{
				{Type: "code", Repo: "erp-backend", Path: "internal/export/excel.go", Lines: "58-76", Commit: "a1b2c3d4", Excerpt: "rows := make([][]string, 0, len(allOrders))"},
				{Type: "log", FileID: "f_export_err", Lines: "412-418", Excerpt: "runtime: out of memory"},
			},
			RootCause:     "导出服务使用一次性全量查询与内存构建工作簿，数据量超过 1 万条时触发容器 OOM。",
			SolutionTech:  "改为游标分页查询 + excelize StreamWriter 流式写入，建议目标修复版本 v2.4.1。",
			UserAdvice:    "已核实这是系统导出功能的问题，并已通知技术团队安排修复。目前建议您先按较短的时间范围（例如每次选 3 天以内、单次不超过 5000 条记录）分批导出，即可正常下载。",
			Confidence:    "high",
			AffectedScope: "所有单次导出超过 1 万条订单的场景",
		},
		RepoSnapshots:  []domain.RepoSnapshot{{RepoName: "erp-backend", Branch: "release/prod", CommitSHA: "a1b2c3d4", TakenAt: now.Add(-2 * time.Hour)}},
		LastActivityAt: now.Add(-30 * time.Minute),
		CreatedAt:      now.Add(-2 * time.Hour),
		UpdatedAt:      now.Add(-30 * time.Minute),
	}
	_ = st.CreateTicket(ctx, t2)
	appendSeedEvent(ctx, st, t2.ID, "issue_confirmed", "agent:ticket", map[string]any{
		"issue_kind":       "bug",
		"affected_version": "erp-backend@a1b2c3d4",
	}, now.Add(-30*time.Minute))

	// Sample Agent Run + Events for Ticket 2
	runID := domain.NewID("arun")
	ended := now.Add(-31 * time.Minute)
	_ = st.CreateAgentRun(ctx, &domain.AgentRun{
		ID: runID, ProjectID: prj.ID, TicketID: t2.ID, Role: domain.AgentRoleTicket,
		Model: "deepseek-chat", Trigger: "ticket.created", Status: "completed",
		StopReason: "yield", TokensIn: 14200, TokensOut: 1850,
		StartedAt: now.Add(-35 * time.Minute), EndedAt: &ended,
	})
	appendAgentEvt(ctx, st, runID, 1, "tool_call", map[string]any{"name": "grep", "arguments": `{"pattern":"ExportOrders","path":"/repos/erp-backend"}`}, now.Add(-34*time.Minute))
	appendAgentEvt(ctx, st, runID, 2, "tool_result", map[string]any{"name": "grep", "output": "internal/export/excel.go:58: func ExportOrders(...)"}, now.Add(-33*time.Minute))
	appendAgentEvt(ctx, st, runID, 3, "tool_call", map[string]any{"name": "submit_conclusion", "arguments": `{"issue_kind":"bug","confidence":"high","evidence_count":2}`}, now.Add(-32*time.Minute))
	appendAgentEvt(ctx, st, runID, 4, "tool_result", map[string]any{"name": "submit_conclusion", "output": "EvidenceGuard passed; marked confirmed_issue and notified engineering"}, now.Add(-31*time.Minute))
	_ = st.AppendLLMCall(ctx, &domain.LLMCall{
		ID: domain.NewID("lcall"), ProjectID: prj.ID, TicketID: t2.ID, RunID: runID,
		Role: domain.AgentRoleTicket, Profile: "strong", Model: "deepseek-chat",
		TokensIn: 14200, CachedTokensIn: 9600, TokensOut: 1850, CreatedAt: ended,
	})
	_ = st.AppendLLMCall(ctx, &domain.LLMCall{
		ID: domain.NewID("lcall"), ProjectID: prj.ID, Role: domain.AgentRoleDispatcher,
		Profile: "fast", Model: "qwen-plus", TokensIn: 800, CachedTokensIn: 512, TokensOut: 120,
		CreatedAt: now.Add(-time.Hour),
	})

	// Ticket 3: human_handling (AI completely silenced)
	t3Num, _ := st.NextTicketNumber(ctx, prj.ID, prj.Key)
	t3 := &domain.Ticket{
		ID:             domain.NewID("tkt"),
		ProjectID:      prj.ID,
		Number:         t3Num,
		Title:          "客户月结对账金额与上月结转差 0.02 元",
		Summary:        "命中调度 Agent Pinned 规则（财务对账差异直接转人工），已通知研发认领，AI 已彻底静默。",
		Status:         domain.TicketStatusHumanHandling,
		HandlingMode:   domain.HandlingModeHuman,
		Kind:           "normal",
		Priority:       "P1",
		Category:       "data",
		IssueKind:      domain.IssueKindNone,
		ReporterName:   "陈财务",
		AssigneeName:   "张工（研发）",
		LastActivityAt: now.Add(-15 * time.Minute),
		CreatedAt:      now.Add(-50 * time.Minute),
		UpdatedAt:      now.Add(-15 * time.Minute),
	}
	_ = st.CreateTicket(ctx, t3)
	appendSeedEvent(ctx, st, t3.ID, "status_changed", "agent:dispatcher", map[string]any{
		"to": "escalated", "handling_mode": "human", "reason": "命中 Pinned 规则：财务对账差异立即转人工，AI 彻底停止回复",
	}, now.Add(-48*time.Minute))

	return nil
}

func appendSeedEvent(ctx context.Context, st store.Store, ticketID, typ, actor string, payload any, ts time.Time) {
	raw, _ := json.Marshal(payload)
	_ = st.AppendTicketEvent(ctx, &domain.TicketEvent{
		ID: domain.NewID("tevt"), TicketID: ticketID, Type: typ, Actor: actor, Payload: raw, CreatedAt: ts,
	})
}

func appendAgentEvt(ctx context.Context, st store.Store, runID string, seq int, typ string, payload any, ts time.Time) {
	raw, _ := json.Marshal(payload)
	_ = st.AppendAgentEvent(ctx, &domain.AgentEvent{
		ID: domain.NewID("aevt"), RunID: runID, Seq: seq, Type: typ, Payload: raw, CreatedAt: ts,
	})
}
