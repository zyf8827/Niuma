package dispatcher

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"niuma/internal/channel"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/store"
)

func TestBuildWorkbenchInput_ShowsFilenamesPendingAndTicketHints(t *testing.T) {
	now := time.Date(2026, 12, 10, 11, 4, 0, 0, time.UTC)
	tickets := []*domain.Ticket{{
		ID:             "tkt_4",
		Number:         "TJ-4",
		Status:         domain.TicketStatusWaitingInfo,
		HandlingMode:   domain.HandlingModeAI,
		ReporterID:     "u_1",
		ReporterName:   "张三",
		Title:          "麦克风无声音",
		Summary:        "用户反馈会议室麦克风无采集信号",
		LastActivityAt: now,
	}}
	pending := []channel.InboundMessage{{
		ConvPlatformID: "cid_dm",
		ConvType:       channel.ConvDirect,
		PlatformMsgID:  "m_att_1",
		SenderID:       "u_1",
		SenderName:     "张三",
		SentAt:         now,
		Kind:           "file",
		Attachments:    []channel.InboundAttachment{{Kind: "file", FileName: "shijiazhuang_pc1.zip"}},
	}}
	hints := map[string]TicketHint{
		"tkt_4": {WaitingQuestions: []string{"请提供设备管理器截图"}},
	}

	out := buildWorkbenchInput(tickets, nil, channel.ConvDirect, "im.direct", pending, hints)
	for _, want := range []string{
		"TJ-4",
		"待补充:请提供设备管理器截图",
		"待用户确认归属的暂挂材料",
		"#m_att_1",
		"[文件: shijiazhuang_pc1.zip]",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in workbench output:\n%s", want, out)
		}
	}
}

func TestOrchestrator_ClarifyAndDiscardPendingMaterial(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_clarify", Key: "TJ", Name: "听鉴", AgentConfig: domain.DefaultProjectAgentConfig()}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	tk := &domain.Ticket{
		ID: "tkt_4", ProjectID: prj.ID, Number: "TJ-4", Title: "麦克风无声音",
		Status: domain.TicketStatusWaitingInfo, HandlingMode: domain.HandlingModeAI,
		ReporterID: "u_1", ReporterName: "张三", ConversationID: "cid_dm",
		SourceChannel: domain.IMDingTalk, ConversationType: string(channel.ConvDirect),
	}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}

	// Step 1: Bare attachment arrives and dispatcher calls clarify_pending_material.
	sender := &captureMentionsSender{}
	var marked []string
	var action string
	orch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
			return toolCallResponse("clarify_pending_material", `{"message_ids":["m_file_1"],"question":"收到您发送的文件 pc1_log.zip，请问这是用于补充工单 TJ-4（麦克风无声音），还是需要新建一个工单？"}`), nil
		},
	})
	bareFile := channel.InboundMessage{
		Channel: domain.IMDingTalk, ConvPlatformID: "cid_dm", ConvType: channel.ConvDirect,
		PlatformMsgID: "m_file_2", SenderID: "u_1", SenderName: "张三",
		Kind: "file", Attachments: []channel.InboundAttachment{{Kind: "file", FileName: "pc1_log.zip"}},
	}
	priorFile := channel.InboundMessage{
		Channel: domain.IMDingTalk, ConvPlatformID: "cid_dm", ConvType: channel.ConvDirect,
		PlatformMsgID: "m_file_1", SenderID: "u_1", SenderName: "张三",
		Kind: "file", Attachments: []channel.InboundAttachment{{Kind: "file", FileName: "pc2_log.zip"}},
	}
	_, _, err := orch.RunOnce(ctx, prj, "cid_dm", "fast", "im.direct", []*domain.Ticket{tk}, []channel.InboundMessage{priorFile, bareFile}, bareFile, RunOptions{
		OnMarkPending: func(_ context.Context, ids []string) { marked = append(marked, ids...) },
		OnAction: func(a, _ string) {
			if a != "replied" || action == "" {
				action = a
			}
		},
	})
	if err != nil {
		t.Fatalf("RunOnce clarify failed: %v", err)
	}
	if action != "clarify" {
		t.Fatalf("expected action=clarify, got %q", action)
	}
	if !slices.Contains(marked, "m_file_2") || !slices.Contains(marked, "m_file_1") {
		t.Fatalf("expected both file IDs marked pending, got %v", marked)
	}
	if !strings.Contains(sender.text, "TJ-4") {
		t.Fatalf("expected clarification question sent to user, got %q", sender.text)
	}
	// TJ-4 must remain untouched in waiting_info.
	afterTk, _ := st.GetTicket(ctx, tk.ID)
	if afterTk.Status != domain.TicketStatusWaitingInfo {
		t.Fatalf("expected TJ-4 status unchanged, got %s", afterTk.Status)
	}

	// Step 2: User says "发错了不用管" -> discard_pending_material clears pending without touching TJ-4.
	sender.text = ""
	var clearedAll bool
	discardOrch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
			return toolCallResponse("discard_pending_material", `{"reason":"用户表示发错了"}`), nil
		},
	})
	discardMsg := channel.InboundMessage{
		Channel: domain.IMDingTalk, ConvPlatformID: "cid_dm", ConvType: channel.ConvDirect,
		PlatformMsgID: "m_discard", SenderID: "u_1", SenderName: "张三", Text: "发错了，不用管",
	}
	if _, _, err := discardOrch.RunOnce(ctx, prj, "cid_dm", "fast", "im.direct", []*domain.Ticket{tk}, nil, discardMsg, RunOptions{
		PendingMaterials: []channel.InboundMessage{priorFile, bareFile},
		OnClearPending: func(_ context.Context, ids []string) {
			if len(ids) == 0 {
				clearedAll = true
			}
		},
	}); err != nil {
		t.Fatalf("RunOnce discard failed: %v", err)
	}
	if !clearedAll || !strings.Contains(sender.text, "已忽略") {
		t.Fatalf("expected pending discarded and confirmed, cleared=%v reply=%q", clearedAll, sender.text)
	}
}

func TestOrchestrator_AppendWithContextClearsPendingAndRecordsPrevStatus(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_app", Key: "TJ", Name: "听鉴", AgentConfig: domain.DefaultProjectAgentConfig()}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	tk := &domain.Ticket{
		ID: "tkt_wait", ProjectID: prj.ID, Number: "TJ-4", Title: "麦克风无声音",
		Status: domain.TicketStatusWaitingInfo, HandlingMode: domain.HandlingModeAI,
		ReporterID: "u_1", ReporterName: "张三", ConversationID: "cid_dm",
		SourceChannel: domain.IMDingTalk, ConversationType: string(channel.ConvDirect),
	}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}

	pendingFile := channel.InboundMessage{
		Channel: domain.IMDingTalk, ConvPlatformID: "cid_dm", ConvType: channel.ConvDirect,
		PlatformMsgID: "m_p1", SenderID: "u_1", SenderName: "张三", Kind: "file",
		Attachments: []channel.InboundAttachment{{Kind: "file", FileName: "mic.log"}},
	}
	confirmMsg := channel.InboundMessage{
		Channel: domain.IMDingTalk, ConvPlatformID: "cid_dm", ConvType: channel.ConvDirect,
		PlatformMsgID: "m_c1", SenderID: "u_1", SenderName: "张三", Text: "是 TJ-4 的",
	}

	var cleared []string
	var linkedIDs []string
	orch := NewOrchestrator(st, nil, &captureMentionsSender{}, channel.NewOutboundGuard(), &funcProvider{
		fn: func(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
			return toolCallResponse("append_to_ticket", `{"ticket_id":"tkt_wait","context_message_ids":["m_p1"]}`), nil
		},
	})
	orch.OnTicketMessageLinked = func(_ context.Context, _ *domain.Project, _ string, _ bool, msgs []channel.InboundMessage) {
		for _, m := range msgs {
			linkedIDs = append(linkedIDs, m.PlatformMsgID)
		}
	}
	if _, _, err := orch.RunOnce(ctx, prj, "cid_dm", "fast", "im.direct", []*domain.Ticket{tk}, []channel.InboundMessage{confirmMsg}, confirmMsg, RunOptions{
		PendingMaterials: []channel.InboundMessage{pendingFile},
		OnClearPending:   func(_ context.Context, ids []string) { cleared = append(cleared, ids...) },
	}); err != nil {
		t.Fatalf("RunOnce append failed: %v", err)
	}

	if !reflect.DeepEqual(cleared, []string{"m_p1"}) || !reflect.DeepEqual(linkedIDs, []string{"m_p1", "m_c1"}) {
		t.Fatalf("cleared=%v linked=%v", cleared, linkedIDs)
	}
	afterTk, _ := st.GetTicket(ctx, tk.ID)
	if afterTk.Status != domain.TicketStatusInvestigating {
		t.Fatalf("expected investigating, got %s", afterTk.Status)
	}
	events, _ := st.ListTicketEvents(ctx, tk.ID)
	if len(events) != 2 {
		t.Fatalf("expected 2 im_message events, got %d", len(events))
	}
	var payload struct {
		PrevStatus string `json:"prev_status"`
	}
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil || payload.PrevStatus != string(domain.TicketStatusWaitingInfo) {
		t.Fatalf("expected prev_status=waiting_info in payload, got %s", events[0].Payload)
	}
}

func TestOrchestrator_ReassignAndReclaimRollBackSafely(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_re", Key: "TJ", Name: "听鉴", AgentConfig: domain.DefaultProjectAgentConfig()}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().UTC().Add(-10 * time.Minute)
	answeredAt := t0.Add(2 * time.Minute)

	// TJ-4 was waiting_info, then mistakenly got m_wrong_1 and transitioned to investigating.
	tk4 := &domain.Ticket{
		ID: "tkt_4", ProjectID: prj.ID, Number: "TJ-4", Title: "旧工单",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI,
		ReporterID: "u_1", ReporterName: "张三", ConversationID: "cid_dm",
		SourceChannel: domain.IMDingTalk, ConversationType: string(channel.ConvDirect),
		CreatedAt: t0, AnsweredAt: &answeredAt, UpdatedAt: t0, LastActivityAt: t0,
	}
	evInit := &domain.TicketEvent{
		ID: "tevt_init", TicketID: tk4.ID, Type: "status_changed", Actor: "agent:dispatcher",
		Payload: []byte(`{"to":"investigating","reason":"im_dispatcher_created"}`), CreatedAt: t0,
	}
	evWrong := &domain.TicketEvent{
		ID: "tevt_wrong", TicketID: tk4.ID, Type: "im_message", Actor: "im:u_1",
		Payload:   []byte(`{"platform_msg_id":"m_wrong_1","sender_id":"u_1","sender_name":"张三","text":"[文件]","prev_status":"waiting_info"}`),
		CreatedAt: t0.Add(5 * time.Minute),
	}
	if err := st.CreateTicket(ctx, tk4, evInit, evWrong); err != nil {
		t.Fatal(err)
	}

	// User creates TJ-5 with reclaim_from_ticket_id=tkt_4.
	var reassignedFrom, reassignedTo string
	var reassignedIDs []string
	var rolledBackFlag bool
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
			return toolCallResponse("create_ticket", `{"title":"新工单：石家庄电脑屏幕不亮","reclaim_from_ticket_id":"tkt_4","reclaim_message_ids":["m_wrong_1"]}`), nil
		},
	})
	newMsg := channel.InboundMessage{
		Channel: domain.IMDingTalk, ConvPlatformID: "cid_dm", ConvType: channel.ConvDirect,
		PlatformMsgID: "m_new_desc", SenderID: "u_1", SenderName: "张三",
		Text: "新工单：石家庄电脑屏幕不亮，刚才发错的是2台电脑日志",
	}
	if _, _, err := orch.RunOnce(ctx, prj, "cid_dm", "fast", "im.direct", []*domain.Ticket{tk4}, nil, newMsg, RunOptions{
		OnReassignAttachments: func(_ context.Context, fromID, toID string, ids []string, rolledBack bool) {
			reassignedFrom, reassignedTo, reassignedIDs, rolledBackFlag = fromID, toID, ids, rolledBack
		},
	}); err != nil {
		t.Fatalf("create_ticket with reclaim failed: %v", err)
	}

	after4, _ := st.GetTicket(ctx, tk4.ID)
	if after4.Status != domain.TicketStatusWaitingInfo {
		t.Fatalf("expected TJ-4 rolled back to waiting_info, got %s", after4.Status)
	}
	if after4.Revision <= tk4.Revision {
		t.Fatalf("expected TJ-4 revision bumped to cancel any running worker")
	}
	if reassignedFrom != "tkt_4" || reassignedTo == "" || !reflect.DeepEqual(reassignedIDs, []string{"m_wrong_1"}) || !rolledBackFlag {
		t.Fatalf("unexpected attachment reassign callback: from=%s to=%s ids=%v rolledBack=%v", reassignedFrom, reassignedTo, reassignedIDs, rolledBackFlag)
	}
	toEvents, _ := st.ListTicketEvents(ctx, reassignedTo)
	var sawMoved bool
	for _, ev := range toEvents {
		if ev.Type == "im_message" && strings.Contains(string(ev.Payload), "m_wrong_1") {
			sawMoved = true
		}
	}
	if !sawMoved {
		t.Fatalf("expected reclaimed message on new ticket %s", reassignedTo)
	}

	// Human-handling ticket: standalone reassign_ticket_messages migrates message WITHOUT changing human status.
	tkHuman := &domain.Ticket{
		ID: "tkt_hum", ProjectID: prj.ID, Number: "TJ-9", Title: "人工单",
		Status: domain.TicketStatusHumanHandling, HandlingMode: domain.HandlingModeHuman,
		ReporterID: "u_1", ReporterName: "张三", ConversationID: "cid_dm",
		SourceChannel: domain.IMDingTalk, ConversationType: string(channel.ConvDirect),
		CreatedAt: t0, UpdatedAt: t0, LastActivityAt: t0,
	}
	evHumInit := &domain.TicketEvent{
		ID: "tevt_h1", TicketID: tkHuman.ID, Type: "status_changed", Actor: "agent:dispatcher",
		Payload: []byte(`{"to":"investigating","reason":"im_dispatcher_created"}`), CreatedAt: t0,
	}
	evHumWrong := &domain.TicketEvent{
		ID: "tevt_h2", TicketID: tkHuman.ID, Type: "im_message", Actor: "im:u_1",
		Payload:   []byte(`{"platform_msg_id":"m_hum_wrong","sender_id":"u_1","sender_name":"张三","text":"误发文件","prev_status":"waiting_info"}`),
		CreatedAt: t0.Add(5 * time.Minute),
	}
	if err := st.CreateTicket(ctx, tkHuman, evHumInit, evHumWrong); err != nil {
		t.Fatal(err)
	}
	reassignOrch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
			return toolCallResponse("reassign_ticket_messages", `{"from_ticket_id":"tkt_hum","platform_msg_ids":["m_hum_wrong"],"reason":"用户澄清发错了"}`), nil
		},
	})
	clarifyMsg := channel.InboundMessage{
		Channel: domain.IMDingTalk, ConvPlatformID: "cid_dm", ConvType: channel.ConvDirect,
		PlatformMsgID: "m_clarify_hum", SenderID: "u_1", SenderName: "张三", Text: "把 TJ-9 刚才那个文件撤回",
	}
	if _, _, err := reassignOrch.RunOnce(ctx, prj, "cid_dm", "fast", "im.direct", []*domain.Ticket{tkHuman}, nil, clarifyMsg, RunOptions{}); err != nil {
		t.Fatalf("reassign on human ticket failed: %v", err)
	}
	afterHum, _ := st.GetTicket(ctx, tkHuman.ID)
	if afterHum.Status != domain.TicketStatusHumanHandling || afterHum.HandlingMode != domain.HandlingModeHuman {
		t.Fatalf("human ticket status/mode must not be altered on retract, got %s/%s", afterHum.Status, afterHum.HandlingMode)
	}
}
