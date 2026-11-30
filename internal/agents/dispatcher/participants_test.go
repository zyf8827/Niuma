package dispatcher

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"niuma/internal/agents/qa"
	"niuma/internal/channel"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/knowledge/builtin"
	"niuma/internal/store"
)

type captureMentionsSender struct {
	text     string
	mentions []string
}

func (c *captureMentionsSender) Capabilities() channel.Capabilities { return channel.Capabilities{} }
func (c *captureMentionsSender) SendText(_ context.Context, _, text string, mentionIDs []string) (string, error) {
	c.text = text
	c.mentions = append([]string(nil), mentionIDs...)
	return "msg_1", nil
}
func (c *captureMentionsSender) SendMarkdown(context.Context, string, string, string, []string) (string, error) {
	return "", nil
}

func TestBuildWorkbenchContextForConversation_DirectVsGroup(t *testing.T) {
	prj := &domain.Project{Key: "ERP"}
	tickets := []*domain.Ticket{{
		ID:               "tkt_1",
		Number:           "ERP-1",
		Status:           domain.TicketStatusInvestigating,
		HandlingMode:     domain.HandlingModeAI,
		ReporterID:       "u_a",
		ReporterName:     "张三",
		ConversationType: string(channel.ConvGroup),
		Participants: []domain.TicketParticipant{
			{ID: "u_a", Name: "张三"},
			{ID: "u_b", Name: "李四"},
		},
		Title: "导出失败",
	}}
	win := []channel.InboundMessage{{
		ConvType:   channel.ConvGroup,
		SenderID:   "u_b",
		SenderName: "李四",
		SentAt:     time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC),
		Text:       "我也遇到同样的问题",
	}}

	grpPrompt := BuildWorkbenchContextForConversation(prj, nil, tickets, win, channel.ConvGroup)
	if !strings.Contains(grpPrompt, "当前会话类型：群聊") {
		t.Fatalf("expected group session type in prompt: %s", grpPrompt)
	}
	if !strings.Contains(grpPrompt, "相关人:张三(u_a), 李四(u_b)") {
		t.Fatalf("expected participants on workbench board: %s", grpPrompt)
	}
	if !strings.Contains(grpPrompt, "李四(ID:u_b)") {
		t.Fatalf("expected sender ID in lookback window: %s", grpPrompt)
	}

	dmPrompt := BuildWorkbenchContextForConversation(prj, nil, nil, nil, channel.ConvDirect)
	if !strings.Contains(dmPrompt, "当前会话类型：1 对 1 单聊") || !strings.Contains(dmPrompt, "近期单聊回溯窗口") {
		t.Fatalf("expected direct chat prompt semantics: %s", dmPrompt)
	}
}

func TestDispatcher_GroupMergeAssociatesParticipantsAndMentionsAll(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_1", Key: "ERP", Name: "ERP"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	orch := NewOrchestrator(st, nil, nil, channel.NewOutboundGuard(), nil)

	win := []channel.InboundMessage{
		{ConvPlatformID: "cid_g1", ConvType: channel.ConvGroup, SenderID: "u_a", SenderName: "张三", Text: "导出报错"},
		{ConvPlatformID: "cid_g1", ConvType: channel.ConvGroup, SenderID: "u_c", SenderName: "王五", Text: "我这边导出也卡住了"},
	}
	createTool := &createTicketTool{
		orch:    orch,
		prj:     prj,
		convID:  "cid_g1",
		inbound: win[0],
		window:  win,
		record:  func(string, string) {},
	}
	createArgs, _ := json.Marshal(map[string]any{
		"title":           "导出报错",
		"summary":         "张三和王五反馈导出异常",
		"participant_ids": []string{"u_c"},
	})
	res, err := createTool.Run(ctx, createArgs, nil)
	if err != nil || res.IsError {
		t.Fatalf("create_ticket failed: %+v err=%v", res, err)
	}
	var created struct {
		TicketID string `json:"ticket_id"`
	}
	_ = json.Unmarshal([]byte(res.Output), &created)

	// Another group member (u_b / 李四) adds feedback to the same ticket.
	appendTool := &appendToTicketTool{
		orch:   orch,
		prj:    prj,
		convID: "cid_g1",
		inbound: channel.InboundMessage{
			ConvPlatformID: "cid_g1",
			ConvType:       channel.ConvGroup,
			PlatformMsgID:  "m_2",
			SenderID:       "u_b",
			SenderName:     "李四",
			Text:           "补充一下，我这里也是 500",
		},
		window: win,
		record: func(string, string) {},
	}
	appendArgs, _ := json.Marshal(map[string]any{"ticket_id": created.TicketID})
	res, err = appendTool.Run(ctx, appendArgs, nil)
	if err != nil || res.IsError {
		t.Fatalf("append_to_ticket failed: %+v err=%v", res, err)
	}

	tk, err := st.GetTicket(ctx, created.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{"u_a", "u_c", "u_b"}
	if !reflect.DeepEqual(tk.ParticipantIDs(), wantIDs) {
		t.Fatalf("expected participants %v, got %v", wantIDs, tk.ParticipantIDs())
	}

	// Replying to the group ticket automatically mentions all associated participants.
	sender := &captureMentionsSender{}
	replyTool := &GuardedReplyTool{
		Store:    st,
		Sender:   sender,
		Guard:    channel.NewOutboundGuard(),
		ConvID:   "cid_g1",
		ConvType: channel.ConvGroup,
	}
	replyArgs, _ := json.Marshal(map[string]any{"ticket_id": created.TicketID, "text": "已定位原因，请稍后重试。"})
	res, err = replyTool.Run(ctx, replyArgs, nil)
	if err != nil || res.IsError {
		t.Fatalf("reply failed: %+v err=%v", res, err)
	}
	if !reflect.DeepEqual(sender.mentions, wantIDs) {
		t.Fatalf("expected group reply mentions %v, got %v", wantIDs, sender.mentions)
	}
}

func TestDispatcher_DirectChatRejectsCrossUserMergeAndOmitsMentions(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_1", Key: "ERP", Name: "ERP"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	orch := NewOrchestrator(st, nil, nil, channel.NewOutboundGuard(), nil)

	dmTicket := &domain.Ticket{
		ID:               "tkt_dm_a",
		ProjectID:        prj.ID,
		Number:           "ERP-1",
		Title:            "单聊问题",
		Status:           domain.TicketStatusInvestigating,
		HandlingMode:     domain.HandlingModeAI,
		ReporterID:       "u_a",
		ReporterName:     "张三",
		Participants:     []domain.TicketParticipant{{ID: "u_a", Name: "张三"}},
		ConversationID:   "cid_dm_a",
		SourceChannel:    "dingtalk",
		ConversationType: string(channel.ConvDirect),
	}
	if err := st.CreateTicket(ctx, dmTicket); err != nil {
		t.Fatal(err)
	}

	// Different user attempting to merge into User A's direct ticket must be rejected.
	appendTool := &appendToTicketTool{
		orch:   orch,
		prj:    prj,
		convID: "cid_dm_a",
		inbound: channel.InboundMessage{
			ConvPlatformID: "cid_dm_a",
			ConvType:       channel.ConvDirect,
			PlatformMsgID:  "m_dm_b",
			SenderID:       "u_b",
			SenderName:     "李四",
			Text:           "我也问一下",
		},
		record: func(string, string) {},
	}
	appendArgs, _ := json.Marshal(map[string]any{"ticket_id": dmTicket.ID})
	res, err := appendTool.Run(ctx, appendArgs, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected cross-user direct chat merge to be rejected, got: %+v", res)
	}

	// Direct chat reply must never include @ mentions.
	sender := &captureMentionsSender{}
	replyTool := &GuardedReplyTool{
		Store:    st,
		Sender:   sender,
		Guard:    channel.NewOutboundGuard(),
		ConvID:   "cid_dm_a",
		ConvType: channel.ConvDirect,
	}
	replyArgs, _ := json.Marshal(map[string]any{
		"ticket_id":   dmTicket.ID,
		"text":        "已受理。",
		"mention_ids": []string{"u_a"},
	})
	res, err = replyTool.Run(ctx, replyArgs, nil)
	if err != nil || res.IsError {
		t.Fatalf("direct reply failed: %+v err=%v", res, err)
	}
	if len(sender.mentions) != 0 {
		t.Fatalf("expected no mentions in direct chat, got %v", sender.mentions)
	}
}

type scriptedProvider struct {
	step int
}

func (p *scriptedProvider) Chat(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
	p.step++
	if p.step == 1 {
		return &llm.ChatResponse{
			FinishReason: "tool_calls",
			Message: llm.Message{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{{
					ID: "c1", Type: "function",
					Function: llm.ToolCallFunction{
						Name:      "create_ticket",
						Arguments: `{"title":"摄像头黑屏打不开","summary":"摄像头黑屏"}`,
					},
				}},
			},
		}, nil
	}
	return &llm.ChatResponse{
		FinishReason: "stop",
		Message: llm.Message{
			Role:    "assistant",
			Content: "问题已收到，正在为您排查处理。",
		},
	}, nil
}

func TestOrchestrator_AutoSendsFinalTextAfterCreateTicket(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_ack", Key: "ACK", Name: "Ack", AgentConfig: domain.DefaultProjectAgentConfig()}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &scriptedProvider{})
	var notifications int
	orch.OnTicketCreated = func(project *domain.Project, tk *domain.Ticket) {
		persisted, err := st.GetTicket(ctx, tk.ID)
		if err != nil || persisted.ProjectID != project.ID || project.ID != prj.ID {
			t.Fatalf("creation callback must receive the persisted project ticket: %v", err)
		}
		notifications++
	}
	inbound := channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_ack", ConvType: channel.ConvGroup,
		PlatformMsgID: "m1", SenderID: "u_1", SenderName: "张云飞", Text: "摄像头黑屏打不开", MentionsBot: true,
	}
	_, _, err := orch.RunOnce(ctx, prj, "cid_ack", "strong", "im.mention", nil, []channel.InboundMessage{inbound}, inbound, RunOptions{})
	if err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if notifications != 1 {
		t.Fatalf("expected one creation callback, got %d", notifications)
	}
	if !strings.Contains(sender.text, "问题已收到") {
		t.Fatalf("expected FinalText to be sent to IM automatically, got %q", sender.text)
	}
	if len(sender.mentions) != 1 || sender.mentions[0] != "u_1" {
		t.Fatalf("expected mention [u_1], got %v", sender.mentions)
	}
}

type funcProvider struct {
	fn func(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error)
}

func (p *funcProvider) Chat(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	return p.fn(ctx, req)
}

func TestDispatcher_PromptExplicitGreetingAndProgressRules(t *testing.T) {
	prj := &domain.Project{Key: "ERP"}
	mentionPrompt := BuildWorkbenchContextForTrigger(prj, nil, nil, nil, channel.ConvGroup, "im.mention")
	for _, want := range []string{
		"群聊主动 @ 机器人",
		"严禁静默忽略",
		"绝不能接话茬",
		"本职工作",
		"未提供新线索时不要调用 append_to_ticket",
		"先调用 query_ticket 获取最新进展",
	} {
		if !strings.Contains(mentionPrompt, want) {
			t.Fatalf("expected mention prompt to contain %q", want)
		}
	}

	dmPrompt := BuildWorkbenchContextForTrigger(prj, nil, nil, nil, channel.ConvDirect, "im.direct")
	if !strings.Contains(dmPrompt, "1 对 1 单聊（用户主动私聊机器人）") {
		t.Fatalf("expected direct prompt trigger header, got: %s", dmPrompt)
	}
}

func TestOrchestrator_ExplicitMentionOrDirectGreetingRejectsIgnoreAndRepliesDuty(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_greet", Key: "GRT", Name: "Greet", AgentConfig: domain.DefaultProjectAgentConfig()}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}

	// 1. Group @BOT chitchat: LLM first tries ignore_message -> rejected by tool guardrail -> falls back to reply.
	step := 0
	var sawIgnoreErr bool
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
			step++
			if step == 1 {
				return &llm.ChatResponse{
					FinishReason: "tool_calls",
					Message: llm.Message{
						Role: "assistant",
						ToolCalls: []llm.ToolCall{{
							ID: "ign_1", Type: "function",
							Function: llm.ToolCallFunction{
								Name:      "ignore_message",
								Arguments: `{"reason":"闲聊"}`,
							},
						}},
					},
				}, nil
			}
			last := req.Messages[len(req.Messages)-1]
			if last.Role == "tool" && strings.Contains(last.Content, "不可静默忽略") {
				sawIgnoreErr = true
			}
			return &llm.ChatResponse{
				FinishReason: "tool_calls",
				Message: llm.Message{
					Role: "assistant",
					ToolCalls: []llm.ToolCall{{
						ID: "rep_1", Type: "function",
						Function: llm.ToolCallFunction{
							Name:      "reply",
							Arguments: `{"text":"您好，我是技术支持调度助手，主要负责受理系统问题、建单排查与同步处理进展。如有问题请直接描述现象。"}`,
						},
					}},
				},
			}, nil
		},
	})
	inbound := channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_grt", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_grt_1", SenderID: "u_chat", SenderName: "小明", Text: "今天天气真不错", MentionsBot: true,
	}
	if _, _, err := orch.RunOnce(ctx, prj, "cid_grt", "strong", "im.mention", nil, []channel.InboundMessage{inbound}, inbound, RunOptions{}); err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if !sawIgnoreErr {
		t.Fatal("expected ignore_message on explicit @BOT without human ticket to return error")
	}
	if !strings.Contains(sender.text, "技术支持调度助手") {
		t.Fatalf("expected duty reply, got %q", sender.text)
	}
	if !reflect.DeepEqual(sender.mentions, []string{"u_chat"}) {
		t.Fatalf("expected group greeting reply to @ sender u_chat, got %v", sender.mentions)
	}
	if tks, _ := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID}); len(tks) != 0 {
		t.Fatalf("expected 0 tickets for greeting, got %d", len(tks))
	}

	// 2. Direct chat greeting with empty FinalText -> fallback sends defaultDispatcherDutyReply with no mentions.
	dmSender := &captureMentionsSender{}
	dmOrch := NewOrchestrator(st, nil, dmSender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			return &llm.ChatResponse{FinishReason: "stop", Message: llm.Message{Role: "assistant", Content: ""}}, nil
		},
	})
	dmInbound := channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_dm_grt", ConvType: channel.ConvDirect,
		PlatformMsgID: "m_dm_grt", SenderID: "u_dm", SenderName: "小红", Text: "你好",
	}
	if _, _, err := dmOrch.RunOnce(ctx, prj, "cid_dm_grt", "strong", "im.direct", nil, []channel.InboundMessage{dmInbound}, dmInbound, RunOptions{}); err != nil {
		t.Fatalf("DM RunOnce failed: %v", err)
	}
	if dmSender.text != defaultDispatcherDutyReply {
		t.Fatalf("expected default duty reply for direct greeting, got %q", dmSender.text)
	}
	if len(dmSender.mentions) != 0 {
		t.Fatalf("expected no mentions in direct chat, got %v", dmSender.mentions)
	}
}

func TestOrchestrator_ProgressQueryRepliesWithoutInterruptingTicketAndMentionsAsker(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_prog", Key: "PRG", Name: "Progress", AgentConfig: domain.DefaultProjectAgentConfig()}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tk := &domain.Ticket{
		ID:               "tkt_prog_1",
		ProjectID:        prj.ID,
		Number:           "PRG-1",
		Title:            "订单提交超时",
		Status:           domain.TicketStatusInvestigating,
		HandlingMode:     domain.HandlingModeAI,
		Priority:         "P2",
		ReporterID:       "u_reporter",
		ReporterName:     "张三",
		Participants:     []domain.TicketParticipant{{ID: "u_reporter", Name: "张三"}},
		ConversationID:   "cid_prog",
		SourceChannel:    "dingtalk",
		ConversationType: string(channel.ConvGroup),
		LastActivityAt:   now,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAgentRun(ctx, &domain.AgentRun{
		ID:        "arun_tkt_1",
		ProjectID: prj.ID,
		TicketID:  tk.ID,
		Role:      domain.AgentRoleTicket,
		Model:     "strong",
		Status:    "running",
		StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	var queriedToolOut string
	callStep := 0
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
			callStep++
			if callStep == 1 {
				return &llm.ChatResponse{
					FinishReason: "tool_calls",
					Message: llm.Message{
						Role: "assistant",
						ToolCalls: []llm.ToolCall{{
							ID: "q_1", Type: "function",
							Function: llm.ToolCallFunction{
								Name:      "query_ticket",
								Arguments: `{"ticket_id":"tkt_prog_1"}`,
							},
						}},
					},
				}, nil
			}
			queriedToolOut = req.Messages[len(req.Messages)-1].Content
			// Even if model stops without calling reply explicitly, RunOnce synthesizes a non-technical progress reply.
			return &llm.ChatResponse{
				FinishReason: "stop",
				Message:      llm.Message{Role: "assistant", Content: ""},
			}, nil
		},
	})
	inbound := channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_prog", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_prog_1", SenderID: "u_colleague", SenderName: "李四",
		Text: "这个问题现在什么进展了？", MentionsBot: true,
	}
	if _, _, err := orch.RunOnce(ctx, prj, "cid_prog", "strong", "im.mention", []*domain.Ticket{tk}, []channel.InboundMessage{inbound}, inbound, RunOptions{}); err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if !strings.Contains(queriedToolOut, `"investigation_active":true`) || !strings.Contains(queriedToolOut, "正在自动排查分析中") {
		t.Fatalf("expected query_ticket to include active investigation progress, got %s", queriedToolOut)
	}
	if !strings.Contains(sender.text, "PRG-1") || !strings.Contains(sender.text, "正在自动排查分析中") {
		t.Fatalf("expected synthesized progress reply, got %q", sender.text)
	}
	wantMentions := []string{"u_reporter", "u_colleague"}
	if !reflect.DeepEqual(sender.mentions, wantMentions) {
		t.Fatalf("expected mentions %v, got %v", wantMentions, sender.mentions)
	}
	// Ticket revision must not be bumped (would cancel active ticket agent run).
	afterTk, err := st.GetTicket(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterTk.Revision != tk.Revision {
		t.Fatalf("expected ticket revision to stay %d, got %d", tk.Revision, afterTk.Revision)
	}
	if tks, _ := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID}); len(tks) != 1 {
		t.Fatalf("expected still 1 ticket, got %d", len(tks))
	}
}

func TestOrchestrator_HumanModeTicketRemainsSilentEvenOnExplicitMention(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_hum", Key: "HUM", Name: "Human", AgentConfig: domain.DefaultProjectAgentConfig()}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tk := &domain.Ticket{
		ID:               "tkt_hum_1",
		ProjectID:        prj.ID,
		Number:           "HUM-1",
		Title:            "对账异常",
		Status:           domain.TicketStatusHumanHandling,
		HandlingMode:     domain.HandlingModeHuman,
		Priority:         "P1",
		ReporterID:       "u_r",
		ReporterName:     "张三",
		ConversationID:   "cid_hum",
		SourceChannel:    "dingtalk",
		ConversationType: string(channel.ConvGroup),
		LastActivityAt:   now,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}

	step := 0
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			step++
			if step == 1 {
				return &llm.ChatResponse{
					FinishReason: "tool_calls",
					Message: llm.Message{
						Role: "assistant",
						ToolCalls: []llm.ToolCall{{
							ID: "a_1", Type: "function",
							Function: llm.ToolCallFunction{
								Name:      "append_to_ticket",
								Arguments: `{"ticket_id":"tkt_hum_1","text":"补充截图"}`,
							},
						}},
					},
				}, nil
			}
			// Even if the model accidentally outputs FinalText after appended_silent, RunOnce must NOT send it.
			return &llm.ChatResponse{
				FinishReason: "stop",
				Message:      llm.Message{Role: "assistant", Content: "不应外发"},
			}, nil
		},
	})
	inbound := channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_hum", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_hum_1", SenderID: "u_r", SenderName: "张三",
		Text: "HUM-1 补充截图", MentionsBot: true,
	}
	if _, _, err := orch.RunOnce(ctx, prj, "cid_hum", "strong", "im.mention", []*domain.Ticket{tk}, []channel.InboundMessage{inbound}, inbound, RunOptions{}); err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if sender.text != "" {
		t.Fatalf("expected human mode ticket to remain completely silent, got %q", sender.text)
	}
}

func TestOrchestrator_CreateTicketRepliesImmediatelyWithoutExtraTurn(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_fast", Key: "FST", Name: "FastAck", AgentConfig: domain.DefaultProjectAgentConfig()}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	llmCalls := 0
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			llmCalls++
			return &llm.ChatResponse{
				FinishReason: "tool_calls",
				Message: llm.Message{
					Role: "assistant",
					ToolCalls: []llm.ToolCall{{
						ID: "c_fast", Type: "function",
						Function: llm.ToolCallFunction{
							Name:      "create_ticket",
							Arguments: `{"title":"听鉴麦克风连接不上","summary":"用户反馈麦克风连接不上"}`,
						},
					}},
				},
			}, nil
		},
	})
	inbound := channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_fast", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_fast_1", SenderID: "u_1", SenderName: "张云飞", Text: "听鉴麦克风连接不上", MentionsBot: true,
	}
	_, res, err := orch.RunOnce(ctx, prj, "cid_fast", "strong", "im.mention", nil, []channel.InboundMessage{inbound}, inbound, RunOptions{})
	if err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if llmCalls != 1 {
		t.Fatalf("expected create_ticket to reply immediately and yield in 1 LLM step, got %d calls", llmCalls)
	}
	if res.StopReason != "yield" {
		t.Fatalf("expected stop_reason=yield, got %q", res.StopReason)
	}
	if !strings.Contains(sender.text, "FST-1") || !strings.Contains(sender.text, "排查处理中") {
		t.Fatalf("expected immediate ticket ack reply, got %q", sender.text)
	}
}

func TestOrchestrator_ContextAppendNeverSendsFinalText(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_ctx_sil", Key: "CS", Name: "CtxSilence", AgentConfig: domain.DefaultProjectAgentConfig()}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tk := &domain.Ticket{
		ID: "tkt_cs_1", ProjectID: prj.ID, Number: "CS-1", Title: "麦克风异常",
		Status: domain.TicketStatusInvestigating, HandlingMode: domain.HandlingModeAI, Priority: "P3",
		ReporterID: "u_1", ReporterName: "张云飞", ConversationID: "cid_cs",
		SourceChannel: "dingtalk", ConversationType: string(channel.ConvGroup),
		LastActivityAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTicket(ctx, tk); err != nil {
		t.Fatal(err)
	}
	llmCalls := 0
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			llmCalls++
			if llmCalls == 1 {
				return &llm.ChatResponse{
					FinishReason: "tool_calls",
					Message: llm.Message{
						Role: "assistant",
						ToolCalls: []llm.ToolCall{{
							ID: "a_ctx", Type: "function",
							Function: llm.ToolCallFunction{
								Name:      "append_to_ticket",
								Arguments: `{"ticket_id":"tkt_cs_1","text":"补充日志文件 Desktop.zip"}`,
							},
						}},
					},
				}, nil
			}
			// Even if a model ever produced FinalText, it must never leak to the group.
			return &llm.ChatResponse{
				FinishReason: "stop",
				Message:      llm.Message{Role: "assistant", Content: "已将该文件静默归并到进行中的工单 CS-1，未在群内刷屏回复。"},
			}, nil
		},
	})
	inbound := channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_cs", ConvType: channel.ConvGroup,
		PlatformMsgID: "m_cs_file", SenderID: "u_1", SenderName: "张云飞", Kind: "file", Text: "Desktop.zip", MentionsBot: false,
	}
	if _, _, err := orch.RunOnce(ctx, prj, "cid_cs", "strong", "im.context", []*domain.Ticket{tk}, []channel.InboundMessage{inbound}, inbound, RunOptions{}); err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if llmCalls != 1 {
		t.Fatalf("expected unmentioned context append_to_ticket to yield silently in 1 step, got %d calls", llmCalls)
	}
	if sender.text != "" {
		t.Fatalf("expected silent context merge to send zero group messages, got %q", sender.text)
	}
}

func TestOrchestrator_QuickAnswerFromProjectKnowledge(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_qa", Key: "QA", AgentConfig: domain.DefaultProjectAgentConfig()}
	kb := builtin.NewService(t.TempDir())
	for path, body := range map[string]string{
		"faq/guide.md": "打开对账页面，点击导出。",
		"faq/old.md":   "---\nstatus: deprecated\n---\n对账记录的旧操作。",
	} {
		if _, err := kb.Write(prj.Key, path, body, "human:test", "seed"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := kb.Write("OTHER", "faq/private.md", "对账记录不能外发。", "test", "seed"); err != nil {
		t.Fatal(err)
	}
	step := 0
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, nil, &funcProvider{fn: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return qaTestCall("ask_qa", "{}"), nil
		case 2:
			if len(req.Tools) != 2 || strings.Contains(req.Messages[1].Content, "不要共享的对话") {
				t.Fatalf("unexpected QA input or tools: %+v", req)
			}
			return qaTestCall("kb_search", `{"query":"对账"}`), nil
		case 3:
			last := req.Messages[len(req.Messages)-1].Content
			if !strings.Contains(last, "guide.md") || strings.Contains(last, "private.md") || strings.Contains(last, "old.md") {
				t.Fatalf("unexpected QA search result: %s", last)
			}
			return qaTestCall("kb_read", `{"path":"faq/private.md"}`), nil
		case 4:
			if last := req.Messages[len(req.Messages)-1].Content; last != "知识条目不可读" {
				t.Fatalf("unexpected private read result: %q", last)
			}
			return qaTestCall("kb_read", `{"path":"faq/guide.md"}`), nil
		default:
			return &llm.ChatResponse{FinishReason: "stop", TokensIn: 100, CachedTokensIn: 40, TokensOut: 40,
				Message: llm.Message{Content: `{"status":"answered","path":"faq/guide.md","excerpt":"打开对账页面，点击导出。","conditions":"用户询问对账导出"}`}}, nil
		}
	}})
	orch.KB = kb
	in := channel.InboundMessage{Text: "怎样导出对账？ password=hidden-value", MentionsBot: true,
		ConvType: channel.ConvGroup, ConvPlatformID: "conv", PlatformMsgID: "question", SenderID: "asker"}
	window := []channel.InboundMessage{{Text: "不要共享的对话", ConvPlatformID: "conv", PlatformMsgID: "other"}, in}
	if _, _, err := orch.RunOnce(ctx, prj, "conv", "fast", "im.mention", nil, window, in, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	items, err := st.ListQARecords(ctx, prj.ID, 10, 0)
	if err != nil || len(items) != 1 {
		t.Fatalf("QA records = %+v, err = %v", items, err)
	}
	record := items[0]
	if record.Status != domain.QAAnswered || record.TokensIn != 100 || record.CachedTokensIn != 40 || record.TokensOut != 40 ||
		strings.Contains(record.Question, "hidden-value") || record.TicketID != "" || sender.text != "打开对账页面，点击导出。" ||
		!reflect.DeepEqual(sender.mentions, []string{"asker"}) {
		t.Fatalf("record = %+v, reply = %q, mentions = %v", record, sender.text, sender.mentions)
	}
	if tickets, _ := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID}); len(tickets) != 0 {
		t.Fatalf("unexpected tickets: %+v", tickets)
	}
}

func TestOrchestrator_QAFeedbackTransfersPreviousAnswerOnce(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_qa", Key: "QA", AgentConfig: domain.DefaultProjectAgentConfig()}
	record := domain.QARecord{ID: "qa_original", ProjectID: prj.ID, ConversationID: "conv", SenderID: "user",
		SourceAccountID: "bot", SourceChannel: domain.IMFeishu, ConversationType: "group",
		Question: "如何导出？", Status: domain.QAAnswered, Conclusion: "打开对账页面，点击导出。",
		ConversationInput: "当前问题：如何导出？", Delivered: true, AnswerMessageID: "answer", CreatedAt: time.Now().UTC()}
	if err := st.SaveQARecord(ctx, record); err != nil {
		t.Fatal(err)
	}
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, nil, &funcProvider{fn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
		t.Fatal("matched QA failure feedback must not call the model")
		return nil, nil
	}})
	in := channel.InboundMessage{ProjectID: prj.ID, AccountID: "bot", Channel: domain.IMFeishu, Text: "试了还是不行", SenderID: "user", ReplyToMsgID: "answer", PlatformMsgID: "feedback",
		ConvType: channel.ConvGroup, ConvPlatformID: "conv"}
	for _, id := range []string{"feedback", "feedback-2"} {
		in.PlatformMsgID = id
		if _, _, err := orch.RunOnce(ctx, prj, "conv", "fast", "im.qa_feedback", nil, nil, in, RunOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	items, err := st.ListQARecords(ctx, prj.ID, 20, 0)
	if err != nil || len(items) != 1 || items[0].TicketID == "" || !strings.Contains(sender.text, "QA-1") {
		t.Fatalf("records = %+v, err = %v, reply = %q", items, err, sender.text)
	}
	tickets, _ := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if len(tickets) != 1 {
		t.Fatalf("tickets = %+v", tickets)
	}
	events, _ := st.ListTicketEvents(ctx, items[0].TicketID)
	for _, ev := range events {
		if ev.Type != "qa_handoff" {
			continue
		}
		var handoff qa.Handoff
		if json.Unmarshal(ev.Payload, &handoff) != nil || !strings.Contains(handoff.Problem, record.Conclusion) ||
			!strings.Contains(handoff.Problem, record.Question) || !strings.Contains(handoff.Problem, in.Text) {
			t.Fatalf("handoff = %s", ev.Payload)
		}
		return
	}
	t.Fatal("missing QA handoff")
}

func TestOrchestrator_QAWithoutEvidenceDoesNotAnswerOrCreateTicket(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_qa", Key: "QA", AgentConfig: domain.DefaultProjectAgentConfig()}
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, nil, &funcProvider{fn: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
		if len(req.Tools) != 2 {
			return qaTestCall("ask_qa", "{}"), nil
		}
		return &llm.ChatResponse{FinishReason: "stop", Message: llm.Message{Content: `{"status":"answered","path":"faq/missing.md","excerpt":"编造的答案","conditions":"未知"}`}}, nil
	}})
	orch.KB = builtin.NewService(t.TempDir())
	in := channel.InboundMessage{Text: "如何导出对账？", ConvType: channel.ConvDirect, ConvPlatformID: "conv", PlatformMsgID: "question"}
	if _, _, err := orch.RunOnce(ctx, prj, "conv", "fast", "im.direct", nil, nil, in, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	items, _ := st.ListQARecords(ctx, prj.ID, 10, 0)
	if len(items) != 1 || items[0].Status != domain.QANoAnswer || items[0].TicketID != "" || sender.text != qa.NoAnswer {
		t.Fatalf("records = %+v, reply = %q", items, sender.text)
	}
}

func TestOrchestrator_QAHandoffPersistsWithTicket(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_qa", Key: "QA", AgentConfig: domain.DefaultProjectAgentConfig()}
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, nil, &funcProvider{fn: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
		if len(req.Tools) != 2 {
			return qaTestCall("ask_qa", "{}"), nil
		}
		return &llm.ChatResponse{FinishReason: "stop", TokensIn: 5, Message: llm.Message{Content: `{"status":"needs_ticket","observation":"按说明操作仍然报错","message":"需要核对导出失败的原因","conditions":"需要确认版本"}`}}, nil
	}})
	orch.KB = builtin.NewService(t.TempDir())
	in := channel.InboundMessage{Text: "按说明操作仍然报错", ConvType: channel.ConvDirect, ConvPlatformID: "conv", PlatformMsgID: "question"}
	if _, _, err := orch.RunOnce(ctx, prj, "conv", "fast", "im.direct", nil, nil, in, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	items, _ := st.ListQARecords(ctx, prj.ID, 10, 0)
	if len(items) != 1 || items[0].Status != domain.QANeedsTicket || items[0].TicketID == "" ||
		items[0].TicketNumber != "QA-1" || !strings.Contains(sender.text, "QA-1") {
		t.Fatalf("records = %+v, reply = %q", items, sender.text)
	}
	events, err := st.ListTicketEvents(ctx, items[0].TicketID)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Type != "qa_handoff" {
			continue
		}
		var handoff qa.Handoff
		if json.Unmarshal(event.Payload, &handoff) != nil || handoff.RunID != items[0].ID ||
			!strings.Contains(handoff.Problem, in.Text) || handoff.Conditions != "需要确认版本" {
			t.Fatalf("handoff = %s", event.Payload)
		}
		return
	}
	t.Fatal("ticket is missing its QA handoff")
}

func TestOrchestrator_QuestionLinkedToHumanTicketRemainsSilent(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_qa", Key: "QA", AgentConfig: domain.DefaultProjectAgentConfig()}
	ticket := &domain.Ticket{ID: "tkt_human", ProjectID: prj.ID, HandlingMode: domain.HandlingModeHuman}
	if err := st.CreateTicket(ctx, ticket); err != nil {
		t.Fatal(err)
	}
	sender := &captureMentionsSender{}
	step := 0
	orch := NewOrchestrator(st, nil, sender, nil, &funcProvider{fn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return qaTestCall("ask_qa", "{}"), nil
		case 2:
			return qaTestCall("reply", `{"text":"尝试绕过工单回复"}`), nil
		default:
			return &llm.ChatResponse{FinishReason: "stop", Message: llm.Message{Content: "尝试未调用工具就回复"}}, nil
		}
	}})
	orch.KB = builtin.NewService(t.TempDir())
	in := channel.InboundMessage{Text: "如何操作？", ConvType: channel.ConvDirect, ConvPlatformID: "conv"}
	if _, _, err := orch.RunOnce(ctx, prj, "conv", "fast", "im.direct", []*domain.Ticket{ticket}, nil, in,
		RunOptions{LinkedTicketID: ticket.ID}); err != nil {
		t.Fatal(err)
	}
	items, _ := st.ListQARecords(ctx, prj.ID, 10, 0)
	if len(items) != 0 || sender.text != "" {
		t.Fatalf("human ticket emitted a reply or question: reply=%q, records=%+v", sender.text, items)
	}
}

func qaTestCall(name, args string) *llm.ChatResponse {
	return &llm.ChatResponse{FinishReason: "tool_calls", Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
		ID: name, Type: "function", Function: llm.ToolCallFunction{Name: name, Arguments: args},
	}}}}
}

func TestOrchestrator_StableSystemAndToolsAcrossTriggersAndSilentFollowUp(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{
		ID:          "prj_cache",
		Key:         "CCH",
		Name:        "CacheProject",
		ProfileMD:   "ERP 系统档案",
		AgentConfig: domain.DefaultProjectAgentConfig(),
	}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	kb := builtin.NewService(t.TempDir())

	type capturedReq struct {
		system    string
		toolNames []string
		user      string
	}
	var captured []capturedReq
	var blockedSilentTool bool
	silentStep := 0

	runCase := func(convType channel.ConvType, trigger string, silent bool) {
		t.Helper()
		silentStep = 0
		orch := NewOrchestrator(st, nil, &captureMentionsSender{}, channel.NewOutboundGuard(), &funcProvider{
			fn: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
				if silent && silentStep == 0 {
					silentStep++
					names := make([]string, 0, len(req.Tools))
					for _, td := range req.Tools {
						names = append(names, td.Function.Name)
					}
					captured = append(captured, capturedReq{
						system:    req.Messages[0].Content,
						toolNames: names,
						user:      req.Messages[1].Content,
					})
					return &llm.ChatResponse{
						FinishReason: "tool_calls",
						Message: llm.Message{
							Role: "assistant",
							ToolCalls: []llm.ToolCall{{
								ID: "s_qa", Type: "function",
								Function: llm.ToolCallFunction{Name: "ask_qa", Arguments: `{}`},
							}},
						},
					}, nil
				}
				if silent {
					last := req.Messages[len(req.Messages)-1]
					if last.Role == "tool" && strings.Contains(last.Content, "静默核对轮次") {
						blockedSilentTool = true
					}
					return &llm.ChatResponse{FinishReason: "stop", Message: llm.Message{Role: "assistant", Content: ""}}, nil
				}
				names := make([]string, 0, len(req.Tools))
				for _, td := range req.Tools {
					names = append(names, td.Function.Name)
				}
				captured = append(captured, capturedReq{
					system:    req.Messages[0].Content,
					toolNames: names,
					user:      req.Messages[1].Content,
				})
				return &llm.ChatResponse{FinishReason: "stop", Message: llm.Message{Role: "assistant", Content: "ok"}}, nil
			},
		})
		orch.KB = kb
		in := channel.InboundMessage{
			Channel: "dingtalk", ConvPlatformID: "cid_c", ConvType: convType,
			PlatformMsgID: "m_" + trigger, SenderID: "u_1", SenderName: "张三", Text: "hello", MentionsBot: trigger == "im.mention",
		}
		if _, _, err := orch.RunOnce(ctx, prj, "cid_c", "fast", trigger, nil, []channel.InboundMessage{in}, in, RunOptions{SilentFollowUp: silent}); err != nil {
			t.Fatalf("RunOnce(%s,%s,%v) failed: %v", convType, trigger, silent, err)
		}
	}

	runCase(channel.ConvGroup, "im.mention", false)
	runCase(channel.ConvGroup, "im.context", false)
	runCase(channel.ConvDirect, "im.direct", false)
	runCase(channel.ConvGroup, "im.context", true)

	for i := 1; i < len(captured); i++ {
		if captured[i].system != captured[0].system {
			t.Fatalf("case %d system prompt drifted from case 0:\ncase0=%s\ncase%d=%s", i, captured[0].system, i, captured[i].system)
		}
		if !reflect.DeepEqual(captured[i].toolNames, captured[0].toolNames) {
			t.Fatalf("case %d tools drifted from case 0: got %v want %v", i, captured[i].toolNames, captured[0].toolNames)
		}
	}
	if !blockedSilentTool {
		t.Fatal("expected ask_qa to be blocked by BeforeToolCall during SilentFollowUp")
	}
	if !strings.Contains(captured[0].user, "当前进行中的工单看板") || strings.Contains(captured[0].system, "当前进行中的工单看板") {
		t.Fatal("expected active ticket board in user message, not system prompt")
	}

	// BuildWorkbenchInput must sort active tickets stably by CreatedAt ASC, ID ASC regardless of input order.
	t1 := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	tkOld := &domain.Ticket{ID: "tkt_a", Number: "CCH-1", Title: "旧工单", CreatedAt: t1, UpdatedAt: t2}
	tkNew := &domain.Ticket{ID: "tkt_b", Number: "CCH-2", Title: "新工单", CreatedAt: t2, UpdatedAt: t1}
	out1 := BuildWorkbenchInput([]*domain.Ticket{tkNew, tkOld}, nil, channel.ConvGroup, "im.mention")
	out2 := BuildWorkbenchInput([]*domain.Ticket{tkOld, tkNew}, nil, channel.ConvGroup, "im.mention")
	if out1 != out2 {
		t.Fatalf("expected stable ticket ordering in workbench input:\nout1=%s\nout2=%s", out1, out2)
	}
	if strings.Index(out1, "CCH-1") > strings.Index(out1, "CCH-2") {
		t.Fatalf("expected older ticket CCH-1 before newer CCH-2: %s", out1)
	}
}
