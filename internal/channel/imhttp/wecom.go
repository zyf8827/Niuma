package imhttp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"niuma/internal/channel"
	"niuma/internal/domain"
)

func ValidWeComAESKey(key string) bool {
	decoded, err := base64.RawStdEncoding.DecodeString(key)
	return err == nil && len(key) == 43 && len(decoded) == 32
}

func decryptCBC(data, key, iv []byte, paddingBlock int) ([]byte, error) {
	if len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return nil, ErrUnauthorized
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrUnauthorized
	}
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(data, data)
	padding := int(data[len(data)-1])
	if padding < 1 || padding > paddingBlock || padding > len(data) {
		return nil, ErrUnauthorized
	}
	for _, b := range data[len(data)-padding:] {
		if int(b) != padding {
			return nil, ErrUnauthorized
		}
	}
	return data[:len(data)-padding], nil
}

func decryptFeishu(encrypted, key string) ([]byte, error) {
	data, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil || len(data) <= aes.BlockSize {
		return nil, ErrUnauthorized
	}
	digest := sha256.Sum256([]byte(key))
	return decryptCBC(data[aes.BlockSize:], digest[:], data[:aes.BlockSize], aes.BlockSize)
}

func weComClear(a domain.IMAccount, q url.Values, encrypted string, now time.Time) ([]byte, error) {
	stamp, nonce := q.Get("timestamp"), q.Get("nonce")
	if !recentTimestamp(stamp, now) || nonce == "" || encrypted == "" || a.CallbackToken == "" || !ValidWeComAESKey(a.CallbackAESKey) {
		return nil, ErrUnauthorized
	}
	parts := []string{a.CallbackToken, stamp, nonce, encrypted}
	sort.Strings(parts)
	signature := sha1.Sum([]byte(strings.Join(parts, "")))
	if !equalCredential(q.Get("msg_signature"), hex.EncodeToString(signature[:])) {
		return nil, ErrUnauthorized
	}
	key, _ := base64.RawStdEncoding.DecodeString(a.CallbackAESKey)
	data, err := base64.StdEncoding.DecodeString(encrypted)
	if err != nil {
		return nil, ErrUnauthorized
	}
	clear, err := decryptCBC(data, key, key[:aes.BlockSize], 32)
	if err != nil || len(clear) < 20 {
		return nil, ErrUnauthorized
	}
	n := uint64(binary.BigEndian.Uint32(clear[16:20]))
	if n > uint64(len(clear)-20) {
		return nil, ErrUnauthorized
	}
	end := 20 + int(n)
	if !equalCredential(string(clear[end:]), a.AppKey) {
		return nil, ErrUnauthorized
	}
	return clear[20:end], nil
}

func WeComChallenge(a domain.IMAccount, q url.Values, now time.Time) ([]byte, error) {
	return weComClear(a, q, q.Get("echostr"), now)
}

func WeComEvent(a domain.IMAccount, q url.Values, raw []byte, now time.Time) (channel.InboundMessage, error) {
	var envelope struct {
		Encrypt string `xml:"Encrypt"`
	}
	if err := xml.Unmarshal(raw, &envelope); err != nil {
		return channel.InboundMessage{}, err
	}
	clear, err := weComClear(a, q, envelope.Encrypt, now)
	if err != nil {
		return channel.InboundMessage{}, err
	}
	var msg struct {
		CorpID  string `xml:"ToUserName"`
		AgentID string `xml:"AgentID"`
		From    string `xml:"FromUserName"`
		ID      string `xml:"MsgId"`
		Type    string `xml:"MsgType"`
		Text    string `xml:"Content"`
		SentAt  string `xml:"CreateTime"`
	}
	if err := xml.Unmarshal(clear, &msg); err != nil {
		return channel.InboundMessage{}, err
	}
	if msg.CorpID != a.AppKey || msg.AgentID != a.RobotCode {
		return channel.InboundMessage{}, ErrUnauthorized
	}
	if msg.Type != "text" {
		return channel.InboundMessage{}, nil
	}
	if msg.ID == "" || msg.From == "" {
		return channel.InboundMessage{}, errors.New("missing WeCom message identity")
	}
	if sec, err := strconv.ParseInt(msg.SentAt, 10, 64); err == nil && sec > 0 {
		now = time.Unix(sec, 0).UTC()
	}
	return channel.InboundMessage{Channel: domain.IMWeCom, ConvPlatformID: msg.From, ConvType: channel.ConvDirect,
		PlatformMsgID: msg.ID, SenderID: msg.From, SentAt: now, Kind: "text", Text: msg.Text, Source: channel.SourcePush}, nil
}
