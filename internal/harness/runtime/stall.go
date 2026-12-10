package runtime

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"niuma/internal/harness/llm"
	"niuma/internal/harness/tool"
)

var bashSleepRe = regexp.MustCompile(`\bsleep\s+\d+`)

type stallDetector struct {
	enabled bool
	started time.Time
	maxWait time.Duration

	lastSearchKey    string
	sameSearchStreak int
	emptySearchCount int

	consecutiveErrors map[string]int
	sleepBashCount    int

	remindedRepeatSearch bool
	remindedEmptySearch  bool
	remindedToolError    map[string]bool
	remindedSleepBash    bool
	remindedMidpoint     bool
}

func newStallDetector(enabled bool, started time.Time, maxWait time.Duration) *stallDetector {
	return &stallDetector{
		enabled:           enabled,
		started:           started,
		maxWait:           maxWait,
		consecutiveErrors: make(map[string]int),
		remindedToolError: make(map[string]bool),
	}
}

func (d *stallDetector) observeBatch(calls []llm.ToolCall, results []tool.Result) string {
	if !d.enabled {
		return ""
	}
	var hints []string
	for i, tc := range calls {
		var tr tool.Result
		if i < len(results) {
			tr = results[i]
		}
		name := tc.Function.Name

		if tr.IsError {
			d.consecutiveErrors[name]++
			if d.consecutiveErrors[name] >= 3 && !d.remindedToolError[name] {
				d.remindedToolError[name] = true
				hints = append(hints, fmt.Sprintf("工具 %s 已连续失败 3 次，请停止重复尝试相同调用，改用其他工具或通过 request_info / request_tech_assist 补充材料。", name))
			}
		} else {
			d.consecutiveErrors[name] = 0
		}

		if name == "bash" && isSleepPollingBash(tc.Function.Arguments) {
			d.sleepBashCount++
			if d.sleepBashCount >= 2 && !d.remindedSleepBash {
				d.remindedSleepBash = true
				hints = append(hints, "检测到多次在 bash 中执行 sleep 等待/轮询。图片和关键帧识别请直接调用 ocr_parse，耗时命令直接执行等待返回，勿在 bash 中编写轮询等待脚本。")
			}
		}

		if isSearchTool(name) {
			key := name + ":" + canonicalArgs(tc.Function.Arguments)
			if key == d.lastSearchKey {
				d.sameSearchStreak++
			} else {
				d.lastSearchKey = key
				d.sameSearchStreak = 1
			}
			if d.sameSearchStreak >= 3 && !d.remindedRepeatSearch {
				d.remindedRepeatSearch = true
				hints = append(hints, "检测到连续重复相同参数的检索，请换用不同定位思路，或确认当前证据缺口后尽早调用 request_info / request_tech_assist。")
			}
			if isEmptySearchResult(tr) {
				d.emptySearchCount++
				if d.emptySearchCount >= 3 && !d.remindedEmptySearch {
					d.remindedEmptySearch = true
					hints = append(hints, "连续多次检索均无有效命中，请先核对产品、仓库或关键字是否找对，必要时用 request_info 向提问人确认入口或版本。")
				}
			} else {
				d.emptySearchCount = 0
			}
		}
	}

	if d.maxWait >= 2*time.Minute && !d.remindedMidpoint && time.Since(d.started) >= d.maxWait/2 {
		d.remindedMidpoint = true
		hints = append(hints, "时间预算提醒：本轮排查已用时超过一半。请核对是否还缺影响判断的现场信息或内部日志；如有可行动结论请尽早收束，否则立即通过 request_info / request_tech_assist 补证。")
	}

	if len(hints) == 0 {
		return ""
	}
	return "停滞检测提醒：\n- " + strings.Join(hints, "\n- ")
}

func isSearchTool(name string) bool {
	return name == "grep" || name == "kb_search" || name == "ticket_search"
}

func canonicalArgs(raw string) string {
	var v any
	if json.Unmarshal([]byte(raw), &v) == nil {
		if norm, err := json.Marshal(v); err == nil {
			return string(norm)
		}
	}
	return strings.TrimSpace(raw)
}

func isEmptySearchResult(tr tool.Result) bool {
	if tr.IsError {
		return true
	}
	trimmed := strings.TrimSpace(tr.Output)
	return trimmed == "" || trimmed == "[]" || trimmed == "null" || strings.Contains(trimmed, "no matches")
}

func isSleepPollingBash(rawArgs string) bool {
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal([]byte(rawArgs), &in) != nil {
		return false
	}
	return bashSleepRe.MatchString(in.Command)
}
