package builtin

import (
	"testing"
)

func TestKB_WriteSearchRollback(t *testing.T) {
	svc := NewService(t.TempDir())

	doc1 := `---
id: kb_1
type: faq
title: 订单导出超过一万条提示系统繁忙
tags: [订单, 导出, OOM]
status: active
confidence: high
sources: [ERP-2]
---
## 现象
批量导出 1 万条以上订单时页面提示系统繁忙。
## 建议
请按 3 天以内分批导出。
`
	sha1, err := svc.Write("ERP", "faq/order-export-limit.md", doc1, "curator", "learn from ERP-2")
	if err != nil || sha1 == "" {
		t.Fatalf("Write failed: sha=%q err=%v", sha1, err)
	}

	results, err := svc.Search("ERP", "订单导出系统繁忙", 5, false)
	if err != nil || len(results) != 1 || results[0].Path != "faq/order-export-limit.md" {
		t.Fatalf("unexpected search results: %+v err=%v", results, err)
	}

	// Update & rollback
	doc2 := doc1 + "\n## 补充\n已修复于 v2.4.1\n"
	sha2, err := svc.Write("ERP", "faq/order-export-limit.md", doc2, "human:dev1", "add fixed version")
	if err != nil || sha2 == sha1 {
		t.Fatalf("second write failed: sha2=%q err=%v", sha2, err)
	}

	sha3, err := svc.Rollback("ERP", sha2, "human:admin")
	if err != nil || sha3 == "" {
		t.Fatalf("rollback failed: %v", err)
	}
	raw, _, err := svc.Read("ERP", "faq/order-export-limit.md")
	if err != nil || raw != doc1 {
		t.Fatalf("expected content rolled back to doc1, got %q err=%v", raw, err)
	}

	// Path traversal blocked
	if _, _, err := svc.Read("ERP", "../secret.md"); err == nil {
		t.Fatalf("expected path traversal error")
	}
}
