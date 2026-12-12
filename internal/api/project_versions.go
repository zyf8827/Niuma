package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"niuma/internal/agents/curator"
	"niuma/internal/auth"
	"niuma/internal/domain"
	"niuma/internal/harness/llm"
	"niuma/internal/store"
)

// versionPromptCommits is how many commits of one repository go into a review's opening prompt.
const versionPromptCommits = 150

// versionReviewTimeout bounds one review; the runner has its own, shorter step, token and time budget.
const versionReviewTimeout = 25 * time.Minute

var (
	errVersionRepoNotFound = errors.New("代码仓库不存在")
	errVersionRepoMissing  = errors.New("每个代码仓库都必须指定版本引用，还缺")
	errVersionRefBlank     = errors.New("请为每个代码仓库指定版本引用")
	errVersionRefNotFound  = errors.New("找不到版本引用")
	// errVersionReviewInFlight refuses a change to where a repository stands while the version that holds it
	// is being reviewed: the review would end on refs that are no longer the version's.
	errVersionReviewInFlight = errors.New("该版本的分析正在进行，结束后才能切换仓库的默认分支")
)

type projectVersionRepoPick struct {
	RepoID string `json:"repo_id"`
	Ref    string `json:"ref"`
}

type projectVersionPayload struct {
	Version string                   `json:"version"`
	Repos   []projectVersionRepoPick `json:"repos"`
	// Current asks for the new version to be the current one, so the repositories follow it at once. The
	// first version of a project is current whatever this says.
	Current bool `json:"current"`
}

func (s *Server) handleListProjectVersions(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "id")
	if _, err := s.store.GetProject(r.Context(), projectID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "项目不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取项目")
		return
	}
	items, err := s.store.ListProjectVersions(r.Context(), projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取版本列表")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleCreateProjectVersion records the next version of a project and starts the review of what it
// changed. The version number has to be greater than the newest one recorded: going back is not supported.
// Every repository of the project has to have its place in the version.
func (s *Server) handleCreateProjectVersion(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID := chi.URLParam(r, "id")
	prj, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "项目不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取项目")
		return
	}
	var body projectVersionPayload
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "版本信息格式有误")
		return
	}
	version := strings.TrimSpace(body.Version)
	if domain.ValidateVersion(version) != nil {
		writeErr(w, http.StatusBadRequest, "版本号格式有误，请使用 2.5.1 或 v2.5.1 这样的点分数字")
		return
	}
	previous, err := s.store.ListProjectVersions(ctx, projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取版本列表")
		return
	}
	// The newest record is what a new version builds on and has to follow.
	var baseline *domain.ProjectVersion
	if len(previous) > 0 {
		baseline = previous[0]
		if c, err := domain.CompareVersion(version, baseline.Version); err != nil || c <= 0 {
			writeErr(w, http.StatusBadRequest, "新版本号必须大于已记录的最高版本 "+baseline.Version+"，暂不支持回退")
			return
		}
	}

	refs, err := s.resolveProjectVersionRefs(ctx, prj, body.Repos, baseline)
	if err != nil {
		switch {
		case errors.Is(err, errVersionRepoNotFound):
			writeErr(w, http.StatusNotFound, err.Error())
		case errors.Is(err, errVersionRepoMissing), errors.Is(err, errVersionRefBlank), errors.Is(err, errVersionRefNotFound):
			writeErr(w, http.StatusBadRequest, err.Error())
		default:
			s.logger.Error("resolve project version refs failed", "project_id", projectID, "error", err)
			writeErr(w, http.StatusInternalServerError, "无法解析各仓库的版本引用")
		}
		return
	}

	now := time.Now().UTC()
	created := &domain.ProjectVersion{
		ID:        domain.NewID("ver"),
		ProjectID: projectID,
		Version:   version,
		// A project that has versions always has a current one, so the first is current; the repositories
		// only follow a later version when it is asked for.
		IsCurrent:   baseline == nil || body.Current,
		RepoRefs:    refs,
		ReviewItems: []domain.ProjectVersionReviewItem{},
		CreatedBy:   currentUsername(ctx),
		CreatedAt:   now,
	}
	planInitialReview(created, baseline != nil, now)
	if err := s.store.CreateProjectVersion(ctx, created); err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "版本 "+version+" 已存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法创建版本")
		return
	}
	if created.ReviewStatus == domain.ProjectVersionReviewPending {
		go s.runProjectVersionReview(context.WithoutCancel(ctx), projectID, created.ID)
	}
	writeJSON(w, http.StatusCreated, created)
}

// handleSetCurrentProjectVersion makes a version the current one of its project. The default branch of
// every repository the version lists follows at once, so this moves the whole project to another version.
func (s *Server) handleSetCurrentProjectVersion(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID, versionID := chi.URLParam(r, "id"), chi.URLParam(r, "version_id")
	v, err := s.store.GetProjectVersion(ctx, projectID, versionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "版本不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取版本")
		return
	}
	if err := s.store.SetCurrentProjectVersion(ctx, projectID, v.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "版本不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法切换当前版本")
		return
	}
	v.IsCurrent = true
	// The repositories now stand on other refs; their mirrors are fetched so the ticket agent reads them.
	if prj, err := s.store.GetProject(ctx, projectID); err == nil {
		go func() {
			syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Minute)
			defer cancel()
			for _, r := range v.RepoRefs {
				s.syncConfiguredRepo(syncCtx, prj.Key, prj.ID, r.RepoID)
			}
		}()
	}
	writeJSON(w, http.StatusOK, v)
}

// planInitialReview is what the review of a version is before anything ran. There is nothing to review
// without a previous version, or when no repository moved since it; otherwise the review waits to run.
func planInitialReview(v *domain.ProjectVersion, hasBaseline bool, now time.Time) {
	switch {
	case !hasBaseline:
		v.ReviewStatus, v.Summary, v.ReviewedAt = domain.ProjectVersionReviewSkipped,
			"首个版本只记录各仓库的基线，没有可对比的上一版本。", &now
	case !versionHasChanges(v):
		v.ReviewStatus, v.Summary, v.ReviewedAt = domain.ProjectVersionReviewSkipped,
			"各仓库在本版本与上一版本之间没有代码变更，知识库与角色记忆无需复核。", &now
	default:
		v.ReviewStatus = domain.ProjectVersionReviewPending
	}
}

// resolveProjectVersionRefs settles where every repository of the project stands in a new version. Each one
// has to be named; its ref is synchronized and resolved to a commit, and the commit of the previous version
// is what it is compared with.
func (s *Server) resolveProjectVersionRefs(ctx context.Context, prj *domain.Project, picked []projectVersionRepoPick, baseline *domain.ProjectVersion) ([]domain.ProjectVersionRepo, error) {
	repos, err := s.store.ListProjectRepos(ctx, prj.ID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*domain.ProjectRepo, len(repos))
	for _, r := range repos {
		byID[r.ID] = r
	}
	// A repository named twice keeps its first ref.
	choices := make([]projectVersionRepoPick, 0, len(repos))
	seen := make(map[string]bool, len(picked))
	for _, pick := range picked {
		r, ok := byID[pick.RepoID]
		if !ok {
			return nil, fmt.Errorf("%w：%s", errVersionRepoNotFound, pick.RepoID)
		}
		if seen[r.ID] {
			continue
		}
		seen[r.ID] = true
		if strings.TrimSpace(pick.Ref) == "" {
			return nil, fmt.Errorf("%w：仓库「%s」", errVersionRefBlank, r.Name)
		}
		choices = append(choices, projectVersionRepoPick{RepoID: r.ID, Ref: strings.TrimSpace(pick.Ref)})
	}
	var missing []string
	for _, r := range repos {
		if !seen[r.ID] {
			missing = append(missing, "「"+r.Name+"」")
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w：%s", errVersionRepoMissing, strings.Join(missing, "、"))
	}

	// The mirrors are fetched in turn under one process-wide lock, so all of them share one budget.
	syncCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	refs := make([]domain.ProjectVersionRepo, 0, len(choices))
	for _, pick := range choices {
		r := byID[pick.RepoID]
		s.syncConfiguredRepo(syncCtx, prj.Key, prj.ID, r.ID)
		entry, err := s.versionRepoEntry(syncCtx, prj, r, pick.Ref, versionRepoBaseline(baseline, r))
		if err != nil {
			return nil, fmt.Errorf("%w：仓库「%s」中没有「%s」，请确认分支、标签或提交号已推送到远端", errVersionRefNotFound, r.Name, pick.Ref)
		}
		refs = append(refs, entry)
	}
	slices.SortFunc(refs, func(a, b domain.ProjectVersionRepo) int { return strings.Compare(a.RepoName, b.RepoName) })
	return refs, nil
}

// versionRepoBaseline is the commit a previous version held for a repository, or empty when it did not have
// the repository. One deleted and added back under the same name continues from that name.
func versionRepoBaseline(baseline *domain.ProjectVersion, r *domain.ProjectRepo) string {
	if baseline == nil {
		return ""
	}
	for _, prev := range baseline.RepoRefs {
		if prev.RepoID == r.ID || prev.RepoName == r.Name {
			return prev.Commit
		}
	}
	return ""
}

// versionRepoEntry records where a repository stands in a version: the ref picked for it, the commit the
// ref resolves to in the local mirror, and how many commits lie between that and the previous version's.
func (s *Server) versionRepoEntry(ctx context.Context, prj *domain.Project, r *domain.ProjectRepo, ref, fromCommit string) (domain.ProjectVersionRepo, error) {
	commit, err := s.repos.ResolveRef(ctx, prj.Key, r.Name, ref)
	if err != nil {
		return domain.ProjectVersionRepo{}, err
	}
	entry := domain.ProjectVersionRepo{RepoID: r.ID, RepoName: r.Name, Ref: ref, Commit: commit, FromCommit: fromCommit}
	if fromCommit != "" && fromCommit != commit {
		if count, err := s.repos.CountCommits(ctx, prj.Key, r.Name, fromCommit, commit); err == nil {
			entry.CommitCount = count
		} else {
			s.logger.Warn("count version commits failed", "project_id", prj.ID, "repo", r.Name, "error", err)
		}
	}
	return entry, nil
}

// currentProjectVersion is the version the repositories of a project follow, or nil while it has none.
func (s *Server) currentProjectVersion(ctx context.Context, projectID string) (*domain.ProjectVersion, error) {
	versions, err := s.store.ListProjectVersions(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return domain.CurrentProjectVersion(versions), nil
}

// versionRepoIndex is where a version holds a repository, or -1 when it does not.
func versionRepoIndex(v *domain.ProjectVersion, repoID string) int {
	if v == nil {
		return -1
	}
	return slices.IndexFunc(v.RepoRefs, func(ref domain.ProjectVersionRepo) bool { return ref.RepoID == repoID })
}

// saveRepoDefaultBranch stores a repository whose default branch was set, then fetches its mirror. While
// the project has a current version that holds the repository, the branch is also the version's ref for
// it, so the version is kept in step (see linkRepoDefaultBranch).
func (s *Server) saveRepoDefaultBranch(ctx context.Context, prj *domain.Project, r *domain.ProjectRepo) error {
	mu := s.versionLinkLock(prj.ID)
	mu.Lock()
	defer mu.Unlock()
	current, err := s.currentProjectVersion(ctx, prj.ID)
	if err != nil {
		return err
	}
	if versionRepoIndex(current, r.ID) >= 0 && current.ReviewStatus.InFlight() {
		return fmt.Errorf("%w（%s）", errVersionReviewInFlight, current.Version)
	}
	if err := s.store.UpdateProjectRepo(ctx, r); err != nil {
		return err
	}
	if versionRepoIndex(current, r.ID) < 0 {
		go s.syncConfiguredRepo(context.WithoutCancel(ctx), prj.Key, prj.ID, r.ID)
		return nil
	}
	return s.linkRepoDefaultBranch(ctx, prj, r, current)
}

// versionLinkLock is the lock that keeps the changes to where the repositories of a project stand in its
// current version one at a time: each reads the version and writes it back whole, so two at once would
// have the second undo the first.
func (s *Server) versionLinkLock(projectID string) *sync.Mutex {
	held, _ := s.versionLinkMus.LoadOrStore(projectID, &sync.Mutex{})
	return held.(*sync.Mutex)
}

// linkRepoDefaultBranch carries the default branch of a repository into the current version, which from
// then on holds it as the repository's ref. The branch is resolved to a commit; when that is not the commit
// the version recorded, the version covers changes that were never reviewed, so its review starts over.
func (s *Server) linkRepoDefaultBranch(ctx context.Context, prj *domain.Project, r *domain.ProjectRepo, current *domain.ProjectVersion) error {
	idx := versionRepoIndex(current, r.ID)
	fromCommit := current.RepoRefs[idx].FromCommit
	// The mirrors are fetched under one process-wide lock, so the fetch and the lookup share one budget.
	syncCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	s.syncConfiguredRepo(syncCtx, prj.Key, prj.ID, r.ID)
	entry, err := s.versionRepoEntry(syncCtx, prj, r, r.ProdBranch, fromCommit)
	if err != nil {
		// The branch is kept as typed, as it is for a repository no version holds; only its commit is
		// unknown until the mirror has the branch.
		s.logger.Warn("resolve default branch of current version failed", "project_id", prj.ID, "repo", r.Name, "error", err)
		entry = domain.ProjectVersionRepo{RepoID: r.ID, RepoName: r.Name, Ref: r.ProdBranch, FromCommit: fromCommit}
	}
	moved := entry.Commit != "" && entry.Commit != current.RepoRefs[idx].Commit
	current.RepoRefs[idx] = entry
	slices.SortFunc(current.RepoRefs, func(a, b domain.ProjectVersionRepo) int { return strings.Compare(a.RepoName, b.RepoName) })
	if err := s.store.UpdateProjectVersionRefs(ctx, current); err != nil {
		return err
	}
	if !moved {
		return nil
	}
	s.restartVersionReview(ctx, prj, current)
	if err := s.store.UpdateProjectVersionReview(ctx, current); err != nil {
		return err
	}
	if current.ReviewStatus == domain.ProjectVersionReviewPending {
		go s.runProjectVersionReview(context.WithoutCancel(ctx), prj.ID, current.ID)
	}
	return nil
}

// addRepoToCurrentVersion gives a repository that was just added its place in the current version, so
// that the version keeps listing every repository of the project. It reports whether the project had a
// current version: the mirror is then fetched at once, to resolve the branch to a commit.
func (s *Server) addRepoToCurrentVersion(ctx context.Context, prj *domain.Project, r *domain.ProjectRepo) bool {
	mu := s.versionLinkLock(prj.ID)
	mu.Lock()
	defer mu.Unlock()
	current, err := s.currentProjectVersion(ctx, prj.ID)
	if err != nil {
		s.logger.Warn("load current version failed", "project_id", prj.ID, "error", err)
		return false
	}
	if current == nil {
		return false
	}
	// A repository deleted and added back under the same name continues from where the old one stood.
	fromCommit := ""
	refs := make([]domain.ProjectVersionRepo, 0, len(current.RepoRefs)+1)
	for _, ref := range current.RepoRefs {
		if ref.RepoName == r.Name {
			fromCommit = ref.FromCommit
			continue
		}
		refs = append(refs, ref)
	}
	syncCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	s.syncConfiguredRepo(syncCtx, prj.Key, prj.ID, r.ID)
	entry, err := s.versionRepoEntry(syncCtx, prj, r, r.ProdBranch, fromCommit)
	if err != nil {
		s.logger.Warn("resolve default branch of added repository failed", "project_id", prj.ID, "repo", r.Name, "error", err)
		entry = domain.ProjectVersionRepo{RepoID: r.ID, RepoName: r.Name, Ref: r.ProdBranch, FromCommit: fromCommit}
	}
	refs = append(refs, entry)
	slices.SortFunc(refs, func(a, b domain.ProjectVersionRepo) int { return strings.Compare(a.RepoName, b.RepoName) })
	current.RepoRefs = refs
	if err := s.store.UpdateProjectVersionRefs(ctx, current); err != nil {
		s.logger.Warn("add repository to current version failed", "project_id", prj.ID, "repo", r.Name, "error", err)
	}
	return true
}

// restartVersionReview puts the review of a version back to where it starts, as if the version had just
// been recorded with the refs it holds now, and leaves a review that has to run to its caller.
func (s *Server) restartVersionReview(ctx context.Context, prj *domain.Project, v *domain.ProjectVersion) {
	v.ReviewRunID, v.ReviewError, v.Summary, v.ReviewedAt = "", "", "", nil
	v.ReviewItems = []domain.ProjectVersionReviewItem{}
	planInitialReview(v, s.previousProjectVersion(ctx, prj.ID, v.ID) != "", time.Now().UTC())
}

// versionHasChanges reports whether any repository moved between the previous and this version.
func versionHasChanges(v *domain.ProjectVersion) bool {
	for _, ref := range v.RepoRefs {
		if ref.FromCommit != "" && ref.FromCommit != ref.Commit && ref.CommitCount > 0 {
			return true
		}
	}
	return false
}

// currentUsername is the signed-in user's name, or empty outside a request that carries one.
func currentUsername(ctx context.Context) string {
	if u := auth.CurrentUser(ctx); u != nil {
		return u.Username
	}
	return ""
}

// handleReviewProjectVersion starts the review of a version again, for one that failed or whose
// result is worth a second pass.
func (s *Server) handleReviewProjectVersion(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID, versionID := chi.URLParam(r, "id"), chi.URLParam(r, "version_id")
	v, err := s.store.GetProjectVersion(ctx, projectID, versionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "版本不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取版本")
		return
	}
	if v.ReviewStatus.InFlight() {
		writeErr(w, http.StatusConflict, "该版本的分析正在进行")
		return
	}
	v.ReviewStatus, v.ReviewError, v.ReviewRunID, v.Summary, v.ReviewedAt = domain.ProjectVersionReviewPending, "", "", "", nil
	v.ReviewItems = []domain.ProjectVersionReviewItem{}
	if err := s.store.UpdateProjectVersionReview(ctx, v); err != nil {
		writeErr(w, http.StatusInternalServerError, "无法更新版本")
		return
	}
	go s.runProjectVersionReview(context.WithoutCancel(ctx), projectID, v.ID)
	writeJSON(w, http.StatusAccepted, v)
}

// handleDeleteProjectVersion removes a version record. Only the newest one goes, so a mistyped
// version number can be corrected; what its review wrote to the knowledge base or the memory stays.
// A current version that goes makes the newest one left current, so the repositories follow that one.
func (s *Server) handleDeleteProjectVersion(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	projectID, versionID := chi.URLParam(r, "id"), chi.URLParam(r, "version_id")
	v, err := s.store.GetProjectVersion(ctx, projectID, versionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "版本不存在")
			return
		}
		writeErr(w, http.StatusInternalServerError, "无法读取版本")
		return
	}
	versions, err := s.store.ListProjectVersions(ctx, projectID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "无法读取版本列表")
		return
	}
	if len(versions) == 0 || versions[0].ID != v.ID {
		writeErr(w, http.StatusConflict, "只能删除最新的一条版本记录")
		return
	}
	if v.ReviewStatus.InFlight() {
		writeErr(w, http.StatusConflict, "该版本的分析正在进行，结束后才能删除")
		return
	}
	if err := s.store.DeleteProjectVersion(ctx, projectID, v.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "无法删除版本")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// runProjectVersionReview reviews one version. The reviews of a project run one at a time: a second
// waits for the first, and gives up when it finds its version no longer waiting for it.
func (s *Server) runProjectVersionReview(ctx context.Context, projectID, versionID string) {
	mu := s.versionReviewLock(projectID)
	mu.Lock()
	defer mu.Unlock()

	v, err := s.store.GetProjectVersion(ctx, projectID, versionID)
	if err != nil || v.ReviewStatus != domain.ProjectVersionReviewPending {
		return
	}
	prj, err := s.store.GetProject(ctx, projectID)
	if err != nil {
		s.finishProjectVersionReview(ctx, v, errors.New("项目已不存在，无法分析"))
		return
	}
	v.ReviewStatus, v.ReviewError = domain.ProjectVersionReviewRunning, ""
	if err := s.saveProjectVersionReview(ctx, v); err != nil {
		s.logger.Warn("mark version review running failed", "version_id", v.ID, "error", err)
		return
	}
	s.reviewProjectVersion(ctx, prj, v)
}

// versionReviewLock is the lock that keeps the version reviews of one project one at a time.
func (s *Server) versionReviewLock(projectID string) *sync.Mutex {
	held, _ := s.versionReviewMus.LoadOrStore(projectID, &sync.Mutex{})
	return held.(*sync.Mutex)
}

func (s *Server) reviewProjectVersion(ctx context.Context, prj *domain.Project, v *domain.ProjectVersion) {
	changes := s.versionRepoChanges(ctx, prj, v)
	if len(changes) == 0 {
		now := time.Now().UTC()
		v.ReviewStatus, v.Summary, v.ReviewedAt = domain.ProjectVersionReviewCompleted,
			"本版本与上一版本之间没有可比较的代码变更，知识库与角色记忆无需复核。", &now
		s.finishProjectVersionReview(ctx, v, nil)
		return
	}

	s.cfgMu.RLock()
	llmCfg := s.cfg.LLM
	harnessCfg := s.cfg.Harness
	s.cfgMu.RUnlock()
	llmCfg.ProjectFallbackProfiles = prj.AgentConfig.Models.RoleFallbackProfiles
	resolved, err := llm.ResolveModel(domain.AgentRoleCurator, prj.AgentConfig.Models, llmCfg)
	if err != nil || !llm.HasChatModel(llmCfg, resolved.Profile, string(domain.AgentRoleCurator), "") {
		s.finishProjectVersionReview(ctx, v, errors.New("未配置总结 Agent（curator）可用的模型档位或 provider 密钥，配置后可重新分析"))
		return
	}

	var onEvent func(*domain.AgentEvent)
	if s.sse != nil {
		onEvent = s.sse.Publish
	}
	runCtx, cancel := context.WithTimeout(ctx, versionReviewTimeout)
	defer cancel()
	res, reviewErr := curator.New(s.store, s.kb, s.mem, s.llmGateway(llmCfg)).ReviewVersion(runCtx, curator.VersionReviewRequest{
		Project:          prj,
		Version:          v.Version,
		PreviousVersion:  s.previousProjectVersion(ctx, prj.ID, v.ID),
		ProfileName:      resolved.ProfileName,
		ModelName:        resolved.Profile.Model,
		MaxContextTokens: resolved.Profile.MaxContext,
		KeepRecentTokens: harnessCfg.CompactionKeepRecentTokens,
		TriggerRatio:     harnessCfg.CompactionTriggerRatio,
		Repos:            s.repos,
		RepoChanges:      changes,
		OnEvent:          onEvent,
	})
	updatedDocs, updatedMemory := 0, 0
	if res != nil {
		updatedDocs, updatedMemory = len(res.UpdatedDocs), len(res.UpdatedMemory)
		v.ReviewRunID, v.Summary, v.ReviewItems = res.RunID, res.Summary, res.Items
	}
	s.finishProjectVersionReview(ctx, v, reviewErr)
	s.logger.Info("version review finished", "project_id", prj.ID, "version_id", v.ID,
		"run_id", v.ReviewRunID, "status", v.ReviewStatus, "updated_docs", updatedDocs, "updated_memory", updatedMemory)
}

// finishProjectVersionReview records how a review ended. A reviewErr marks it failed but keeps what
// it wrote and said before failing.
func (s *Server) finishProjectVersionReview(ctx context.Context, v *domain.ProjectVersion, reviewErr error) {
	now := time.Now().UTC()
	v.ReviewedAt = &now
	if reviewErr != nil {
		v.ReviewStatus = domain.ProjectVersionReviewFailed
		v.ReviewError = clipRunes(reviewErr.Error(), 500)
	} else {
		v.ReviewStatus = domain.ProjectVersionReviewCompleted
		v.ReviewError = ""
	}
	if err := s.saveProjectVersionReview(ctx, v); err != nil {
		s.logger.Warn("save version review failed", "version_id", v.ID, "error", err)
	}
}

func (s *Server) saveProjectVersionReview(ctx context.Context, v *domain.ProjectVersion) error {
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.store.UpdateProjectVersionReview(saveCtx, v)
}

// versionRepoChanges gathers, for every repository that moved in this version, the commits and the
// diffstat between the previous commit and this one. A repository that cannot be read is left out.
func (s *Server) versionRepoChanges(ctx context.Context, prj *domain.Project, v *domain.ProjectVersion) []curator.VersionRepoChange {
	var changes []curator.VersionRepoChange
	for _, ref := range v.RepoRefs {
		if ref.FromCommit == "" || ref.FromCommit == ref.Commit {
			continue
		}
		readCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		commits, truncated, err := s.repos.RangeCommits(readCtx, prj.Key, ref.RepoName, ref.FromCommit, ref.Commit, 0, versionPromptCommits)
		if err != nil {
			cancel()
			s.logger.Warn("read version commits failed", "project_id", prj.ID, "repo", ref.RepoName, "error", err)
			continue
		}
		stat, statErr := s.repos.DiffStat(readCtx, prj.Key, ref.RepoName, ref.FromCommit, ref.Commit, 12*1024)
		cancel()
		if statErr != nil {
			stat = ""
		}
		changes = append(changes, curator.VersionRepoChange{
			RepoName: ref.RepoName, Ref: ref.Ref, FromCommit: ref.FromCommit, ToCommit: ref.Commit,
			CommitCount: ref.CommitCount, Commits: commits, Truncated: truncated, DiffStat: stat,
		})
	}
	return changes
}

// previousProjectVersion is the version number of the record right before one version.
func (s *Server) previousProjectVersion(ctx context.Context, projectID, versionID string) string {
	versions, err := s.store.ListProjectVersions(ctx, projectID)
	if err != nil {
		return ""
	}
	for i, item := range versions {
		if item.ID == versionID && i+1 < len(versions) {
			return versions[i+1].Version
		}
	}
	return ""
}
