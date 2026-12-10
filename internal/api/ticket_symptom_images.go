package api

import (
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"

	"github.com/go-chi/chi/v5"

	"niuma/internal/domain"
	"niuma/internal/ticket"
)

func saveTicketSymptomImage(dataDir, ticketID, name string) error {
	f, _, err := openTechAssistFile(dataDir, ticketID, name)
	if err != nil {
		return err
	}
	defer f.Close()
	var header [512]byte
	n, err := f.Read(header[:])
	if err != nil {
		return err
	}
	var ext string
	switch http.DetectContentType(header[:n]) {
	case "image/jpeg":
		ext = ".jpg"
	case "image/png":
		ext = ".png"
	case "image/gif":
		ext = ".gif"
	case "image/webp":
		ext = ".webp"
	default:
		return fmt.Errorf("unsupported symptom image format")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	root, err := openTicketAttachmentRoot(dataDir, ticketID)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(ticket.SymptomImagesDir, 0700); err != nil {
		return err
	}
	dir, err := openRealDir(root, ticket.SymptomImagesDir)
	if err != nil {
		return err
	}
	defer dir.Close()
	pending := domain.NewID("img")
	out, err := dir.OpenFile(pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(pending)
	_, copyErr := io.Copy(out, f)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	return dir.Rename(pending, pending+ext)
}

func openTicketSymptomImages(dataDir, ticketID string) (*os.Root, error) {
	root, err := openTicketAttachmentRoot(dataDir, ticketID)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return openRealDir(root, ticket.SymptomImagesDir)
}

func (s *Server) ticketSymptomImageURLs(ticketID, prefix string) []string {
	s.cfgMu.RLock()
	dataDir := s.cfg.Storage.DataDir
	s.cfgMu.RUnlock()
	root, err := openTicketSymptomImages(dataDir, ticketID)
	if err != nil {
		return nil
	}
	defer root.Close()
	items, _ := fs.ReadDir(root.FS(), ".")
	var paths []string
	for _, item := range items {
		if item.Type().IsRegular() && validSinglePathName(item.Name()) && techAssistPreview(item.Name()) == "image" {
			paths = append(paths, prefix+url.PathEscape(item.Name()))
		}
	}
	return paths
}

func (s *Server) handlePublicTicketSymptomImage(w http.ResponseWriter, r *http.Request) {
	if id, _ := s.publicTicketLinkID(w, r); id != "" {
		s.handleTicketSymptomImage(w, r)
	}
}

func (s *Server) handleTicketSymptomImage(w http.ResponseWriter, r *http.Request) {
	ticketID, dataDir, ok := s.techAssistLocation(w, r)
	if !ok {
		return
	}
	name := chi.URLParam(r, "name")
	if !validSinglePathName(name) || techAssistPreview(name) != "image" {
		writeErr(w, http.StatusNotFound, "问题图片不存在")
		return
	}
	root, err := openTicketSymptomImages(dataDir, ticketID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "问题图片不存在")
		return
	}
	defer root.Close()
	f, info, err := openRegularAttachmentFile(root, name)
	if err != nil {
		writeErr(w, http.StatusNotFound, "问题图片不存在")
		return
	}
	defer f.Close()
	setTechAssistHeaders(w, name)
	http.ServeContent(w, r, "", info.ModTime(), f)
}
