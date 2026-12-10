package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"niuma/internal/config"
)

var ErrCapabilityDisabled = errors.New("model capability is not configured")

// EmbedInput supports both pure-text and multimodal inputs (Qwen3-VL-Embedding, EmbeddingGemma-2, etc.).
type EmbedInput struct {
	Text        string `json:"text,omitempty"`
	ImageBase64 string `json:"image_base64,omitempty"`
	ImageMIME   string `json:"image_mime,omitempty"`
}

type RerankResult struct {
	Index int     `json:"index"`
	Score float64 `json:"score"`
}

type TranscriptSegment struct {
	StartSec float64 `json:"start"`
	EndSec   float64 `json:"end"`
	Text     string  `json:"text"`
}

type Transcript struct {
	Text     string              `json:"text"`
	Segments []TranscriptSegment `json:"segments,omitempty"`
}

// EmbedMultimodal uses the system embedding profile for every project.
func (g *OpenAICompatGateway) EmbedMultimodal(ctx context.Context, inputs []EmbedInput) ([][]float32, error) {
	profileName := strings.TrimSpace(g.cfg.RoleDefaultProfiles[config.EmbeddingRole])
	if profileName == "" {
		return nil, fmt.Errorf("embedding: %w", ErrCapabilityDisabled)
	}
	prof, prov, err := g.resolveProfile(profileName)
	if err != nil {
		return nil, err
	}
	dims := prof.Dims

	rawInputs := make([]any, 0, len(inputs))
	for _, in := range inputs {
		if in.ImageBase64 != "" {
			mime := in.ImageMIME
			if mime == "" {
				mime = "image/png"
			}
			parts := []map[string]any{
				{"type": "image_url", "image_url": map[string]string{"url": "data:" + mime + ";base64," + in.ImageBase64}},
			}
			if in.Text != "" {
				parts = append(parts, map[string]any{"type": "text", "text": in.Text})
			}
			rawInputs = append(rawInputs, parts)
		} else {
			rawInputs = append(rawInputs, in.Text)
		}
	}

	payload := make(map[string]any, len(prof.Params)+3)
	for k, v := range prof.Params {
		payload[k] = v
	}
	payload["model"] = prof.Model
	payload["input"] = rawInputs
	if dims > 0 {
		payload["dimensions"] = dims
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(prov.BaseURL, "/")+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if prov.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+prov.APIKey)
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("embeddings %s returned %d: %s", prof.Provider, resp.StatusCode, string(respBytes))
	}

	var parsed struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, fmt.Errorf("decode embeddings: %w", err)
	}
	out := make([][]float32, len(parsed.Data))
	for i, d := range parsed.Data {
		idx := d.Index
		if idx < 0 || idx >= len(out) {
			idx = i
		}
		out[idx] = d.Embedding
	}
	return out, nil
}

// Rerank calls standard /rerank endpoint (vLLM Qwen3-VL-Reranker / BGE-Reranker / DashScope).
func (g *OpenAICompatGateway) Rerank(ctx context.Context, profileName, query string, docs []string) ([]RerankResult, error) {
	prof, prov, err := g.resolveProfile(profileName)
	if err != nil {
		return nil, err
	}
	payload := make(map[string]any, len(prof.Params)+3)
	for k, v := range prof.Params {
		payload[k] = v
	}
	payload["model"] = prof.Model
	payload["query"] = query
	payload["documents"] = docs
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(prov.BaseURL, "/")+"/rerank", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if prov.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+prov.APIKey)
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("rerank %s returned %d: %s", prof.Provider, resp.StatusCode, string(respBytes))
	}
	var parsed struct {
		Results []struct {
			Index          int     `json:"index"`
			RelevanceScore float64 `json:"relevance_score"`
			Score          float64 `json:"score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, fmt.Errorf("decode rerank: %w", err)
	}
	out := make([]RerankResult, 0, len(parsed.Results))
	for _, r := range parsed.Results {
		sc := r.RelevanceScore
		if sc == 0 && r.Score != 0 {
			sc = r.Score
		}
		out = append(out, RerankResult{Index: r.Index, Score: sc})
	}
	return out, nil
}

// TranscribeAudio calls OpenAI/vLLM standard POST /audio/transcriptions (Qwen3-ASR, SenseVoice, Whisper).
func (g *OpenAICompatGateway) TranscribeAudio(ctx context.Context, profileName, filename string, audioBytes []byte, language string) (*Transcript, error) {
	prof, prov, err := g.resolveProfile(profileName)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(audioBytes); err != nil {
		return nil, err
	}
	_ = mw.WriteField("model", prof.Model)
	_ = mw.WriteField("response_format", "verbose_json")
	if language != "" {
		_ = mw.WriteField("language", language)
	}
	_ = mw.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(prov.BaseURL, "/")+"/audio/transcriptions", &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if prov.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+prov.APIKey)
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("asr %s returned %d: %s", prof.Provider, resp.StatusCode, string(respBytes))
	}
	var tr Transcript
	if err := json.Unmarshal(respBytes, &tr); err != nil {
		return &Transcript{Text: strings.TrimSpace(string(respBytes))}, nil
	}
	return &tr, nil
}

// OCRImage calls OpenAI/vLLM standard /chat/completions vision endpoint for specialized OCR VLMs
// (DeepSeek-OCR, PaddleOCR-VL, dots.ocr, Qwen-VL-OCR).
func (g *OpenAICompatGateway) OCRImage(ctx context.Context, profileName, imageBase64, imageMIME, prompt string) (string, error) {
	prof, ok := g.cfg.ModelProfiles[profileName]
	if !ok {
		return "", fmt.Errorf("model profile %q not found", profileName)
	}
	return g.OCRImageProfile(ctx, prof, imageBase64, imageMIME, prompt)
}

// OCRImageProfile runs a standalone single-turn image understanding or OCR request against the given profile.
func (g *OpenAICompatGateway) OCRImageProfile(ctx context.Context, prof config.ModelProfile, imageBase64, imageMIME, prompt string) (string, error) {
	prov, ok := g.cfg.Providers[prof.Provider]
	if !ok {
		return "", fmt.Errorf("provider %q not found", prof.Provider)
	}
	if prov.APIKey == "" && prov.APIKeyEnv != "" {
		return "", fmt.Errorf("provider %q is missing credentials", prof.Provider)
	}
	if imageMIME == "" {
		imageMIME = "image/png"
	}
	if strings.TrimSpace(prompt) == "" {
		prompt = "请准确识别图片中的全部文字、报错码、单据号、界面菜单位置和表格结构，按 Markdown 格式输出，禁止猜测或补全看不清的内容。"
	}
	payload := make(map[string]any, len(prof.Params)+2)
	for k, v := range prof.Params {
		payload[k] = v
	}
	payload["model"] = prof.Model
	payload["messages"] = []map[string]any{
		{
			"role": "user",
			"content": []map[string]any{
				{"type": "image_url", "image_url": map[string]string{"url": "data:" + imageMIME + ";base64," + imageBase64}},
				{"type": "text", "text": prompt},
			},
		},
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(prov.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if prov.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+prov.APIKey)
	}
	resp, err := g.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("ocr %s returned %d: %s", prof.Provider, resp.StatusCode, string(respBytes))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", fmt.Errorf("decode ocr response failed")
	}
	return parsed.Choices[0].Message.Content, nil
}

func (g *OpenAICompatGateway) resolveProfile(profileName string) (prof struct {
	Provider string
	Model    string
	Dims     int
	Params   map[string]any
}, prov struct {
	BaseURL string
	APIKey  string
}, err error) {
	p, ok := g.cfg.ModelProfiles[profileName]
	if !ok {
		return prof, prov, fmt.Errorf("model profile %q not found", profileName)
	}
	pr, ok := g.cfg.Providers[p.Provider]
	if !ok {
		return prof, prov, fmt.Errorf("provider %q not found", p.Provider)
	}
	prof.Provider = p.Provider
	prof.Model = p.Model
	prof.Dims = p.Dims
	prof.Params = p.Params
	prov.BaseURL = pr.BaseURL
	prov.APIKey = pr.APIKey
	return prof, prov, nil
}
