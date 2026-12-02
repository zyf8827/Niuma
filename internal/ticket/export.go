package ticket

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"niuma/internal/store"
)

// SymptomImagesDir holds copies of inbound images used by the ticket preview.
const SymptomImagesDir = "symptom_images"

// ExportZip packs a ticket's full context (ticket.json, README.md, timeline.jsonl, agent runs/events, and attachments)
// into a downloadable zip archive (03-spec §11).
func ExportZip(ctx context.Context, st store.Store, dataDir, ticketID string, w io.Writer) (string, error) {
	tk, err := st.GetTicket(ctx, ticketID)
	if err != nil {
		return "", err
	}
	events, _ := st.ListTicketEvents(ctx, ticketID)
	runs, _ := st.ListAgentRuns(ctx, ticketID)

	root := fmt.Sprintf("%s_%s", tk.Number, time.Now().UTC().Format("20060102"))
	zw := zip.NewWriter(w)
	defer zw.Close()

	writeFile := func(rel string, data []byte) error {
		f, err := zw.Create(filepath.ToSlash(filepath.Join(root, rel)))
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		return err
	}

	// 1. ticket.json
	tkJSON, _ := json.MarshalIndent(tk, "", "  ")
	if err := writeFile("ticket.json", tkJSON); err != nil {
		return "", err
	}

	// 2. README.md
	var md bytes.Buffer
	fmt.Fprintf(&md, "# %s · %s\n\n", tk.Number, tk.Title)
	fmt.Fprintf(&md, "- 状态：`%s` | 处理模式：`%s` | 优先级：`%s` | 缺陷类型：`%s`\n", tk.Status, tk.HandlingMode, tk.Priority, tk.IssueKind)
	fmt.Fprintf(&md, "- 上报人：%s | 认领人：%s | 解决版本：%s\n\n", tk.ReporterName, tk.AssigneeName, tk.FixedVersion)
	if tk.Resolution != "" {
		fmt.Fprintf(&md, "- 处理结果：%s\n\n", tk.Resolution)
	}
	if symptom, err := st.GetSymptom(ctx, tk.ID); err == nil && symptom != nil && symptom.Text != "" {
		fmt.Fprintf(&md, "## 问题描述\n%s\n\n", symptom.Text)
	}
	if finding := LatestPublicFinding(events); finding != "" {
		fmt.Fprintf(&md, "## 问题研判\n%s\n\n", finding)
	}
	fmt.Fprintf(&md, "## 摘要\n%s\n\n", tk.Summary)
	if forward, _, err := st.TicketDuplicates(ctx, tk.ID); err == nil && forward != nil && forward.State == "active" {
		if original, err := st.GetTicket(ctx, forward.TargetID); err == nil {
			fmt.Fprintf(&md, "## 工单关联\n重复于 %s\n\n", original.Number)
		}
	}
	if tk.AIConclusion != nil {
		if tk.AIConclusion.ProblemPhenomenon != "" {
			fmt.Fprintf(&md, "## 问题现象\n%s\n\n", tk.AIConclusion.ProblemPhenomenon)
		}
		fmt.Fprintf(&md, "## AI 结论\n%s\n\n## 给提问人的建议\n%s\n\n## 技术根因\n%s\n\n", tk.AIConclusion.Summary, tk.AIConclusion.UserAdvice, tk.AIConclusion.RootCause)
	}
	if tk.HumanConclusionMD != "" {
		fmt.Fprintf(&md, "## 人工结论\n%s\n", tk.HumanConclusionMD)
	}
	if err := writeFile("README.md", md.Bytes()); err != nil {
		return "", err
	}

	// 3. timeline.jsonl
	var tl bytes.Buffer
	for _, ev := range events {
		line, _ := json.Marshal(ev)
		tl.Write(line)
		tl.WriteByte('\n')
	}
	if err := writeFile("timeline.jsonl", tl.Bytes()); err != nil {
		return "", err
	}

	// 4. agent/runs.json + run_<id>.jsonl
	runsJSON, _ := json.MarshalIndent(runs, "", "  ")
	if err := writeFile("agent/runs.json", runsJSON); err != nil {
		return "", err
	}
	for _, r := range runs {
		aevts, _ := st.ListAgentEvents(ctx, r.ID)
		var buf bytes.Buffer
		for _, ev := range aevts {
			line, _ := json.Marshal(ev)
			buf.Write(line)
			buf.WriteByte('\n')
		}
		if err := writeFile(fmt.Sprintf("agent/run_%s.jsonl", r.ID), buf.Bytes()); err != nil {
			return "", err
		}
	}

	// 5. attachments (including tech_assist/)
	attDir := filepath.Join(dataDir, "attachments", ticketID)
	if _, err := os.Stat(attDir); err == nil {
		_ = filepath.WalkDir(attDir, func(path string, d fs.DirEntry, err error) error {
			if path == filepath.Join(attDir, SymptomImagesDir) && err == nil && d.IsDir() {
				return fs.SkipDir
			}
			if err != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(attDir, path)
			raw, rerr := os.ReadFile(path)
			if rerr != nil {
				return nil
			}
			return writeFile(filepath.Join("attachments", rel), raw)
		})
	}

	return root + ".zip", nil
}
