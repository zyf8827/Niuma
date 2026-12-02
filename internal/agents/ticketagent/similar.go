package ticketagent

import (
	"context"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"niuma/internal/domain"
)

var historyWords = regexp.MustCompile(`[a-z0-9]+(?:[._-][a-z0-9]+)*|\p{Han}+`)
var historyVersion = regexp.MustCompile(`(?i)(?:版本\s*|version\s*|\bv)([0-9]+(?:\.[0-9]+)+)`)
var historyCode = regexp.MustCompile(`^(?:[a-z]+[-_]?\d+[a-z0-9]*|\d{3,}|\d+(?:\.\d+)+)$`)

func historyTerms(text string) map[string]bool {
	out := make(map[string]bool)
	for _, word := range historyWords.FindAllString(strings.ToLower(text), -1) {
		if word[0] < 128 {
			if len(word) > 1 {
				out[word] = true
			}
			continue
		}
		runes := []rune(word)
		for i := 1; i < len(runes); i++ {
			term := string(runes[i-1 : i+1])
			switch term {
			case "问题", "出现", "失败", "异常", "错误", "无法", "用户", "反馈":
			default:
				out[term] = true
			}
		}
	}
	return out
}

type similarTicket struct {
	ID         string   `json:"ticket_id"`
	Number     string   `json:"number"`
	Title      string   `json:"title"`
	Excerpt    string   `json:"matched_excerpt"`
	Features   []string `json:"matched_features"`
	Conclusion string   `json:"conclusion_excerpt,omitempty"`
	Affected   string   `json:"affected_version,omitempty"`
	Fixed      string   `json:"fixed_version,omitempty"`
	Revision   int64    `json:"target_revision"`
}

type historyCandidate struct {
	ticket   *domain.Ticket
	text     string
	features map[string]int
	score    float64
}

func (t *ticketSearchTool) similarResolved(ctx context.Context, query string, limit int) ([]similarTicket, error) {
	terms := historyTerms(query)
	out := make([]similarTicket, 0)
	if len(terms) == 0 {
		return out, nil
	}
	tickets, err := t.store.ListResolvedHistory(ctx, t.projectID, t.ticketID)
	if err != nil {
		return nil, err
	}
	var candidates []historyCandidate
	df := make(map[string]int)
	n := len(tickets)
	for _, item := range tickets {
		tk, text := item.Ticket, item.Symptom
		phenomenon := ""
		if tk.AIConclusion != nil {
			phenomenon = strings.TrimSpace(tk.AIConclusion.ProblemPhenomenon)
		}
		byTitle, byText := historyTerms(tk.Title), historyTerms(text+" "+phenomenon)
		if phenomenon != "" {
			text = phenomenon
		}
		features := make(map[string]int)
		for term := range terms {
			if byText[term] {
				features[term] = 2
			} else if byTitle[term] {
				features[term] = 1
			}
		}
		if len(features) == 0 {
			continue
		}
		if text == "" {
			text = tk.Title
		}
		for term := range features {
			df[term]++
		}
		candidates = append(candidates, historyCandidate{ticket: tk, text: text, features: features})
	}
	for i := range candidates {
		c := &candidates[i]
		keys := sortedFeatures(c.features)
		for _, term := range keys {
			c.score += float64(c.features[term]) * (1 + math.Log(float64(n+1)/float64(df[term]+1)))
			if historyCode.MatchString(term) {
				c.score += 8
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.score != b.score {
			return a.score > b.score
		}
		if a.ticket.ClosedAt != nil && b.ticket.ClosedAt != nil && !a.ticket.ClosedAt.Equal(*b.ticket.ClosedAt) {
			return a.ticket.ClosedAt.After(*b.ticket.ClosedAt)
		}
		if (a.ticket.ClosedAt == nil) != (b.ticket.ClosedAt == nil) {
			return a.ticket.ClosedAt != nil
		}
		return a.ticket.ID < b.ticket.ID
	})
	for _, c := range candidates[:min(len(candidates), limit)] {
		tk := c.ticket
		conclusion := tk.HumanConclusionMD
		if conclusion == "" && tk.AIConclusion != nil {
			conclusion = tk.AIConclusion.Summary
		}
		out = append(out, similarTicket{ID: tk.ID, Number: tk.Number, Title: tk.Title, Excerpt: historyExcerpt(c.text, 280), Features: sortedFeatures(c.features), Conclusion: historyExcerpt(conclusion, 320), Affected: tk.AffectedVersion, Fixed: tk.FixedVersion, Revision: tk.Revision})
	}
	return out, nil
}

func sortedFeatures(features map[string]int) []string {
	keys := make([]string, 0, len(features))
	for term := range features {
		keys = append(keys, term)
	}
	sort.Strings(keys)
	return keys
}

func hasMatchingHistoryEvidence(features []string, evidence []domain.Evidence) bool {
	hits := make(map[string]bool)
	for _, ev := range evidence {
		if ev.Type != "tech_assist" && ev.Type != "log" {
			continue
		}
		terms := historyTerms(ev.Excerpt)
		for _, term := range features {
			if terms[term] {
				hits[term] = true
				if historyCode.MatchString(term) {
					return true
				}
			}
		}
	}
	return len(hits) >= 2
}

func canReuseHistoryVersion(current, original *domain.Ticket, evidence []domain.Evidence) bool {
	currentVersion := strings.TrimSpace(current.AffectedVersion)
	affected, fixed := strings.TrimSpace(original.AffectedVersion), strings.TrimSpace(original.FixedVersion)
	if currentVersion == "" && affected != "" {
		needle := strings.ToLower(affected)
		for _, ev := range evidence {
			if ev.Type != "log" && ev.Type != "tech_assist" {
				continue
			}
			for _, term := range historyWords.FindAllString(strings.ToLower(ev.Excerpt), -1) {
				if term == needle {
					currentVersion = affected
					break
				}
			}
		}
	}
	if currentVersion == "" && affected == "" && fixed != "" {
		for _, ev := range evidence {
			if ev.Type != "log" && ev.Type != "tech_assist" {
				continue
			}
			for _, match := range historyVersion.FindAllStringSubmatch(ev.Excerpt, -1) {
				if currentVersion != "" && currentVersion != match[1] {
					return false
				}
				currentVersion = match[1]
			}
		}
	}
	if affected != "" && !strings.EqualFold(currentVersion, affected) {
		return false
	}
	if fixed != "" {
		order, ok := compareNumericVersions(currentVersion, fixed)
		if ok {
			return order < 0
		}
		return currentVersion != "" && affected != "" && !strings.EqualFold(currentVersion, fixed)
	}
	return true
}

func compareNumericVersions(a, b string) (int, bool) {
	a, b = strings.TrimPrefix(strings.ToLower(a), "v"), strings.TrimPrefix(strings.ToLower(b), "v")
	left, right := strings.Split(a, "."), strings.Split(b, ".")
	order := 0
	for i := 0; i < max(len(left), len(right)); i++ {
		x, y := "0", "0"
		if i < len(left) {
			x = left[i]
		}
		if i < len(right) {
			y = right[i]
		}
		n, xe := strconv.ParseUint(x, 10, 32)
		m, ye := strconv.ParseUint(y, 10, 32)
		if xe != nil || ye != nil {
			return 0, false
		}
		if order == 0 && n != m {
			if n < m {
				order = -1
			} else {
				order = 1
			}
		}
	}
	return order, true
}
