package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

type llmHistoryRequestRef struct {
	Shape    string                 `json:"shape"`
	Messages []llmHistoryMessageRef `json:"messages"`
}

type llmHistoryMessageRef struct {
	Body  string   `json:"body"`
	Parts []string `json:"parts,omitempty"`
}

func storeLLMHistoryRequest(dir, raw string) (*llmHistoryRequestRef, error) {
	var shape map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &shape) != nil {
		return nil, nil
	}
	var messages []json.RawMessage
	if json.Unmarshal(shape["messages"], &messages) != nil || messages == nil {
		return nil, nil
	}
	delete(shape, "messages")
	blocks := filepath.Join(dir, "blocks")
	if err := os.MkdirAll(blocks, 0o700); err != nil {
		return nil, err
	}
	shapeJSON, err := json.Marshal(shape)
	if err != nil {
		return nil, err
	}
	shapeRef, err := storeLLMHistoryBlock(blocks, shapeJSON)
	if err != nil {
		return nil, err
	}
	ref := &llmHistoryRequestRef{Shape: shapeRef, Messages: make([]llmHistoryMessageRef, 0, len(messages))}
	for _, message := range messages {
		var item llmHistoryMessageRef
		var fields map[string]json.RawMessage
		if json.Unmarshal(message, &fields) == nil {
			var parts []json.RawMessage
			if json.Unmarshal(fields["content"], &parts) == nil && len(parts) > 0 {
				delete(fields, "content")
				message, err = json.Marshal(fields)
				if err != nil {
					return nil, err
				}
				for _, part := range parts {
					key, err := storeLLMHistoryBlock(blocks, part)
					if err != nil {
						return nil, err
					}
					item.Parts = append(item.Parts, key)
				}
			}
		}
		item.Body, err = storeLLMHistoryBlock(blocks, message)
		if err != nil {
			return nil, err
		}
		ref.Messages = append(ref.Messages, item)
	}
	return ref, nil
}

func storeLLMHistoryBlock(dir string, raw []byte) (string, error) {
	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	path := filepath.Join(dir, hash+".json")
	if _, err := os.Stat(path); err == nil {
		return hash, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	file, err := os.CreateTemp(dir, ".block-")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(raw)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return "", err
	}
	// Publish complete blocks before appending any JSONL entries that reference them.
	if err := os.Link(file.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	return hash, nil
}
