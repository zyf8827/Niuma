package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"niuma/internal/config"
)

func TestGateway_MultimodalEndpoints(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/embeddings":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["dimensions"] != float64(768) {
				t.Errorf("expected MRL dimensions=768, got %v", req["dimensions"])
			}
			_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[0.1,0.2,0.3]}]}`))
		case "/v1/rerank":
			_, _ = w.Write([]byte(`{"results":[{"index":1,"relevance_score":0.92},{"index":0,"relevance_score":0.45}]}`))
		case "/v1/audio/transcriptions":
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				t.Errorf("expected multipart form upload for ASR")
			}
			_, _ = w.Write([]byte(`{"text":"点击提交按钮报错500","segments":[{"start":0,"end":3.2,"text":"点击提交按钮报错500"}]}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"错误码: ERR_5021"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	cfg := config.LLMConfig{
		RoleDefaultProfiles: map[string]string{config.EmbeddingRole: "embed"},
		Providers: map[string]config.ProviderConfig{
			"vllm": {BaseURL: ts.URL + "/v1", APIKey: "EMPTY"},
		},
		ModelProfiles: map[string]config.ModelProfile{
			"embed":  {Provider: "vllm", Model: "google/embeddinggemma-2", Dims: 768},
			"rerank": {Provider: "vllm", Model: "Qwen/Qwen3-VL-Reranker"},
			"asr":    {Provider: "vllm", Model: "Qwen/Qwen3-ASR-1.7B"},
			"ocr":    {Provider: "vllm", Model: "deepseek-ai/DeepSeek-OCR"},
		},
	}
	gw := NewGateway(cfg, nil)
	ctx := context.Background()

	vecs, err := gw.EmbedMultimodal(ctx, []EmbedInput{{Text: "报错截图", ImageBase64: "AAAA", ImageMIME: "image/png"}})
	if err != nil || len(vecs) != 1 || len(vecs[0]) != 3 {
		t.Fatalf("EmbedMultimodal failed: vecs=%v err=%v", vecs, err)
	}
	rr, err := gw.Rerank(ctx, "rerank", "订单导出", []string{"docA", "docB"})
	if err != nil || len(rr) != 2 || rr[0].Index != 1 {
		t.Fatalf("Rerank failed: rr=%+v err=%v", rr, err)
	}
	tr, err := gw.TranscribeAudio(ctx, "asr", "clip.wav", []byte("RIFF...."), "zh")
	if err != nil || !strings.Contains(tr.Text, "500") {
		t.Fatalf("TranscribeAudio failed: tr=%+v err=%v", tr, err)
	}
	ocrText, err := gw.OCRImage(ctx, "ocr", "AAAA", "image/png", "")
	if err != nil || !strings.Contains(ocrText, "ERR_5021") {
		t.Fatalf("OCRImage failed: out=%q err=%v", ocrText, err)
	}
	profileText, err := gw.OCRImageProfile(ctx, config.ModelProfile{
		Provider:        "vllm",
		Model:           "qwen-vl-chat",
		InputModalities: []config.InputModality{config.InputImage},
	}, "AAAA", "image/png", "描述界面")
	if err != nil || !strings.Contains(profileText, "ERR_5021") {
		t.Fatalf("OCRImageProfile failed: out=%q err=%v", profileText, err)
	}
}
