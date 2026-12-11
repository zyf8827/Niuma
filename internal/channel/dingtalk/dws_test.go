package dingtalk

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseDeviceFlowOutput(t *testing.T) {
	raw := "\x1b[36m请打开 https://login.dingtalk.com/oauth2/device?code=1 授权，验证码: ABCD-1234\x1b[0m\n"
	u, code := ParseDeviceFlowOutput(raw)
	if u != "https://login.dingtalk.com/oauth2/device?code=1" || code != "ABCD-1234" {
		t.Fatalf("unexpected parse result: url=%q code=%q", u, code)
	}
}

func TestDwsDeviceLoginManager_AndClientStatusLogout(t *testing.T) {
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "dws-cfg")
	script := filepath.Join(tmp, "dws")
	keychainDir := filepath.Join(tmp, "cli-keychain")
	t.Setenv("DWS_KEYCHAIN_DIR", keychainDir)
	t.Setenv("TEST_DWS_KEYCHAIN_DIR", keychainDir)
	if err := os.Mkdir(keychainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `#!/bin/sh
set -e
[ "$DWS_KEYCHAIN_DIR" = "$TEST_DWS_KEYCHAIN_DIR" ]
[ -d "$DWS_KEYCHAIN_DIR" ]
if [ "$1" = "auth" ] && [ "$2" = "status" ]; then
  if [ -f "$DWS_KEYCHAIN_DIR/.authed" ]; then
    echo '{"authenticated":true,"corp_name":"测试公司","user_name":"助理号","version_check":{"current":"v1.0.69"}}'
  else
    echo '{"authenticated":false,"message":"Token 刷新失败：旧版登录态","hint":"internal profile details"}'
  fi
  exit 0
fi
if [ "$1" = "auth" ] && [ "$2" = "login" ]; then
  echo "请访问: https://login.dingtalk.com/device"
  echo "设备码: WXYZ-9876"
  sleep 0.1
  touch "$DWS_KEYCHAIN_DIR/.authed"
  echo "登录成功"
  exit 0
fi
if [ "$1" = "auth" ] && [ "$2" = "logout" ]; then
  rm -f "$DWS_KEYCHAIN_DIR/.authed"
  echo '{"success":true}'
  exit 0
fi
exit 1
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	client := NewDwsClient(cfgDir)
	client.Binary = script
	stBefore, err := client.Status(context.Background())
	if err != nil || !stBefore.Installed || stBefore.Authenticated || stBefore.Message != "dws 授权已失效，请使用设备码登录" {
		t.Fatalf("expected installed unauthenticated status, got %+v err=%v", stBefore, err)
	}

	mgr := NewDwsDeviceLoginManager()
	done := make(chan struct{})
	if _, err := mgr.Start(script, cfgDir, false, true, func() { close(done) }); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	sess := mgr.WaitForCode(2 * time.Second)
	if sess == nil || sess.VerificationURL != "https://login.dingtalk.com/device" || sess.UserCode != "WXYZ-9876" {
		t.Fatalf("expected parsed URL & code, got %+v", sess)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for device login completion")
	}
	if !strings.Contains(mgr.Snapshot().Status, "completed") {
		t.Fatalf("expected completed status, got %+v", mgr.Snapshot())
	}

	stAfter, err := client.Status(context.Background())
	if err != nil || !stAfter.Authenticated || stAfter.CorpName != "测试公司" || stAfter.UserName != "助理号" {
		t.Fatalf("expected authenticated status after login, got %+v err=%v", stAfter, err)
	}

	if err := client.Logout(context.Background(), ""); err != nil {
		t.Fatalf("Logout failed: %v", err)
	}
	stLoggedOut, err := client.Status(context.Background())
	if err != nil || stLoggedOut.Authenticated {
		t.Fatalf("expected unauthenticated after logout, got %+v err=%v", stLoggedOut, err)
	}
}

func TestDwsClient_ListGroupsSendAndRealFormatListMessages(t *testing.T) {
	tmp := t.TempDir()
	argsLog := filepath.Join(tmp, "args.log")
	fakeDws := filepath.Join(tmp, "dws")
	script := `#!/bin/sh
echo "$@" >> ` + argsLog + `
case "$1 $2 $3" in
  "chat +my-groups --format")
    echo '{"groups":[{"openConversationId":"cid_real_1","name":"产品售后群","owner":"alice","memberCount":18,"type":"group"}]}'
    ;;
  "chat message list")
    echo '{"messages":[{"messageId":"msg_real_1","text":"@小助 下单失败","senderStaffId":"staff_u1","senderNick":"李四","createTime":"2026-04-12T10:15:30Z","isInAtList":true,"quotedMessage":{"messageId":"msg_real_0"}}]}'
    ;;
  "chat message send")
    echo '{"openMessageId":"msg_out_99"}'
    ;;
  *)
    echo "unexpected args: $@" >&2
    exit 1
    ;;
esac
`
	if err := os.WriteFile(fakeDws, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	c := NewDwsClient(tmp)
	c.Binary = fakeDws

	groups, err := c.ListGroups(context.Background())
	if err != nil {
		t.Fatalf("ListGroups failed: %v", err)
	}
	if len(groups) != 1 || groups[0].ConversationID != "cid_real_1" || groups[0].Name != "产品售后群" || groups[0].MemberCount != 18 {
		t.Fatalf("unexpected groups: %+v", groups)
	}

	msgs, err := c.ListGroupMessages(context.Background(), "cid_real_1", 25)
	if err != nil {
		t.Fatalf("ListGroupMessages failed: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message, got %d", len(msgs))
	}
	m := msgs[0]
	if m.PlatformMsgID != "msg_real_1" || m.SenderID != "staff_u1" || m.SenderName != "李四" ||
		m.Text != "@小助 下单失败" || !m.MentionsBot || m.ReplyToMsgID != "msg_real_0" {
		t.Fatalf("unexpected parsed message: %+v", m)
	}

	sentID, err := c.SendGroupMessage(context.Background(), "cid_real_1", "处理进度", "正在排查")
	if err != nil {
		t.Fatalf("SendGroupMessage failed: %v", err)
	}
	if sentID != "msg_out_99" {
		t.Fatalf("expected msg_out_99, got %q", sentID)
	}

	logged, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	logStr := string(logged)
	if !strings.Contains(logStr, "chat message list --conversation-id cid_real_1 --limit 25 --format json") {
		t.Fatalf("expected --conversation-id invocation, got:\n%s", logStr)
	}
	if !strings.Contains(logStr, "chat message send --conversation-id cid_real_1 --content 正在排查 --format json --title 处理进度") {
		t.Fatalf("expected chat message send args, got:\n%s", logStr)
	}
}

func TestDwsClient_ListGroupMessagesParsesRobotSendTypeAndStringSender(t *testing.T) {
	tmp := t.TempDir()
	fakeDws := filepath.Join(tmp, "dws")
	script := `#!/bin/sh
echo '{"messages":[{"messageId":"msg_bot_1","text":"您好，我是答疑助手","sendType":"robot","sender":"听鉴答疑助手","senderId":"DTwEh123","createTime":"2026-11-27 17:13:16"}]}'
`
	if err := os.WriteFile(fakeDws, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := NewDwsClient(tmp)
	c.Binary = fakeDws
	msgs, err := c.ListGroupMessages(context.Background(), "cid_real_1", 10)
	if err != nil {
		t.Fatalf("ListGroupMessages failed: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message, got %d", len(msgs))
	}
	if !msgs[0].IsBot || msgs[0].SenderName != "听鉴答疑助手" || msgs[0].SenderID != "DTwEh123" {
		t.Fatalf("unexpected parsed robot message: %+v", msgs[0])
	}
}

func TestDwsDeviceLoginShowsCredentialWriteFailure(t *testing.T) {
	temp := t.TempDir()
	script := filepath.Join(temp, "dws")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
echo "save to keychain: open /private/keychain/token: read-only file system" >&2
exit 2
`), 0o755); err != nil {
		t.Fatal(err)
	}
	manager := NewDwsDeviceLoginManager()
	if _, err := manager.Start(script, filepath.Join(temp, "config"), false, false, nil); err != nil {
		t.Fatal(err)
	}
	session := manager.WaitForCode(time.Second)
	if session.Status != "failed" || session.Error != "dws 凭证目录所在文件系统为只读，请在有写入权限的环境中启动后端" {
		t.Fatalf("expected credential write error, got %+v", session)
	}
}

func TestDwsClient_DisablesAuditLogUnlessConfigured(t *testing.T) {
	tmp := t.TempDir()
	script := filepath.Join(tmp, "dws")
	if err := os.WriteFile(script, []byte(`#!/bin/sh
printf '%s' "$DWS_AUDIT"
`), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DWS_AUDIT", "")
	client := NewDwsClient(tmp)
	client.Binary = script
	out, err := client.run(context.Background(), "version")
	if err != nil || strings.TrimSpace(string(out)) != "off" {
		t.Fatalf("expected the audit log off by default, got %q err=%v", out, err)
	}

	t.Setenv("DWS_AUDIT", "1")
	out, err = client.run(context.Background(), "version")
	if err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("expected the operator's audit setting to be kept, got %q err=%v", out, err)
	}
}
