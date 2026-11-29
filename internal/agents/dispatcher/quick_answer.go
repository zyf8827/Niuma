package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"time"

	"niuma/internal/agents/qa"
	"niuma/internal/channel"
	"niuma/internal/domain"

	"niuma/internal/harness/tool"
	"niuma/internal/store"
)

type quickAnswerTool struct {
	run func(context.Context, []string) (tool.Result, error)
}

func (*quickAnswerTool) Name() string { return "ask_qa" }
func (*quickAnswerTool) Description() string {
	return "将独立的使用咨询或可能已有说明的问题交给问答 Agent。调度会根据结果回复、追问或转工单。不要与其他处置工具同时调用。"
}
func (*quickAnswerTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"context_message_ids":{"type":"array","maxItems":4,"items":{"type":"string"},"description":"当前会话中理解本问题必须参考的消息 ID，按需提供"}},"additionalProperties":false}`)
}
func (*quickAnswerTool) Permission() tool.Permission { return tool.PermTicketMutate }
func (*quickAnswerTool) Yields() bool                { return true }
func (t *quickAnswerTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct {
		ContextIDs []string `json:"context_message_ids"`
	}
	if json.Unmarshal(args, &in) != nil || len(in.ContextIDs) > 4 {
		return tool.Result{Output: "问答参数无效", IsError: true}, nil
	}
	return t.run(ctx, in.ContextIDs)
}

func qaContext(inbound channel.InboundMessage, window []channel.InboundMessage, selected []string) []channel.InboundMessage {
	var messages []channel.InboundMessage
	for _, msg := range window {
		if msg.ConvPlatformID != inbound.ConvPlatformID || msg.PlatformMsgID == "" || msg.PlatformMsgID == inbound.PlatformMsgID {
			continue
		}
		if msg.PlatformMsgID == inbound.ReplyToMsgID || slices.Contains(selected, msg.PlatformMsgID) {
			messages = append(messages, msg)
		}
	}
	return messages
}

func qaAttachmentKinds(msg channel.InboundMessage) string {
	var tags []string
	for _, kind := range []string{msg.Kind, "picture", "file", "audio", "video"} {
		if kind == msg.Kind || slices.ContainsFunc(msg.Attachments, func(a channel.InboundAttachment) bool { return a.Kind == kind }) {
			switch kind {
			case "picture", "image", "file", "video", "audio", "voice", "richtext":
				if tag := formatMessageKindTag(kind); !slices.Contains(tags, tag) {
					tags = append(tags, tag)
				}
			}
		}
	}
	return strings.Join(tags, "")
}

func (o *Orchestrator) handleQA(ctx context.Context, create *createTicketTool, profile string, selected []string, check func(context.Context) (bool, error), deadline time.Time, previous *domain.QARecord) (tool.Result, error) {
	question := qa.Text(create.inbound.Text, 2000)
	related := qaContext(create.inbound, create.window, selected)
	var input strings.Builder
	if previous != nil {
		question = qa.Text(previous.Question, 2000)
		fmt.Fprintf(&input, "原问题：%s\n上轮问答输入：%s\n上轮答复：%s\n", question,
			qa.Text(previous.ConversationInput, 3000), qa.Text(previous.Conclusion, 800))
		for _, msg := range append([]channel.InboundMessage{create.inbound}, related...) {
			fmt.Fprintf(&input, "补充消息：%s %s\n", qaAttachmentKinds(msg), qa.Text(msg.Text, 600))
			for _, file := range msg.Attachments[:min(4, len(msg.Attachments))] {
				if name := qa.Text(file.FileName, 120); name != "" {
					fmt.Fprintf(&input, "附件名称：%s\n", name)
				}
			}
		}
	} else {
		fmt.Fprintf(&input, "当前问题：%s %s\n", qaAttachmentKinds(create.inbound), question)
		for _, msg := range related {
			fmt.Fprintf(&input, "相关对话：%s %s\n", qaAttachmentKinds(msg), qa.Text(msg.Text, 600))
		}
	}
	record := domain.QARecord{
		ID: domain.NewID("qa"), ProjectID: create.prj.ID, Question: question,
		Status: domain.QARunning, CreatedAt: time.Now().UTC(),
		ConversationID: create.convID, SenderID: create.inbound.SenderID,
		SourceAccountID: create.inbound.AccountID, SourceChannel: create.inbound.Channel, ConversationType: string(create.inbound.ConvType),
		QuestionMessageID: create.inbound.PlatformMsgID, ConversationInput: input.String(),
	}
	if err := o.store.SaveQARecord(ctx, record); err != nil {
		return tool.Result{}, err
	}
	if o.OnHandoff != nil {
		o.OnHandoff("dispatcher", "qa")
	}
	handoff, runErr := qa.New(o.store, o.KB, o.mem, o.guard, o.provider).Run(ctx, &record, create.prj.Key, profile, input.String(), deadline)
	save := func() error {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return o.store.SaveQARecord(saveCtx, record)
	}
	if err := save(); err != nil {
		return tool.Result{}, err
	}
	if runErr != nil {
		return tool.Result{}, runErr
	}
	if ctx.Err() != nil {
		return tool.Result{}, ctx.Err()
	}
	if o.OnHandoff != nil {
		o.OnHandoff("qa", "dispatcher")
	}
	if check != nil {
		blocked, err := check(ctx)
		if err != nil || blocked {
			return tool.Result{Output: "事项已关联工单，问答已结束", Yields: true}, err
		}
	}
	if record.Status == domain.QANeedsTicket {
		create.qa = &handoff
		title := qa.Text(question, 120)
		if title == "" {
			title = "需要进一步排查的问题"
		}
		create.window = related
		if previous == nil {
			create.inbound.Text = question
		}
		var participants []string
		for _, msg := range related {
			participants = append(participants, msg.SenderID)
		}
		args, _ := json.Marshal(map[string]any{"title": title, "summary": question, "symptom_text": question, "participant_ids": participants})
		result, err := create.Run(ctx, args, nil)
		if err != nil || result.IsError {
			record.TransferFailed = true
			if err == nil {
				err = errors.New("QA handoff ticket write failed")
			}
			return tool.Result{Output: "转工单失败", Yields: true}, errors.Join(err, save())
		}
		return result, nil
	}
	if create.replyTool != nil {
		canContinue := record.Status == domain.QAAnswered || record.Status == domain.QAClarify
		if canContinue {
			create.replyTool.qaRecordID = record.ID
			defer func() { create.replyTool.qaRecordID = "" }()
		}
		args, _ := json.Marshal(map[string]any{"text": record.Conclusion, "mention_ids": []string{create.inbound.SenderID}})
		result, err := create.replyTool.Run(ctx, args, nil)
		if err == nil && !result.IsError && canContinue && strings.HasPrefix(result.Output, "sent:") {
			record.Delivered = true
			record.AnswerMessageID = strings.TrimPrefix(result.Output, "sent:")
			return result, save()
		}
		return result, err
	}
	return tool.Result{Output: "问答已记录", Yields: true}, nil
}

// Match explicit failure feedback. Unquoted replies require a unique recent answer.
var qaFailureFeedback = regexp.MustCompile(`^(?:(?:你的(?:回复|回答)|这个(?:办法|方法)|我试了|试了)[，, ]*)?(?:答错了|不对|不行|不管用|没用|没有用|无效|不正确|有误|没有解决|没解决|未解决|仍未解决|无法解决|解决不了|还是(?:不行|没用|报错|失败|无法|打不开|不能)|仍然(?:不行|报错|失败|无法|打不开|不能)|按.{0,20}(?:还是|仍然|依然)(?:不行|报错|失败|无法|打不开|不能))`)

func IsQAFailureFeedback(text string) bool {
	return qaFailureFeedback.MatchString(strings.TrimLeft(strings.TrimSpace(text), "，。！？,.!? "))
}

func FindQAFeedback(ctx context.Context, st store.Store, projectID, convID string, in channel.InboundMessage) (*domain.QARecord, error) {
	if in.SenderID == "" || convID == "" || !IsQAFailureFeedback(in.Text) {
		return nil, nil
	}
	since := time.Now().Add(-30 * time.Minute)
	previous, err := st.FindQAFeedback(ctx, projectID, convID, in.SenderID, in.ReplyToMsgID, since, in.AccountID, in.Channel, string(in.ConvType))
	// Transports without a quotable answer can still match a unique recent answer on explicit triggers.
	if err == nil && previous == nil && in.ReplyToMsgID != "" && (in.MentionsBot || in.ConvType == channel.ConvDirect) {
		previous, err = st.FindQAFeedback(ctx, projectID, convID, in.SenderID, "", since, in.AccountID, in.Channel, string(in.ConvType))
		if previous != nil && previous.AnswerMessageID != "" {
			previous = nil
		}
	}
	return previous, err
}

func (o *Orchestrator) handleQAFeedback(ctx context.Context, create *createTicketTool, appendTool *appendToTicketTool) (bool, error) {
	in := create.inbound
	feedback := strings.TrimLeft(strings.TrimSpace(in.Text), "，。！？,.!? ")
	previous, err := FindQAFeedback(ctx, o.store, create.prj.ID, create.convID, in)
	if err != nil || previous == nil {
		return false, err
	}
	if previous.TicketID != "" {
		args, _ := json.Marshal(map[string]string{"ticket_id": previous.TicketID})
		result, err := appendTool.Run(ctx, args, nil)
		if result.IsError && err == nil {
			err = errors.New("failed to append QA feedback to its ticket")
		}
		return true, err
	}
	feedback = qa.Text(feedback, 2000)
	create.qa = &qa.Handoff{
		RunID: previous.ID, Reason: "提问人反馈问答未解决问题",
		Problem:     previous.ConversationInput + "\n先前答复：" + previous.Conclusion + "\n提问人反馈：" + feedback,
		Observation: feedback,
	}
	create.window = qaContext(in, create.window, []string{previous.QuestionMessageID})
	if question := strings.TrimSpace(previous.Question); question != "" && question != feedback {
		seen := false
		for _, msg := range create.window {
			if strings.TrimSpace(msg.Text) == question {
				seen = true
				break
			}
		}
		if !seen {
			create.window = append(create.window, channel.InboundMessage{SenderID: in.SenderID, SenderName: in.SenderName, Text: question})
		}
	}
	create.inbound.Text = feedback
	title := qa.Text(previous.Question, 120)
	if title == "" {
		title = "问答未解决的问题"
	}
	args, _ := json.Marshal(map[string]string{"title": title, "summary": previous.Question + "\n提问人反馈：" + feedback, "symptom_text": feedback})
	result, err := create.Run(ctx, args, nil)
	if result.IsError && err == nil {
		err = errors.New("failed to create ticket from QA feedback")
	}
	return true, err
}
