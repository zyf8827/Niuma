package api

import (
	"errors"
	"io/fs"
	"maps"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
)

var (
	errTechAssistBadName = errors.New("invalid tech assist name")
	errTechAssistNotFile = errors.New("not a regular tech assist file")
)

type techAssistFile struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Preview string `json:"preview"` // text | image | download | expired
}

// handleListTechAssistFiles lists regular files already stored for one ticket, plus the
// attachments the retention cleanup deleted, marked as expired.
func (s *Server) handleListTechAssistFiles(w http.ResponseWriter, r *http.Request) {
	ticketID, dataDir, ok := s.techAssistLocation(w, r)
	if !ok {
		return
	}
	items, err := listTechAssistFiles(dataDir, ticketID)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, errTechAssistNotFile) {
			writeJSON(w, http.StatusOK, map[string]any{"items": []techAssistFile{}})
			return
		}
		s.logger.Error("list tech assist files failed", "ticket_id", ticketID, "error", err)
		writeErr(w, http.StatusInternalServerError, "无法读取协助附件")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleGetTechAssistFile reads one file from that ticket's tech_assist directory.
func (s *Server) handleGetTechAssistFile(w http.ResponseWriter, r *http.Request) {
	ticketID, dataDir, ok := s.techAssistLocation(w, r)
	if !ok {
		return
	}
	name := r.URL.Query().Get("name")
	f, info, err := openTechAssistFile(dataDir, ticketID, name)
	if err != nil {
		if errors.Is(err, errTechAssistBadName) {
			writeErr(w, http.StatusBadRequest, "无效的文件名")
			return
		}
		if os.IsNotExist(err) || errors.Is(err, errTechAssistNotFile) {
			writeErr(w, http.StatusNotFound, "协助附件不存在")
			return
		}
		s.logger.Error("read tech assist file failed", "ticket_id", ticketID, "error", err)
		writeErr(w, http.StatusInternalServerError, "无法读取协助附件")
		return
	}
	defer f.Close()
	setTechAssistHeaders(w, name)
	// Empty name keeps ServeContent from deriving text/html or image/svg+xml from the extension.
	http.ServeContent(w, r, "", info.ModTime(), f)
}

func (s *Server) techAssistLocation(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	tk, err := s.store.GetTicket(r.Context(), chi.URLParam(r, "id"))
	if err != nil || !validSinglePathName(tk.ID) {
		writeErr(w, http.StatusNotFound, "ticket not found")
		return "", "", false
	}
	s.cfgMu.RLock()
	dataDir := s.cfg.Storage.DataDir
	s.cfgMu.RUnlock()
	return tk.ID, dataDir, true
}

func listTechAssistFiles(dataDir, ticketID string) ([]techAssistFile, error) {
	ticketDir, err := openTicketAttachmentRoot(dataDir, ticketID)
	if err != nil {
		return nil, err
	}
	defer ticketDir.Close()
	items := make([]techAssistFile, 0)
	present := map[string]bool{}
	if root, err := openRealDir(ticketDir, "tech_assist"); err == nil {
		defer root.Close()
		entries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			return nil, err
		}
		for _, ent := range entries {
			name := ent.Name()
			if !validSinglePathName(name) {
				continue
			}
			info, err := ent.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			present[name] = true
			items = append(items, techAssistFile{
				Name:    name,
				Size:    info.Size(),
				Preview: techAssistPreview(name),
			})
		}
	} else if !os.IsNotExist(err) && !errors.Is(err, errTechAssistNotFile) {
		return nil, err
	}
	// Attachments the retention cleanup deleted stay listed, unless the name is in use again.
	expired := loadExpiredAttachments(ticketDir)
	for _, name := range slices.Sorted(maps.Keys(expired)) {
		if validSinglePathName(name) && !present[name] {
			items = append(items, techAssistFile{Name: name, Size: expired[name], Preview: "expired"})
		}
	}
	return items, nil
}

func openTechAssistFile(dataDir, ticketID, name string) (*os.File, fs.FileInfo, error) {
	if !validSinglePathName(name) {
		return nil, nil, errTechAssistBadName
	}
	root, err := openTechAssistRoot(dataDir, ticketID)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	return openRegularAttachmentFile(root, name)
}

func openRegularAttachmentFile(root *os.Root, name string) (*os.File, fs.FileInfo, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errTechAssistNotFile
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		if err == nil {
			err = errTechAssistNotFile
		}
		return nil, nil, err
	}
	return f, st, nil
}

// openTechAssistRoot confines later names to <dataDir>/attachments/<ticketID>/tech_assist.
// Symlinked path components are rejected so the root cannot be swung outside that directory.
func openTechAssistRoot(dataDir, ticketID string) (*os.Root, error) {
	ticketDir, err := openTicketAttachmentRoot(dataDir, ticketID)
	if err != nil {
		return nil, err
	}
	defer ticketDir.Close()
	return openRealDir(ticketDir, "tech_assist")
}

func openTicketAttachmentRoot(dataDir, ticketID string) (*os.Root, error) {
	if !validSinglePathName(ticketID) {
		return nil, errTechAssistBadName
	}
	data, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, err
	}
	defer data.Close()
	attachments, err := openRealDir(data, "attachments")
	if err != nil {
		return nil, err
	}
	defer attachments.Close()
	return openRealDir(attachments, ticketID)
}

func openRealDir(parent *os.Root, name string) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errTechAssistNotFile
	}
	return parent.OpenRoot(name)
}

func validSinglePathName(name string) bool {
	if name == "" || name == "." || name == ".." || name != filepath.Base(name) || strings.ContainsAny(name, `/\`) {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func techAssistPreview(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".txt", ".text", ".log", ".md", ".markdown", ".json", ".yaml", ".yml", ".csv", ".toml", ".ini", ".conf", ".cfg":
		return "text"
	case ".png", ".jpg", ".jpeg", ".jfif", ".gif", ".webp":
		return "image"
	default:
		return "download"
	}
}

func setTechAssistHeaders(w http.ResponseWriter, name string) {
	ctype := "application/octet-stream"
	disp := "attachment"
	switch techAssistPreview(name) {
	case "text":
		ctype = "text/plain; charset=utf-8"
		disp = "inline"
	case "image":
		disp = "inline"
		switch strings.ToLower(filepath.Ext(name)) {
		case ".jpg", ".jpeg", ".jfif":
			ctype = "image/jpeg"
		case ".png":
			ctype = "image/png"
		case ".gif":
			ctype = "image/gif"
		case ".webp":
			ctype = "image/webp"
		default:
			ctype = "application/octet-stream"
			disp = "attachment"
		}
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Content-Type", ctype)
	if cd := mime.FormatMediaType(disp, map[string]string{"filename": name}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	} else {
		w.Header().Set("Content-Disposition", disp)
	}
}
