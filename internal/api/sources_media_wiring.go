package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"niuma/internal/domain"
	"niuma/internal/harness/sandbox"
	"niuma/internal/harness/tool"
	"niuma/internal/knowledge/sources"
)

func buildExternalSourceInstance(cfg domain.ExternalSourceConfig) (sources.KnowledgeSource, error) {
	switch cfg.Kind {
	case "mcp":
		if strings.TrimSpace(cfg.Endpoint) == "" {
			return nil, fmt.Errorf("MCP 外部源 %q 缺少 endpoint", cfg.Name)
		}
		return sources.NewMCPSource(sources.MCPSourceConfig{
			ID:          cfg.ID,
			Name:        cfg.Name,
			Description: cfg.Description,
			Endpoint:    strings.TrimSpace(cfg.Endpoint),
			Headers:     cfg.Headers,
			AllowTools:  cfg.AllowTools,
		}), nil
	case "sql":
		if strings.TrimSpace(cfg.DSN) == "" {
			return nil, fmt.Errorf("SQL 外部源 %q 缺少 DSN", cfg.Name)
		}
		return sources.NewSQLSource(sources.SQLSourceConfig{
			ID:          cfg.ID,
			Name:        cfg.Name,
			Description: cfg.Description,
			DSN:         cfg.DSN,
			AllowTables: cfg.AllowTables,
			MaxRows:     cfg.MaxRows,
			TimeoutSec:  cfg.TimeoutSec,
		}), nil
	case "dingtalk_doc":
		return sources.NewDingTalkDocSource(sources.DingTalkDocConfig{
			ID:          cfg.ID,
			Name:        cfg.Name,
			Description: cfg.Description,
			ConfigDir:   cfg.ConfigDir,
			SpaceID:     cfg.SpaceID,
		}), nil
	default:
		return nil, fmt.Errorf("不支持的外部源类型: %s", cfg.Kind)
	}
}

func (s *Server) buildExternalSourceTools(prj *domain.Project) []tool.Tool {
	if prj == nil || len(prj.AgentConfig.ExternalSources) == 0 {
		return nil
	}
	var out []tool.Tool
	for _, cfg := range prj.AgentConfig.ExternalSources {
		if !cfg.Enabled || strings.TrimSpace(cfg.Name) == "" {
			continue
		}
		src, err := buildExternalSourceInstance(cfg)
		if err != nil {
			s.logger.Warn("skip invalid external source", "project_id", prj.ID, "source", cfg.Name, "error", err)
			continue
		}
		out = append(out, src.Tools()...)
	}
	return out
}

func (s *Server) handleTestExternalSource(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "id")
	prj, err := s.store.GetProject(r.Context(), projectID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "not found") {
			writeErr(w, http.StatusNotFound, "项目不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取项目")
		return
	}
	var cfg domain.ExternalSourceConfig
	if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
		writeErr(w, http.StatusBadRequest, "外部源配置格式有误")
		return
	}
	for _, existing := range prj.AgentConfig.ExternalSources {
		if (cfg.ID != "" && existing.ID == cfg.ID) || (cfg.ID == "" && cfg.Name != "" && existing.Name == cfg.Name) {
			if strings.TrimSpace(cfg.DSN) == "" {
				cfg.DSN = existing.DSN
			}
			if len(cfg.Headers) == 0 {
				cfg.Headers = existing.Headers
			}
			break
		}
	}
	src, err := buildExternalSourceInstance(cfg)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	testCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	start := time.Now()
	if err := src.Test(testCtx); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         false,
			"latency_ms": time.Since(start).Milliseconds(),
			"error":      err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"latency_ms": time.Since(start).Milliseconds(),
	})
}

// resolveAttachmentRel returns the attachment's path relative to attachDir. A bare ID that is not
// at the root is looked up under tech_assist/.
func resolveAttachmentRel(attachDir, fileID string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(strings.TrimSpace(fileID)))
	if attachDir == "" || !filepath.IsLocal(clean) || clean == "." {
		return "", fmt.Errorf("invalid attachment file_id: %s", fileID)
	}
	root, err := os.OpenRoot(attachDir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if info, err := root.Lstat(clean); err == nil && info.Mode().IsRegular() {
		return clean, nil
	}
	if !strings.Contains(clean, string(filepath.Separator)) {
		sub := filepath.Join("tech_assist", clean)
		if info, err := root.Lstat(sub); err == nil && info.Mode().IsRegular() {
			return sub, nil
		}
	}
	return "", fmt.Errorf("attachment not found: %s", fileID)
}

func resolveAttachmentHostPath(attachDir, fileID string) (string, error) {
	rel, err := resolveAttachmentRel(attachDir, fileID)
	if err != nil {
		return "", err
	}
	return filepath.Join(attachDir, rel), nil
}

// resolveAttachmentContainerPath is resolveAttachmentHostPath for the sandbox, where the ticket's
// attachment directory is mounted read-only (sandbox.BuildRunArgs).
func resolveAttachmentContainerPath(attachDir, fileID string) (string, error) {
	rel, err := resolveAttachmentRel(attachDir, fileID)
	if err != nil {
		return "", err
	}
	return sandbox.ContainerReadOnlyRoot + "/attachments/" + filepath.ToSlash(rel), nil
}
