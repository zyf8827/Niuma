package api

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"niuma/internal/config"
	"niuma/internal/harness/llm"
)

func ticketMediaInputs(dataDir, ticketID string, profile config.ModelProfile, skipImages bool) []llm.MediaInput {
	root, err := openTicketAttachmentRoot(dataDir, ticketID)
	if err != nil {
		return nil
	}
	defer root.Close()

	type candidate struct {
		llm.MediaInput
		info fs.FileInfo
		root *os.Root
	}
	var files []candidate
	dirs := map[string]*os.Root{".": root}
	if assist, err := openRealDir(root, "tech_assist"); err == nil {
		defer assist.Close()
		dirs["tech_assist"] = assist
	}
	for dir, dirRoot := range dirs {
		entries, _ := fs.ReadDir(dirRoot.FS(), ".")
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !validSinglePathName(entry.Name()) {
				continue
			}
			modality, mime := ticketMediaType(entry.Name())
			if (skipImages && modality == config.InputImage) || !profile.SupportsInput(modality) {
				continue
			}
			if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
				files = append(files, candidate{
					MediaInput: llm.MediaInput{FileID: filepath.ToSlash(filepath.Join(dir, entry.Name())), Modality: modality, MIME: mime},
					info:       info,
					root:       dirRoot,
				})
			}
		}
	}
	slices.SortStableFunc(files, func(a, b candidate) int {
		if byTime := b.info.ModTime().Compare(a.info.ModTime()); byTime != 0 {
			return byTime
		}
		return strings.Compare(a.FileID, b.FileID)
	})

	// shortcut: bound inline media to eight files and 16 MiB; add provider-specific uploads for larger media.
	remaining := int64(16 << 20)
	var inputs []llm.MediaInput
	for _, file := range files {
		if len(inputs) == 8 || remaining == 0 {
			break
		}
		if file.info.Size() <= 0 || file.info.Size() > remaining {
			continue
		}
		handle, _, err := openRegularAttachmentFile(file.root, file.info.Name())
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(handle, remaining+1))
		handle.Close()
		if err != nil || len(data) == 0 || int64(len(data)) > remaining {
			continue
		}
		file.Data = data
		inputs = append(inputs, file.MediaInput)
		remaining -= int64(len(data))
	}
	return inputs
}

func ticketMediaType(name string) (config.InputModality, string) {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".jfif":
		return config.InputImage, "image/jpeg"
	case ".png":
		return config.InputImage, "image/png"
	case ".webp":
		return config.InputImage, "image/webp"
	case ".gif":
		return config.InputImage, "image/gif"
	case ".wav":
		return config.InputAudio, "audio/wav"
	case ".mp3":
		return config.InputAudio, "audio/mp3"
	case ".mp4":
		return config.InputVideo, "video/mp4"
	case ".mov":
		return config.InputVideo, "video/quicktime"
	case ".webm":
		return config.InputVideo, "video/webm"
	default:
		return "", ""
	}
}
