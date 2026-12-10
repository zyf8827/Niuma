package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"niuma/internal/domain"
)

func TestIMDelivery_Memory(t *testing.T) {
	checkIMDelivery(t, NewMemoryStore())
}

func TestIMDelivery_Postgres(t *testing.T) {
	dsn := os.Getenv("NIUMA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("NIUMA_TEST_DATABASE_URL is unset")
	}
	st, err := NewPostgresStore(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkIMDelivery(t, st)
}

func checkIMDelivery(t *testing.T, st Store) {
	t.Helper()
	ctx := t.Context()
	p := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("IM"), Name: "IM"}
	if err := st.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	if pg, ok := st.(*PostgresStore); ok {
		defer func() {
			if _, err := pg.pool.Exec(context.Background(), "DELETE FROM projects WHERE id=$1", p.ID); err != nil {
				t.Errorf("cleanup project: %v", err)
			}
		}()
	}
	account := domain.IMAccount{Platform: domain.IMDingTalk, ID: domain.NewID("ima"), ProjectID: p.ID, Name: "A", AppKey: p.ID, AppSecret: "secret", Enabled: true, Mode: "http"}
	if err := st.SaveIMAccount(ctx, &account); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	entry := domain.IMInbound{ID: domain.NewID("imi"), DedupeKey: p.ID, SessionKey: p.ID, Payload: []byte(`{}`), NextAt: now}
	if err := st.AcceptIMInbound(ctx, entry); err != nil {
		t.Fatal(err)
	}
	entry.ID = domain.NewID("imi")
	if err := st.AcceptIMInbound(ctx, entry); err != nil {
		t.Fatal(err)
	}
	in, err := st.ClaimIMInbound(ctx, now, now.Add(time.Second), "first")
	if err != nil {
		t.Fatal(err)
	}
	tk := &domain.Ticket{ID: domain.NewID("tkt"), ProjectID: p.ID, Number: p.Key + "-1", Title: "Test", Status: domain.TicketStatusInvestigating,
		HandlingMode: domain.HandlingModeAI, ConversationType: "group", ConversationID: "group", SourceChannel: "dingtalk",
		SourceAccountID: account.ID, CreatedAt: now, UpdatedAt: now, LastActivityAt: now}
	if err := st.CreateTicket(WithIMInbound(ctx, in), tk); err != nil {
		t.Fatal(err)
	}
	recovered, err := st.ClaimIMInbound(ctx, now.Add(2*time.Second), now.Add(time.Minute), "recovered")
	if err != nil || recovered.ID != in.ID || recovered.TicketID != tk.ID {
		t.Fatalf("recovered inbox=%+v, err=%v", recovered, err)
	}
	recovered.State = "done"
	if err := st.FinishIMInbound(ctx, recovered); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimIMInbound(ctx, now.Add(2*time.Second), now.Add(time.Minute), "unexpected"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deduplication: %v", err)
	}
	pulled := domain.IMInbound{ID: domain.NewID("imi"), DedupeKey: p.ID + ":dws", SessionKey: p.ID,
		Payload: []byte(`{"Source":"pull"}`), State: "context", NextAt: now}
	if err := st.AcceptIMInbound(ctx, pulled); err != nil {
		t.Fatal(err)
	}
	if rows, err := st.ListIMContext(ctx, p.ID, now.Add(-time.Minute), 1, false); err != nil || len(rows) != 1 || string(rows[0]) != "{}" {
		t.Fatalf("Bot context without dws: %s %v", rows, err)
	}
	if rows, err := st.ListIMContext(ctx, p.ID, now.Add(-time.Minute), 2, true); err != nil || len(rows) != 2 {
		t.Fatalf("Bot context with dws: %s %v", rows, err)
	}
	d, err := st.ClaimIMDelivery(ctx, now.Add(2*time.Second), now.Add(3*time.Second))
	if err != nil || d.TicketID != tk.ID || d.AccountID != account.ID {
		t.Fatalf("ack delivery=%+v err=%v", d, err)
	}
	if _, err := st.ClaimIMDelivery(ctx, now.Add(4*time.Second), now.Add(time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ambiguous send was retried: %v", err)
	}
	final, err := st.GetIMDelivery(ctx, d.ID)
	if err != nil || final.State != "unknown" {
		t.Fatalf("delivery status=%+v, err=%v", final, err)
	}

	appendAt := now.Add(5 * time.Second)
	payload := []byte(`{"AccountID":"` + account.ID + `"}`)
	appendIn := domain.IMInbound{ID: domain.NewID("imi"), DedupeKey: p.ID + ":append", SessionKey: p.ID, Payload: payload, NextAt: appendAt}
	if err := st.AcceptIMInbound(ctx, appendIn); err != nil {
		t.Fatal(err)
	}
	appendIn, err = st.ClaimIMInbound(ctx, appendAt, appendAt.Add(time.Second), "blocked")
	if err != nil {
		t.Fatal(err)
	}
	appendIn.State, appendIn.Result = "pending", "model_unconfigured"
	if err := st.FinishIMInbound(ctx, appendIn); err != nil {
		t.Fatal(err)
	}
	if blocked, err := st.HasBlockedIMInbound(ctx, account.ID); err != nil || !blocked {
		t.Fatalf("configuration block: %v %v", blocked, err)
	}
	appendIn, err = st.ClaimIMInbound(ctx, appendAt, appendAt.Add(time.Second), "append")
	if err != nil || appendIn.Attempts != 1 || appendIn.Result != "model_unconfigured" {
		t.Fatalf("claim again: %+v %v", appendIn, err)
	}
	tk.UpdatedAt = appendAt
	ev := &domain.TicketEvent{ID: domain.NewID("tevt"), TicketID: tk.ID, Type: "im_message", CreatedAt: appendAt}
	if err := st.UpdateTicket(WithIMAppendAcknowledgement(WithIMInbound(ctx, appendIn)), tk, ev); err != nil {
		t.Fatal(err)
	}
	// Simulate a process exit before the inbox is marked done.
	recovered, err = st.ClaimIMInbound(ctx, appendAt.Add(2*time.Second), appendAt.Add(time.Minute), "recovered-append")
	if err != nil || recovered.TicketID != tk.ID {
		t.Fatalf("append effect did not survive the lease: %+v %v", recovered, err)
	}
	d, err = st.ClaimIMDelivery(ctx, appendAt, appendAt.Add(time.Minute))
	if err != nil || d.TicketID != tk.ID || d.Kind != "append_ack" {
		t.Fatalf("append acknowledgement not committed with the material: %+v %v", d, err)
	}
	if blocked, err := st.HasBlockedIMInbound(ctx, account.ID); err != nil || blocked {
		t.Fatalf("running item must clear the debug warning: %v %v", blocked, err)
	}
	recovered.State, recovered.Result = "done", ""
	if err := st.FinishIMInbound(ctx, recovered); err != nil {
		t.Fatal(err)
	}
	d.State = "sent"
	if err := st.FinishIMDelivery(ctx, d, nil); err != nil {
		t.Fatal(err)
	}

}

func TestIMAccountPlatformScope_Memory(t *testing.T) {
	checkIMAccountPlatformScope(t, NewMemoryStore())
}

func TestIMAccountPlatformScope_Postgres(t *testing.T) {
	dsn := os.Getenv("NIUMA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("NIUMA_TEST_DATABASE_URL is unset")
	}
	st, err := NewPostgresStore(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkIMAccountPlatformScope(t, st)
}

func checkIMAccountPlatformScope(t *testing.T, st Store) {
	t.Helper()
	ctx := t.Context()
	p := &domain.Project{ID: domain.NewID("prj"), Key: domain.NewID("IM"), Name: "IM"}
	if err := st.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	dt := domain.IMAccount{Platform: domain.IMDingTalk, ID: domain.NewID("ima"), ProjectID: p.ID, Name: "钉钉", AppKey: p.ID, AppSecret: "secret", Mode: "http", Enabled: true}
	missingPlatform := dt
	missingPlatform.Platform = ""
	if err := st.SaveIMAccount(ctx, &missingPlatform); !errors.Is(err, ErrConflict) {
		t.Fatalf("missing platform: %v", err)
	}
	fs := dt
	fs.ID, fs.Platform, fs.Name = domain.NewID("ima"), domain.IMFeishu, "飞书"
	fs.CallbackToken, fs.CallbackAESKey = "token", "encrypt"
	wx := dt
	wx.ID, wx.Platform, wx.Name, wx.RobotCode = domain.NewID("ima"), domain.IMWeCom, "企业微信", "100001"
	for _, account := range []*domain.IMAccount{&dt, &fs, &wx} {
		if err := st.SaveIMAccount(ctx, account); err != nil {
			t.Fatal(err)
		}
	}
	second := wx
	second.ID, second.RobotCode, second.Revision = domain.NewID("ima"), "100002", 0
	if err := st.SaveIMAccount(ctx, &second); err != nil {
		t.Fatal(err)
	}
	duplicate := wx
	duplicate.ID, duplicate.Revision = domain.NewID("ima"), 0
	if err := st.SaveIMAccount(ctx, &duplicate); !errors.Is(err, ErrConflict) {
		t.Fatalf("same CorpID and AgentId must conflict: %v", err)
	}
	fs.CallbackToken = "rotated"
	if err := st.SaveIMAccount(ctx, &fs); err != nil {
		t.Fatal(err)
	}
	items, err := st.ListIMAccounts(ctx, p.ID)
	if err != nil || len(items) != 4 {
		t.Fatalf("accounts=%d err=%v", len(items), err)
	}
	for _, item := range items {
		if item.ID == fs.ID && (item.Platform != domain.IMFeishu || item.CallbackToken != "rotated" || item.CallbackAESKey != "encrypt") {
			t.Fatal("platform credentials were not persisted")
		}
	}
	checkDwsGroupAssignments(t, st, dt)
}

func checkDwsGroupAssignments(t *testing.T, st Store, bot domain.IMAccount) {
	t.Helper()
	ctx := t.Context()
	bot.PullContext, bot.DwsGroupIDs = true, []string{bot.ProjectID}
	if err := st.SaveIMAccount(ctx, &bot); err != nil {
		t.Fatal(err)
	}
	other := bot
	other.ID, other.AppKey, other.Revision = domain.NewID("ima"), bot.AppKey+"-other", 0
	other.PullContext = false
	if err := st.SaveIMAccount(ctx, &other); err != nil {
		t.Fatalf("inactive dws groups should be allowed to overlap: %v", err)
	}
	other.PullContext = true
	if err := st.SaveIMAccount(ctx, &other); !errors.Is(err, ErrDwsGroupConflict) {
		t.Fatalf("same dws group should only be pulled once: %v", err)
	}
}

func TestIMInbound_DebounceAndPendingClarification_Memory(t *testing.T) {
	checkIMInboundDebounceAndClarification(t, NewMemoryStore())
}

func TestIMInbound_DebounceAndPendingClarification_Postgres(t *testing.T) {
	dsn := os.Getenv("NIUMA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("NIUMA_TEST_DATABASE_URL is unset")
	}
	st, err := NewPostgresStore(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	checkIMInboundDebounceAndClarification(t, st)
}

func checkIMInboundDebounceAndClarification(t *testing.T, st Store) {
	t.Helper()
	ctx := t.Context()
	session := domain.NewID("sess")
	now := time.Now().UTC()

	// Delayed bare attachment #1, then #2 slides deadline, then immediate text wakes both.
	ids := domain.NewIDs("imi", 3)
	in1 := domain.IMInbound{
		ID: ids[0], DedupeKey: session + ":1", SessionKey: session,
		Payload: []byte(`{"PlatformMsgID":"m1","SenderID":"u1"}`), NextAt: now.Add(10 * time.Second),
	}
	if err := st.AcceptIMInbound(ctx, in1); err != nil {
		t.Fatal(err)
	}
	in2 := domain.IMInbound{
		ID: ids[1], DedupeKey: session + ":2", SessionKey: session,
		Payload: []byte(`{"PlatformMsgID":"m2","SenderID":"u1"}`), NextAt: now.Add(15 * time.Second),
	}
	if err := st.AcceptIMInbound(ctx, in2); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimIMInbound(ctx, now.Add(11*time.Second), now.Add(20*time.Second), "too-early"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected slid debounce to still wait at +11s, got %v", err)
	}
	in3 := domain.IMInbound{
		ID: ids[2], DedupeKey: session + ":3", SessionKey: session,
		Payload: []byte(`{"PlatformMsgID":"m3","SenderID":"u1"}`), NextAt: now,
	}
	if err := st.AcceptIMInbound(ctx, in3); err != nil {
		t.Fatal(err)
	}
	claimed1, err := st.ClaimIMInbound(ctx, now, now.Add(time.Minute), "tok1")
	if err != nil || claimed1.ID != in1.ID {
		t.Fatalf("expected immediate wake of first attachment, got %+v err=%v", claimed1, err)
	}
	hasLater, err := st.HasLaterPendingIMInbound(ctx, session, claimed1.ID, "u1")
	if err != nil || !hasLater {
		t.Fatalf("expected HasLaterPendingIMInbound=true, got %v err=%v", hasLater, err)
	}
	claimed1.State, claimed1.Result = "done", domain.IMContextOnly
	if err := st.FinishIMInbound(ctx, claimed1); err != nil {
		t.Fatal(err)
	}
	claimed2, err := st.ClaimIMInbound(ctx, now, now.Add(time.Minute), "tok2")
	if err != nil || claimed2.ID != in2.ID {
		t.Fatalf("expected second attachment, got %+v err=%v", claimed2, err)
	}
	claimed2.State, claimed2.Result = "done", domain.IMContextOnly
	if err := st.FinishIMInbound(ctx, claimed2); err != nil {
		t.Fatal(err)
	}
	claimed3, err := st.ClaimIMInbound(ctx, now, now.Add(time.Minute), "tok3")
	if err != nil || claimed3.ID != in3.ID {
		t.Fatalf("expected text message, got %+v err=%v", claimed3, err)
	}
	hasLater, err = st.HasLaterPendingIMInbound(ctx, session, claimed3.ID, "u1")
	if err != nil || hasLater {
		t.Fatalf("expected HasLaterPendingIMInbound=false on latest msg, got %v err=%v", hasLater, err)
	}
	claimed3.State, claimed3.Result = "done", ""
	if err := st.FinishIMInbound(ctx, claimed3); err != nil {
		t.Fatal(err)
	}

	// Mark m1, m2 pending clarification, list, then clear m1 and clear remaining.
	if err := st.MarkIMPendingClarification(ctx, session, []string{"m1", "m2"}); err != nil {
		t.Fatal(err)
	}
	pending, err := st.ListIMPendingClarification(ctx, session, now.Add(-time.Minute))
	if err != nil || len(pending) != 2 {
		t.Fatalf("expected 2 pending materials, got %d err=%v", len(pending), err)
	}
	if err := st.ClearIMPendingClarification(ctx, session, []string{"m1"}); err != nil {
		t.Fatal(err)
	}
	pending, err = st.ListIMPendingClarification(ctx, session, now.Add(-time.Minute))
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected 1 pending material left, got %d err=%v", len(pending), err)
	}
	if err := st.ClearIMPendingClarification(ctx, session, nil); err != nil {
		t.Fatal(err)
	}
	pending, err = st.ListIMPendingClarification(ctx, session, now.Add(-time.Minute))
	if err != nil || len(pending) != 0 {
		t.Fatalf("expected 0 pending materials after clear all, got %d err=%v", len(pending), err)
	}
}
