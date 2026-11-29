package imhttp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"niuma/internal/channel"
	"niuma/internal/domain"
)

func encryptedFixture(clear, key, iv []byte, blockSize int) []byte {
	pad := blockSize - len(clear)%blockSize
	for range pad {
		clear = append(clear, byte(pad))
	}
	block, _ := aes.NewCipher(key)
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(clear, clear)
	return clear
}

func TestWeComEvent_ValidatesApplicationAndSignature(t *testing.T) {
	now := time.Now().UTC()
	key := []byte(strings.Repeat("a", 32))
	a := domain.IMAccount{AppKey: "corp", RobotCode: "100001", CallbackToken: "token", CallbackAESKey: base64.RawStdEncoding.EncodeToString(key)}
	encrypt := func(text, recipient string) (string, url.Values) {
		clear := make([]byte, 20)
		binary.BigEndian.PutUint32(clear[16:], uint32(len(text)))
		clear = append(clear, []byte(text+recipient)...)
		encoded := base64.StdEncoding.EncodeToString(encryptedFixture(clear, key, key[:16], 32))
		stamp := strconv.FormatInt(now.Unix(), 10)
		parts := []string{a.CallbackToken, stamp, "nonce", encoded}
		slices.Sort(parts)
		digest := sha1.Sum([]byte(strings.Join(parts, "")))
		return encoded, url.Values{"msg_signature": {hex.EncodeToString(digest[:])}, "timestamp": {stamp}, "nonce": {"nonce"}}
	}
	text := `<xml><ToUserName>corp</ToUserName><AgentID>100001</AgentID><FromUserName>alice</FromUserName><MsgId>42</MsgId><MsgType>text</MsgType><Content>问题</Content></xml>`
	encoded, q := encrypt(text, "corp")
	msg, err := WeComEvent(a, q, []byte("<xml><Encrypt>"+encoded+"</Encrypt></xml>"), now)
	if err != nil || msg.SenderID != "alice" || msg.ConvType != channel.ConvDirect || msg.PlatformMsgID != "42" || msg.Text != "问题" {
		t.Fatalf("message=%+v err=%v", msg, err)
	}
	b := a
	b.RobotCode = "100002"
	if _, err := WeComEvent(b, q, []byte("<xml><Encrypt>"+encoded+"</Encrypt></xml>"), now); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("different application was accepted: %v", err)
	}
	encoded, q = encrypt("echo", "corp")
	q.Set("echostr", encoded)
	if echo, err := WeComChallenge(a, q, now); err != nil || string(echo) != "echo" {
		t.Fatalf("challenge=%q err=%v", echo, err)
	}
	q.Set("msg_signature", "wrong")
	if _, err := WeComChallenge(a, q, now); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("bad signature accepted: %v", err)
	}
}

func TestFeishuEvent_EncryptedChallengeAndSignedMessage(t *testing.T) {
	now := time.Now().UTC()
	a := domain.IMAccount{AppKey: "app", RobotCode: "bot-open-id", CallbackToken: "token", CallbackAESKey: "encrypt-key"}
	wrap := func(clear string) []byte {
		key := sha256.Sum256([]byte(a.CallbackAESKey))
		iv := []byte(strings.Repeat("a", 16))
		ciphertext := append(iv, encryptedFixture([]byte(clear), key[:], iv, 16)...)
		b, _ := json.Marshal(map[string]string{"encrypt": base64.StdEncoding.EncodeToString(ciphertext)})
		return b
	}

	if _, challenge, err := FeishuEvent(a, http.Header{}, wrap(`{"type":"url_verification","token":"token","challenge":"ok"}`), now); err != nil || challenge != "ok" {
		t.Fatalf("challenge=%q err=%v", challenge, err)
	}
	raw := wrap(`{"header":{"event_type":"im.message.receive_v1","app_id":"app"},"event":{"sender":{"sender_type":"user","sender_id":{"open_id":"user"}},"message":{"message_id":"m","chat_id":"chat","chat_type":"group","message_type":"text","content":"{\"text\":\"@_user_1 报错\"}","mentions":[{"key":"@_user_1","id":{"open_id":"bot-open-id"}}]}}}`)
	if _, _, err := FeishuEvent(a, http.Header{}, raw, now); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unsigned request accepted: %v", err)
	}
	stamp := strconv.FormatInt(now.Unix(), 10)
	sign := sha256.Sum256(append([]byte(stamp+"nonce"+a.CallbackAESKey), raw...))
	h := http.Header{}
	h.Set("X-Lark-Request-Timestamp", stamp)
	h.Set("X-Lark-Request-Nonce", "nonce")
	h.Set("X-Lark-Signature", fmt.Sprintf("%x", sign))
	msg, _, err := FeishuEvent(a, h, raw, now)
	if err != nil || !msg.MentionsBot || msg.Text != "报错" || msg.ConvType != channel.ConvGroup {
		t.Fatalf("message=%+v err=%v", msg, err)
	}
}
