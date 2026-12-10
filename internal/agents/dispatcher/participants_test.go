package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"niuma/internal/channel"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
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
	reply := NewOrchestrator(st, nil, sender, nil, nil)
	if err := reply.sendReply(ctx, "cid_g1", win[0], tk, "已定位原因，请稍后重试。"); err != nil {
		t.Fatal(err)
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
	reply := NewOrchestrator(st, nil, sender, nil, nil)
	inbound := channel.InboundMessage{ConvType: channel.ConvDirect, MentionsBot: true, SenderID: "u_a"}
	if err := reply.sendReply(ctx, "cid_dm_a", inbound, dmTicket, "已受理。"); err != nil {
		t.Fatal(err)
	}
	if len(sender.mentions) != 0 {
		t.Fatalf("expected no mentions in direct chat, got %v", sender.mentions)
	}
}

func TestOrchestrator_OnlyFirstValidDispositionRuns(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_ack", Key: "ACK", Name: "Ack", AgentConfig: domain.DefaultProjectAgentConfig()}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{fn: func(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
		result := toolCallResponse("create_ticket", `{"title":"摄像头黑屏打不开"}`)
		result.Message.ToolCalls = append(result.Message.ToolCalls, llm.ToolCall{
			ID: "duplicate", Type: "function", Function: llm.ToolCallFunction{Name: "create_ticket", Arguments: `{"title":"重复建单"}`},
		})
		return result, nil
	}})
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
		t.Fatalf("expected the server to send a ticket acknowledgement, got %q", sender.text)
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
		"调用 query_ticket，系统会读取工单并回复当前进度",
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

// The dispatcher only decides whether a message is a business request and whether an open ticket
// owns it. Product questions are accepted as tickets instead of being answered here.
func TestDispatcher_PromptSendsEveryBusinessRequestToATicket(t *testing.T) {
	prompt := BuildSystemPrompt(&domain.Project{Key: "ERP"}, nil)
	for _, want := range []string{"是否涉及已有工单、是否为业务诉求", "一律建单", "扫码激活入口在哪", "调度不直接给出产品操作答案"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected dispatcher prompt to contain %q", want)
		}
	}
	if strings.Contains(prompt, "问答") || strings.Contains(prompt, "ask_qa") {
		t.Fatalf("dispatcher prompt still describes a Q&A path: %s", prompt)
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
			return toolCallResponse("reply_duty", `{}`), nil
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
	if !strings.Contains(sender.text, "Greet技术支持助手") {
		t.Fatalf("expected duty reply, got %q", sender.text)
	}
	if !reflect.DeepEqual(sender.mentions, []string{"u_chat"}) {
		t.Fatalf("expected group greeting reply to @ sender u_chat, got %v", sender.mentions)
	}
	if tks, _ := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID}); len(tks) != 0 {
		t.Fatalf("expected 0 tickets for greeting, got %d", len(tks))
	}

	// 2. Direct chat capability inquiries use the separate, tool-free model.
	prj.Name = "听鉴"
	prj.ProfileMD = "听鉴项目支持询问工作台和笔录录制。"
	dmSender := &captureMentionsSender{}
	const reply = "我擅长受理询问工作台和笔录录制的问题，您可以直接描述遇到的现象。"
	answer := reply
	var chatCalls int
	dmOrch := NewOrchestrator(st, nil, dmSender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
			if req.ProfileName == "fast-chat" {
				chatCalls++
				if len(req.Tools) != 0 || len(req.Messages) != 2 || req.Messages[1].Content != "你擅长什么？" ||
					!strings.Contains(req.Messages[0].Content, prj.ProfileMD) ||
					!strings.Contains(req.Messages[0].Content, "听鉴技术支持助手") {
					t.Fatalf("unexpected duty model request: %+v", req)
				}
				return &llm.ChatResponse{FinishReason: "stop", Message: llm.Message{Role: "assistant", Content: answer}}, nil
			}
			return toolCallResponse("reply_duty", `{}`), nil
		},
	})
	dmInbound := channel.InboundMessage{
		Channel: "dingtalk", ConvPlatformID: "cid_dm_grt", ConvType: channel.ConvDirect,
		PlatformMsgID: "m_dm_grt", SenderID: "u_dm", SenderName: "小红", Text: "你擅长什么？",
	}
	runDuty := func() {
		t.Helper()
		if _, _, err := dmOrch.RunOnce(ctx, prj, "cid_dm_grt", "strong", "im.direct", nil, []channel.InboundMessage{dmInbound}, dmInbound, RunOptions{DutyChatProfile: "fast-chat"}); err != nil {
			t.Fatalf("DM RunOnce failed: %v", err)
		}
	}
	runDuty()
	if dmSender.text != reply || len(dmSender.mentions) != 0 || chatCalls != 1 {
		t.Fatalf("unexpected direct reply %q mentions=%v chatCalls=%d", dmSender.text, dmSender.mentions, chatCalls)
	}
	answer = "请打开 https://example.invalid/ 查看。"
	runDuty()
	if !strings.Contains(dmSender.text, "听鉴技术支持助手") || strings.Contains(dmSender.text, "https://") || chatCalls != 2 {
		t.Fatalf("unsafe output should use fallback, got %q chatCalls=%d", dmSender.text, chatCalls)
	}
	answer = "我是 NiuMa 技术支持助手。"
	runDuty()
	if !strings.Contains(dmSender.text, "听鉴技术支持助手") || strings.Contains(dmSender.text, "NiuMa") || chatCalls != 3 {
		t.Fatalf("platform identity should use project fallback, got %q chatCalls=%d", dmSender.text, chatCalls)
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

	var calls int
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
			calls++
			return toolCallResponse("query_ticket", `{"ticket_id":"tkt_prog_1"}`), nil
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
	if calls != 1 {
		t.Fatalf("progress should use one model call, got %d", calls)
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

// A usage question is a business request: it is accepted as a ticket that the ticket agent
// answers from the knowledge base. The dispatcher does not answer it itself.
func TestOrchestrator_UsageConsultationCreatesTicketWithoutAnswering(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_qa", Key: "QA", AgentConfig: domain.DefaultProjectAgentConfig()}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	llmCalls := 0
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
			llmCalls++
			for _, td := range req.Tools {
				if td.Function.Name == "ask_qa" {
					t.Fatalf("dispatcher must not offer a Q&A tool: %+v", req.Tools)
				}
			}
			return toolCallResponse("create_ticket", `{"title":"咨询扫码激活入口","summary":"提问人找不到扫码激活的入口","symptom_text":"扫码激活入口在哪","context_message_ids":["shot"]}`), nil
		},
	})
	var linked []channel.InboundMessage
	orch.OnTicketMessageLinked = func(_ context.Context, _ *domain.Project, _ string, initial bool, msgs []channel.InboundMessage) {
		if !initial {
			t.Fatal("creation should link initial material")
		}
		linked = append(linked, msgs...)
	}
	now := time.Now().UTC()
	shot := channel.InboundMessage{Channel: "dingtalk", ConvPlatformID: "cid_q", ConvType: channel.ConvGroup, PlatformMsgID: "shot",
		SenderID: "u_1", SenderName: "张三", Kind: "picture", SentAt: now.Add(-time.Minute)}
	in := channel.InboundMessage{Channel: "dingtalk", ConvPlatformID: "cid_q", ConvType: channel.ConvGroup, PlatformMsgID: "question",
		SenderID: "u_1", SenderName: "张三", Text: "扫码激活入口在哪", MentionsBot: true, SentAt: now}
	_, res, err := orch.RunOnce(ctx, prj, "cid_q", "strong", "im.mention", nil, []channel.InboundMessage{shot, in}, in, RunOptions{})
	if err != nil {
		t.Fatalf("RunOnce failed: %v", err)
	}
	if llmCalls != 1 || res == nil || res.StopReason != "yield" {
		t.Fatalf("expected the ticket acknowledgement to end the turn after one step, calls=%d res=%+v", llmCalls, res)
	}
	tickets, err := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if err != nil || len(tickets) != 1 {
		t.Fatalf("tickets = %+v, err = %v", tickets, err)
	}
	tk := tickets[0]
	symptom, err := st.GetSymptom(ctx, tk.ID)
	if tk.Number != "QA-1" || tk.Status != domain.TicketStatusInvestigating || tk.HandlingMode != domain.HandlingModeAI ||
		tk.Title != "咨询扫码激活入口" || err != nil || symptom.Text != "扫码激活入口在哪" {
		t.Fatalf("ticket = %+v, symptom = %+v, err = %v", tk, symptom, err)
	}
	if !strings.Contains(sender.text, "QA-1") || !strings.Contains(sender.text, "已为您创建工单") {
		t.Fatalf("expected only the ticket acknowledgement, got %q", sender.text)
	}
	if !reflect.DeepEqual(sender.mentions, []string{"u_1"}) {
		t.Fatalf("expected the acknowledgement to mention the asker, got %v", sender.mentions)
	}
	// The screenshot sent before the question is part of the ticket, handed over for download.
	events, err := st.ListTicketEvents(ctx, tk.ID)
	if err != nil {
		t.Fatal(err)
	}
	var linkedIDs []string
	for _, ev := range events {
		if ev.Type != "im_message" {
			continue
		}
		var payload struct {
			PlatformMsgID string `json:"platform_msg_id"`
		}
		if json.Unmarshal(ev.Payload, &payload) != nil {
			t.Fatalf("im_message payload = %s", ev.Payload)
		}
		linkedIDs = append(linkedIDs, payload.PlatformMsgID)
	}
	if !reflect.DeepEqual(linkedIDs, []string{"shot", "question"}) || len(linked) != 2 {
		t.Fatalf("linked conversation = %v, messages handed over = %d", linkedIDs, len(linked))
	}
}

// A question that belongs to a ticket under human handling stays silent: no new ticket, no reply.
func TestOrchestrator_FreeTextWithoutDispositionFailsForRetry(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "p1", Key: "TJ"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	sender := &captureMentionsSender{}
	calls := 0
	orch := NewOrchestrator(st, nil, sender, nil, &funcProvider{fn: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
		calls++
		if calls == 2 && !strings.Contains(req.Messages[len(req.Messages)-1].Content, "请调用一个处置工具") {
			t.Fatal("the model did not get a correction")
		}
		return &llm.ChatResponse{FinishReason: "stop", Message: llm.Message{Role: "assistant", Content: "请在设置里打开扫码激活入口。"}}, nil
	}})
	inbound := channel.InboundMessage{Text: "扫码激活入口在哪", ConvType: channel.ConvDirect, ConvPlatformID: "conv", PlatformMsgID: "question"}
	run, res, err := orch.RunOnce(ctx, prj, "conv", "test", "im.direct", nil, nil, inbound, RunOptions{})
	if !errors.Is(err, errMissingDispatchAction) || run.Status != "failed" || res.StopReason != "missing_outcome" || calls != 2 {
		t.Fatalf("run=%+v, result=%+v, calls=%d, err=%v", run, res, calls, err)
	}
	if sender.text != "" {
		t.Fatalf("forwarded model text: %q", sender.text)
	}
}

func TestOrchestrator_FreeFormReplyCannotBypassTicketAction(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "p1", Key: "TJ"}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	sender := &captureMentionsSender{}
	calls := 0
	orch := NewOrchestrator(st, nil, sender, nil, &funcProvider{fn: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
		calls++
		switch calls {
		case 1:
			return toolCallResponse("reply", `{"text":"未核验的产品建议"}`), nil
		case 2:
			return toolCallResponse("reply_duty", `{"text":"未核验的产品建议"}`), nil
		case 3:
			if sender.text != "" || !strings.Contains(req.Messages[len(req.Messages)-1].Content, "只接受空对象") {
				t.Fatalf("invalid reply was accepted: %q", sender.text)
			}
			return toolCallResponse("create_ticket", `{"title":"扫码激活入口在哪","symptom_text":"扫码激活入口在哪"}`), nil
		default:
			t.Fatal("dispatch continued after a successful action")
			return nil, nil
		}
	}})
	inbound := channel.InboundMessage{Text: "扫码激活入口在哪", ConvType: channel.ConvDirect, ConvPlatformID: "conv", PlatformMsgID: "question"}
	if _, _, err := orch.RunOnce(ctx, prj, "conv", "test", "im.direct", nil, nil, inbound, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	tickets, err := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID})
	if err != nil || len(tickets) != 1 || !strings.Contains(sender.text, "已为您创建工单 TJ-1") {
		t.Fatalf("tickets=%+v, reply=%q, err=%v", tickets, sender.text, err)
	}
}

func TestOrchestrator_QuestionLinkedToHumanTicketRemainsSilent(t *testing.T) {
	ctx := context.Background()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "prj_human", Key: "HUM", AgentConfig: domain.DefaultProjectAgentConfig()}
	ticket := &domain.Ticket{ID: "tkt_human", ProjectID: prj.ID, HandlingMode: domain.HandlingModeHuman}
	if err := st.CreateTicket(ctx, ticket); err != nil {
		t.Fatal(err)
	}
	sender := &captureMentionsSender{}
	step := 0
	orch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{fn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
		step++
		switch step {
		case 1:
			return toolCallResponse("create_ticket", `{"title":"尝试绕过人工接管建单"}`), nil
		case 2:
			return toolCallResponse("reply_duty", `{}`), nil
		default:
			return toolCallResponse("ignore_message", `{"reason":"人工接管","ticket_id":"tkt_human"}`), nil
		}
	}})
	in := channel.InboundMessage{Text: "如何操作？", ConvType: channel.ConvDirect, ConvPlatformID: "conv", PlatformMsgID: "question"}
	if _, _, err := orch.RunOnce(ctx, prj, "conv", "fast", "im.direct", []*domain.Ticket{ticket}, nil, in,
		RunOptions{LinkedTicketID: ticket.ID}); err != nil {
		t.Fatal(err)
	}
	if tickets, _ := st.ListTickets(ctx, store.TicketFilter{ProjectID: prj.ID}); len(tickets) != 1 || tickets[0].ID != ticket.ID {
		t.Fatalf("a conversation under human handling must not get a new ticket: %+v", tickets)
	}
	if sender.text != "" {
		t.Fatalf("human ticket emitted a reply: %q", sender.text)
	}
}

func toolCallResponse(name, args string) *llm.ChatResponse {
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
	type capturedReq struct {
		system    string
		toolNames []string
		user      string
	}
	var captured []capturedReq

	runCase := func(convType channel.ConvType, trigger string, silent bool) {
		t.Helper()
		orch := NewOrchestrator(st, nil, &captureMentionsSender{}, channel.NewOutboundGuard(), &funcProvider{
			fn: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
				names := make([]string, 0, len(req.Tools))
				for _, td := range req.Tools {
					names = append(names, td.Function.Name)
				}
				captured = append(captured, capturedReq{
					system:    req.Messages[0].Content,
					toolNames: names,
					user:      req.Messages[1].Content,
				})
				if silent || trigger == "im.context" {
					return toolCallResponse("ignore_message", `{"reason":"无关消息"}`), nil
				}
				return toolCallResponse("reply_duty", `{}`), nil
			},
		})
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
	// Routing only: the dispatcher classifies and routes, it has no knowledge tool of its own.
	wantTools := []string{
		"create_ticket", "append_to_ticket", "query_ticket", "escalate_ticket",
		"close_ticket", "ignore_message", "reply_duty",
		"clarify_pending_material", "discard_pending_material", "reassign_ticket_messages",
	}
	if !reflect.DeepEqual(captured[0].toolNames, wantTools) {
		t.Fatalf("dispatcher tools = %v, want %v", captured[0].toolNames, wantTools)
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

func TestOrchestrator_ReporterConfirmationClosesAnsweredTicket(t *testing.T) {
	ctx := t.Context()
	st := store.NewMemoryStore()
	prj := &domain.Project{ID: "confirm-project", Key: "TJ", AgentConfig: domain.DefaultProjectAgentConfig()}
	if err := st.CreateProject(ctx, prj); err != nil {
		t.Fatal(err)
	}
	msg := channel.InboundMessage{
		ProjectID: prj.ID, AccountID: "bot", Channel: domain.IMDingTalk,
		ConvPlatformID: "direct-conversation", ConvType: channel.ConvDirect,
		SenderID: "reporter", Text: "TJ-3 问题已解决",
	}
	makeTicket := func(id, number string) *domain.Ticket {
		t.Helper()
		tk := &domain.Ticket{
			ID: id, ProjectID: prj.ID, Number: number, Status: domain.TicketStatusAnswered, HandlingMode: domain.HandlingModeAI,
			SourceAccountID: msg.AccountID, SourceChannel: msg.Channel,
			ReporterID: msg.SenderID, ConversationType: string(msg.ConvType), ConversationID: msg.ConvPlatformID,
			AIConclusion: &domain.Conclusion{Summary: "已核对", Evidence: []domain.Evidence{{Type: "kb", Path: "guide.md"}}},
		}
		if err := st.CreateTicket(ctx, tk); err != nil {
			t.Fatal(err)
		}
		return tk
	}
	tk, other := makeTicket("resolve-ticket", "TJ-3"), makeTicket("other-ticket", "TJ-30")
	sender := &captureMentionsSender{}
	orch := NewOrchestrator(st, nil, sender, channel.NewOutboundGuard(), &funcProvider{
		fn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			return &llm.ChatResponse{FinishReason: "tool_calls", Message: llm.Message{
				Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "confirm", Type: "function",
					Function: llm.ToolCallFunction{Name: "close_ticket", Arguments: `{"ticket_id":"resolve-ticket","reason":"提问人确认恢复"}`}}},
			}}, nil
		},
	})
	if _, _, err := orch.RunOnce(ctx, prj, msg.ConvPlatformID, "test", "im.direct", []*domain.Ticket{tk, other}, nil, msg, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetTicket(ctx, tk.ID)
	if err != nil || got.Status != domain.TicketStatusClosed || got.Resolution != "reporter_confirmed" {
		t.Fatalf("explicit confirmation did not resolve ticket: %+v %v", got, err)
	}
	gotOther, err := st.GetTicket(ctx, other.ID)
	if err != nil || gotOther.Status != domain.TicketStatusAnswered {
		t.Fatalf("unrelated ticket was changed: %+v %v", gotOther, err)
	}
}
