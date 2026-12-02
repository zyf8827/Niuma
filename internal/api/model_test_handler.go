package api

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"niuma/internal/config"
	"niuma/internal/harness/llm"
)

func (s *Server) handleTestModel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProviderKey string               `json:"provider_key"`
		Provider    *providerUpdateInput `json:"provider,omitempty"`
		Profile     config.ModelProfile  `json:"profile"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "测试请求格式有误")
		return
	}
	prof := body.Profile
	prof.Model = strings.TrimSpace(prof.Model)
	prof.Provider = strings.TrimSpace(prof.Provider)
	if prof.Provider == "" {
		prof.Provider = strings.TrimSpace(body.ProviderKey)
	}
	if prof.Model == "" {
		writeErr(w, http.StatusBadRequest, "请填写模型 ID")
		return
	}
	if !config.ValidModelKind(prof.Kind) {
		writeErr(w, http.StatusBadRequest, "模型类型无效")
		return
	}

	s.cfgMu.RLock()
	storedProv, hasStored := s.cfg.LLM.Providers[prof.Provider]
	s.cfgMu.RUnlock()

	var resolvedProv config.ProviderConfig
	if body.Provider != nil {
		resolvedProv = config.ProviderConfig{
			Name:      strings.TrimSpace(body.Provider.Name),
			BaseURL:   strings.TrimSpace(body.Provider.BaseURL),
			APIKeyEnv: strings.TrimSpace(body.Provider.APIKeyEnv),
			APIKey:    strings.TrimSpace(body.Provider.APIKey),
		}
		if resolvedProv.APIKey == "" && hasStored {
			resolvedProv.APIKey = storedProv.APIKey
		}
		if resolvedProv.APIKey == "" && resolvedProv.APIKeyEnv != "" {
			resolvedProv.APIKey = os.Getenv(resolvedProv.APIKeyEnv)
		}
	} else if hasStored {
		resolvedProv = storedProv
	}

	if strings.TrimSpace(resolvedProv.BaseURL) == "" {
		writeErr(w, http.StatusBadRequest, "供应商 Base URL 未配置")
		return
	}

	const probeName = "_probe"
	probeProf := prof
	probeProf.Provider = "_prov"
	if probeProf.EffectiveKind() == config.ModelKindLLM || probeProf.EffectiveKind() == config.ModelKindVision || probeProf.EffectiveKind() == config.ModelKindOCR {
		paramsCopy := make(map[string]any, len(prof.Params)+1)
		for k, v := range prof.Params {
			paramsCopy[k] = v
		}
		if _, hasMax := paramsCopy["max_tokens"]; !hasMax {
			if _, hasMaxComp := paramsCopy["max_completion_tokens"]; !hasMaxComp {
				paramsCopy["max_tokens"] = 16
			}
		}
		probeProf.Params = paramsCopy
	}

	tempCfg := config.LLMConfig{
		RoleDefaultProfiles: map[string]string{config.EmbeddingRole: probeName},
		Providers:           map[string]config.ProviderConfig{"_prov": resolvedProv},
		ModelProfiles:       map[string]config.ModelProfile{probeName: probeProf},
	}

	gw := llm.NewGateway(tempCfg, nil)
	gw.SetChatDiagnostics(s.llmDetailRecorder)
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	start := time.Now()
	var (
		probeErr error
		detail   string
		modelOut = prof.Model
	)

	switch prof.EffectiveKind() {
	case config.ModelKindEmbedding:
		vecs, err := gw.EmbedMultimodal(ctx, []llm.EmbedInput{{Text: "ping"}})
		probeErr = err
		if err == nil && len(vecs) > 0 {
			detail = fmt.Sprintf("返回向量维度 %d", len(vecs[0]))
		}
	case config.ModelKindRerank:
		res, err := gw.Rerank(ctx, probeName, "ping", []string{"ping"})
		probeErr = err
		if err == nil {
			detail = fmt.Sprintf("返回 %d 条重排结果", len(res))
		}
	case config.ModelKindASR:
		tr, err := gw.TranscribeAudio(ctx, probeName, "probe.wav", silentWAVBytes(), "zh")
		probeErr = err
		if err == nil {
			detail = "语音转写接口连通正常"
			if tr != nil && strings.TrimSpace(tr.Text) != "" {
				detail = "返回文本：" + strings.TrimSpace(tr.Text)
			}
		}
	default:
		res, err := gw.Chat(ctx, llm.ChatRequest{
			ProfileName: probeName,
			Messages:    []llm.Message{{Role: "user", Content: "Reply OK."}},
		})
		probeErr = err
		if err == nil && res != nil {
			if res.Model != "" {
				modelOut = res.Model
			}
			detail = fmt.Sprintf("连通正常（输入 %d / 输出 %d tokens）", res.TokensIn, res.TokensOut)
		}
	}

	latency := time.Since(start).Milliseconds()
	if probeErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         false,
			"latency_ms": latency,
			"model":      modelOut,
			"error":      probeErr.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"latency_ms": latency,
		"model":      modelOut,
		"message":    detail,
	})
}

// silentWAVBytes builds a minimal 0.1s 8kHz mono 16-bit PCM WAV for ASR connectivity probes.
func silentWAVBytes() []byte {
	const dataSize = 1600
	buf := make([]byte, 44+dataSize)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], 36+dataSize)
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], 1)
	binary.LittleEndian.PutUint32(buf[24:28], 8000)
	binary.LittleEndian.PutUint32(buf[28:32], 16000)
	binary.LittleEndian.PutUint16(buf[32:34], 2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], dataSize)
	return buf
}
