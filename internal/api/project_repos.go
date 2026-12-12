package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"niuma/internal/domain"
	"niuma/internal/repo"
	"niuma/internal/store"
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
	if !s.addRepoToCurrentVersion(r.Context(), prj, repo) {
		go s.syncConfiguredRepo(context.WithoutCancel(r.Context()), prj.Key, projectID, repo.ID)
	}
	writeJSON(w, http.StatusCreated, repo)
}

// writeRepoBranchError answers a failed attempt to save a repository together with its default branch: a
// branch that may not change while the current version is reviewed, a name another repository has, or a
// repository that is gone. Anything else is message, for a store that could not save.
func writeRepoBranchError(w http.ResponseWriter, err error, message string) {
	switch {
	case errors.Is(err, errVersionReviewInFlight):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "该项目下已存在同名代码仓库")
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "代码仓库不存在")
	default:
		writeErr(w, http.StatusInternalServerError, message)
	}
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
	branchChanged := branch != existing.ProdBranch
	existing.Name = name
	existing.Description = strings.TrimSpace(body.Description)
	existing.URL = repoURL
	existing.ProdBranch = branch
	existing.AuthType = authType
	existing.Username = username
	existing.Secret = secret
	existing.HasSecret = secret != ""
	existing.UpdatedAt = time.Now().UTC()

	if !branchChanged {
		if err := s.store.UpdateProjectRepo(r.Context(), existing); err != nil {
			writeRepoBranchError(w, err, "无法更新代码仓库")
			return
		}
		if prj, err := s.store.GetProject(r.Context(), projectID); err == nil {
			go s.syncConfiguredRepo(context.WithoutCancel(r.Context()), prj.Key, projectID, repoID)
		}
		writeJSON(w, http.StatusOK, existing)
		return
	}
	// A branch that changed goes through the current version when the project has one.
	prj, err := s.store.GetProject(r.Context(), projectID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "项目不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取项目")
		return
	}
	if err := s.saveRepoDefaultBranch(r.Context(), prj, existing); err != nil {
		writeRepoBranchError(w, err, "代码仓库已保存，但默认分支未能同步到当前版本，请重新保存")
		return
	}
	writeJSON(w, http.StatusOK, existing)
}

// projectRepoBranchQuery is what a branch picker sends: the repository it lists branches for, and the address
// and credentials to ask the remote with.
type projectRepoBranchQuery struct {
	RepoID   string              `json:"repo_id"`
	URL      string              `json:"url"`
	AuthType domain.RepoAuthType `json:"auth_type"`
	Username string              `json:"username"`
	Secret   string              `json:"secret"`
}

var (
	errRepoBranchQueryURL  = errors.New("请先填写 Git 地址")
	errRepoBranchQueryAuth = errors.New("不支持的认证方式")
)

// mergeRepoBranchQuery resolves the address and credentials to list branches with. A picker sends what it holds
// for the repository it edits; whatever it leaves blank keeps the saved value, the secret included, so picking a
// branch never asks for the credentials again.
func mergeRepoBranchQuery(saved *domain.ProjectRepo, body projectRepoBranchQuery) (repo.Config, error) {
	var cfg repo.Config
	if saved != nil {
		cfg = toRepoConfig(saved)
	}
	if repoURL := strings.TrimSpace(body.URL); repoURL != "" {
		cfg.URL = repoURL
	}
	if body.AuthType != "" {
		authType, ok := validateRepoAuthType(body.AuthType)
		if !ok {
			return repo.Config{}, errRepoBranchQueryAuth
		}
		cfg.AuthType = string(authType)
	}
	if username := strings.TrimSpace(body.Username); username != "" {
		cfg.Username = username
	}
	if secret := strings.TrimSpace(body.Secret); secret != "" {
		cfg.Secret = secret
	}
	if cfg.URL == "" {
		return repo.Config{}, errRepoBranchQueryURL
	}
	return cfg, nil
}

// handleListProjectRepoBranches feeds the branch pickers. The remote is asked with what the request holds:
// the saved address and credentials of a repository, or the values of an add form that is not saved yet.
func (s *Server) handleListProjectRepoBranches(w http.ResponseWriter, r *http.Request) {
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
	var body projectRepoBranchQuery
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "代码仓库信息格式有误")
		return
	}
	var saved *domain.ProjectRepo
	if body.RepoID != "" {
		if saved, err = s.store.GetProjectRepo(r.Context(), projectID, body.RepoID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "代码仓库不存在")
				return
			}
			writeErr(w, http.StatusInternalServerError, "无法读取代码仓库")
			return
		}
	}
	cfg, err := mergeRepoBranchQuery(saved, body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	listCtx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	branches, err := s.repos.ListRemoteBranches(listCtx, prj.Key, cfg)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "获取远端分支失败："+clipRunes(err.Error(), 300))
		return
	}
	writeJSON(w, http.StatusOK, branches)
}

// handleUpdateProjectRepoBranch switches the default branch on its own. Switching is routine, and the form of
// the full update carries the credentials, which have nothing to do with a branch and are left untouched here.
// While the project has a current version, the branch is that version's ref for the repository, so the
// version follows the switch.
func (s *Server) handleUpdateProjectRepoBranch(w http.ResponseWriter, r *http.Request) {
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
	var body struct {
		ProdBranch string `json:"prod_branch"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "代码仓库信息格式有误")
		return
	}
	branch := strings.TrimSpace(body.ProdBranch)
	if branch == "" {
		writeErr(w, http.StatusBadRequest, "请选择默认分支")
		return
	}
	if branch != existing.ProdBranch {
		existing.ProdBranch = branch
		existing.UpdatedAt = time.Now().UTC()
		prj, err := s.store.GetProject(r.Context(), projectID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeErr(w, http.StatusNotFound, "项目不存在")
				return
			}
			writeErr(w, http.StatusInternalServerError, "无法读取项目")
			return
		}
		if err := s.saveRepoDefaultBranch(r.Context(), prj, existing); err != nil {
			writeRepoBranchError(w, err, "无法更新代码仓库")
			return
		}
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
