package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"mendora/internal/domain"
	"mendora/internal/store"
)

type projectRepoPayload struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	URL         string              `json:"url"`
	ProdBranch  string              `json:"prod_branch"`
	AuthType    domain.RepoAuthType `json:"auth_type"`
	Username    string              `json:"username"`
	Secret      string              `json:"secret"`
	ClearSecret bool                `json:"clear_secret"`
}

func validateRepoAuthType(t domain.RepoAuthType) (domain.RepoAuthType, bool) {
	switch t {
	case "", domain.RepoAuthNone:
		return domain.RepoAuthNone, true
	case domain.RepoAuthHTTPBasic, domain.RepoAuthToken:
		return t, true
	default:
		return "", false
	}
}

func (s *Server) handleListProjectRepos(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "id")
	if _, err := s.store.GetProject(r.Context(), projectID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "项目不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取项目")
		return
	}
	items, err := s.store.ListProjectRepos(r.Context(), projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取代码仓库列表")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateProjectRepo(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "id")
	prj, err := s.store.GetProject(r.Context(), projectID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "项目不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取项目")
		return
	}
	var body projectRepoPayload
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "代码仓库信息格式有误")
		return
	}
	name := strings.TrimSpace(body.Name)
	repoURL := strings.TrimSpace(body.URL)
	if !validSinglePathName(name) || repoURL == "" {
		writeErr(w, http.StatusBadRequest, "请填写有效的仓库名称和 Git 地址")
		return
	}
	authType, ok := validateRepoAuthType(body.AuthType)
	if !ok {
		writeErr(w, http.StatusBadRequest, "不支持的认证方式")
		return
	}
	branch := strings.TrimSpace(body.ProdBranch)
	if branch == "" {
		branch = "main"
	}
	secret := strings.TrimSpace(body.Secret)
	username := strings.TrimSpace(body.Username)
	if authType == domain.RepoAuthNone {
		username = ""
		secret = ""
	}
	now := time.Now().UTC()
	repo := &domain.ProjectRepo{
		ID:          domain.NewID("repo"),
		ProjectID:   projectID,
		Name:        name,
		Description: strings.TrimSpace(body.Description),
		URL:         repoURL,
		ProdBranch:  branch,
		AuthType:    authType,
		Username:    username,
		Secret:      secret,
		HasSecret:   secret != "",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := s.store.CreateProjectRepo(r.Context(), repo); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "该项目下已存在同名代码仓库")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法创建代码仓库")
		return
	}
	go s.syncConfiguredRepo(context.WithoutCancel(r.Context()), prj.Key, projectID, repo.ID)
	writeJSON(w, http.StatusCreated, repo)
}

func (s *Server) handleUpdateProjectRepo(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "id")
	repoID := chi.URLParam(r, "repo_id")
	existing, err := s.store.GetProjectRepo(r.Context(), projectID, repoID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "代码仓库不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取代码仓库")
		return
	}
	var body projectRepoPayload
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "代码仓库信息格式有误")
		return
	}
	name := strings.TrimSpace(body.Name)
	repoURL := strings.TrimSpace(body.URL)
	if !validSinglePathName(name) || repoURL == "" {
		writeErr(w, http.StatusBadRequest, "请填写有效的仓库名称和 Git 地址")
		return
	}
	authType, ok := validateRepoAuthType(body.AuthType)
	if !ok {
		writeErr(w, http.StatusBadRequest, "不支持的认证方式")
		return
	}
	branch := strings.TrimSpace(body.ProdBranch)
	if branch == "" {
		branch = "main"
	}
	username := strings.TrimSpace(body.Username)
	secret := existing.Secret
	if authType == domain.RepoAuthNone {
		username = ""
		secret = ""
	} else if body.ClearSecret {
		secret = ""
	} else if sVal := strings.TrimSpace(body.Secret); sVal != "" {
		secret = sVal
	}
	existing.Name = name
	existing.Description = strings.TrimSpace(body.Description)
	existing.URL = repoURL
	existing.ProdBranch = branch
	existing.AuthType = authType
	existing.Username = username
	existing.Secret = secret
	existing.HasSecret = secret != ""
	existing.UpdatedAt = time.Now().UTC()

	if err := s.store.UpdateProjectRepo(r.Context(), existing); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "该项目下已存在同名代码仓库")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法更新代码仓库")
		return
	}
	if prj, err := s.store.GetProject(r.Context(), projectID); err == nil {
		go s.syncConfiguredRepo(context.WithoutCancel(r.Context()), prj.Key, projectID, repoID)
	}
	writeJSON(w, http.StatusOK, existing)
}

func (s *Server) handleDeleteProjectRepo(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "id")
	repoID := chi.URLParam(r, "repo_id")
	if err := s.store.DeleteProjectRepo(r.Context(), projectID, repoID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "代码仓库不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法删除代码仓库")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}
