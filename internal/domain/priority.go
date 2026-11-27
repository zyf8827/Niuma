package domain

import "strings"

const (
	PriorityP1 = "P1"
	PriorityP2 = "P2"
	PriorityP3 = "P3"
	PriorityP4 = "P4"
)

// PriorityStandard is the only priority scale. Agents and the Web form use the same wording.
const PriorityStandard = "P1 生产不可用，或错误正在扩散；P2 核心功能受损，但有临时绕过办法；P3 个别功能异常，主流程还能用；P4 体验、咨询或可排期的改进。拿不准用 P3。"

// NormalizePriority maps free text onto P1–P4. Empty and unknown values become P3.
func NormalizePriority(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "p1", "1", "urgent", "critical", "highest", "sev1", "紧急":
		return PriorityP1
	case "p2", "2", "high", "sev2", "高":
		return PriorityP2
	case "p3", "3", "medium", "normal", "mid", "moderate", "sev3", "中":
		return PriorityP3
	case "p4", "4", "low", "minor", "sev4", "低":
		return PriorityP4
	case "":
		return PriorityP3
	default:
		return PriorityP3
	}
}
