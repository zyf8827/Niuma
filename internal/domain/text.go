package domain

import (
	"slices"
	"strings"
)

var escapedTextReplacer = strings.NewReplacer(
	"\\r\\n", "\n",
	"\\n", "\n",
	"\\t", "\t",
)

// NormalizeModelText normalizes real CRLF/CR line endings and converts double-escaped
// newline/tab sequences (such as literal "\n", "\r\n", "\t" produced by some LLMs)
// into actual whitespace, while preserving Windows drive paths and UNC paths.
func NormalizeModelText(raw string) string {
	if !strings.ContainsAny(raw, "\\\r") {
		return raw
	}
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	if !strings.Contains(s, "\\") {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		if isASCIISpace(s[i]) {
			b.WriteByte(s[i])
			i++
			continue
		}
		start := i
		for i < len(s) && !isASCIISpace(s[i]) {
			i++
		}
		tok := s[start:i]
		if !strings.Contains(tok, "\\") || isWindowsOrUNCPathToken(tok) {
			b.WriteString(tok)
			continue
		}
		_, _ = escapedTextReplacer.WriteString(&b, tok)
	}
	return b.String()
}

func isASCIISpace(c byte) bool {
	return c == ' ' || c == '\n' || c == '\t' || c == '\r'
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isASCIIAlnum(c byte) bool {
	return isASCIILetter(c) || (c >= '0' && c <= '9')
}

func isWindowsOrUNCPathToken(tok string) bool {
	trimmed := strings.TrimLeft(tok, "([{\"'`")
	if len(trimmed) >= 4 && trimmed[0] == '\\' && trimmed[1] == '\\' && isASCIIAlnum(trimmed[2]) {
		if strings.IndexByte(trimmed[2:], '\\') > 0 {
			return true
		}
	}
	for i := 0; i+2 < len(tok); i++ {
		if isASCIILetter(tok[i]) && tok[i+1] == ':' && tok[i+2] == '\\' {
			if i == 0 || !isASCIIAlnum(tok[i-1]) {
				return true
			}
		}
	}
	return false
}

// NormalizeConclusion normalizes all user- and engineer-facing text fields in c in place.
func NormalizeConclusion(c *Conclusion) {
	if c == nil {
		return
	}
	c.ProblemPhenomenon = NormalizeModelText(c.ProblemPhenomenon)
	c.Summary = NormalizeModelText(c.Summary)
	c.RootCause = NormalizeModelText(c.RootCause)
	c.SolutionTech = NormalizeModelText(c.SolutionTech)
	c.UserAdvice = NormalizeModelText(c.UserAdvice)
	c.AffectedScope = NormalizeModelText(c.AffectedScope)
	for i := range c.VerifiedFacts {
		c.VerifiedFacts[i] = NormalizeModelText(c.VerifiedFacts[i])
	}
	for i := range c.UnverifiedGaps {
		c.UnverifiedGaps[i] = NormalizeModelText(c.UnverifiedGaps[i])
	}
	for i := range c.Evidence {
		c.Evidence[i].Excerpt = NormalizeModelText(c.Evidence[i].Excerpt)
	}
}

// CloneNormalizedTicket returns a copy of tk with normalized display text fields,
// without mutating the original Ticket or its AIConclusion slices.
func CloneNormalizedTicket(tk *Ticket) *Ticket {
	if tk == nil {
		return nil
	}
	cp := *tk
	cp.Title = NormalizeModelText(cp.Title)
	cp.Summary = NormalizeModelText(cp.Summary)
	cp.HumanConclusionMD = NormalizeModelText(cp.HumanConclusionMD)
	cp.TechAssistPrompt = NormalizeModelText(cp.TechAssistPrompt)
	if tk.AIConclusion != nil {
		c := *tk.AIConclusion
		c.VerifiedFacts = slices.Clone(c.VerifiedFacts)
		c.UnverifiedGaps = slices.Clone(c.UnverifiedGaps)
		c.Evidence = slices.Clone(c.Evidence)
		NormalizeConclusion(&c)
		cp.AIConclusion = &c
	}
	return &cp
}
