package domain

import (
	"cmp"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ProjectVersionReviewStatus is where the review of one project version stands.
type ProjectVersionReviewStatus string

const (
	// ProjectVersionReviewPending waits for the reviews ahead of it in the same project.
	ProjectVersionReviewPending   ProjectVersionReviewStatus = "pending"
	ProjectVersionReviewRunning   ProjectVersionReviewStatus = "running"
	ProjectVersionReviewCompleted ProjectVersionReviewStatus = "completed"
	ProjectVersionReviewFailed    ProjectVersionReviewStatus = "failed"
	// ProjectVersionReviewSkipped is a version that has nothing to review: a first version, which has no
	// previous one to compare with, or one whose repositories did not change.
	ProjectVersionReviewSkipped ProjectVersionReviewStatus = "skipped"
)

// InFlight reports whether the review still waits for its result.
func (s ProjectVersionReviewStatus) InFlight() bool {
	return s == ProjectVersionReviewPending || s == ProjectVersionReviewRunning
}

// ProjectVersionRepo is one repository's place in a version: the ref the administrator picked, the commit it
// resolved to and, when the previous version held the repository too, the commit that version had.
type ProjectVersionRepo struct {
	RepoID      string `json:"repo_id"`
	RepoName    string `json:"repo_name"`
	Ref         string `json:"ref"`
	Commit      string `json:"commit"`
	FromCommit  string `json:"from_commit,omitempty"`
	CommitCount int    `json:"commit_count"`
}

// What a review item names: a knowledge entry by its path, or a role's memory by its role.
const (
	ProjectVersionTargetKB     = "kb"
	ProjectVersionTargetMemory = "memory"
)

// What a review concluded about one entry.
const (
	ProjectVersionVerdictUpdated   = "updated"
	ProjectVersionVerdictUnchanged = "unchanged"
	// ProjectVersionVerdictNeedsHuman marks content the review found stale but must not rewrite itself:
	// memory rules a human pinned, or a change that needs the business to confirm.
	ProjectVersionVerdictNeedsHuman = "needs_human"
)

// ProjectVersionReviewItem is the verdict on one knowledge entry or one role's memory.
type ProjectVersionReviewItem struct {
	Kind     string   `json:"kind"`    // kb | memory
	Target   string   `json:"target"`  // knowledge entry path, or memory role
	Verdict  string   `json:"verdict"` // updated | unchanged | needs_human
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence,omitempty"` // commit hashes and other checkable references
	Ref      string   `json:"ref,omitempty"`      // git commit of the write, when the entry was updated
}

// ProjectVersion is one product version of a project, with the review of the changes it brought.
type ProjectVersion struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Version   string `json:"version"`
	// IsCurrent says the repositories of the project follow this version: the default branch of a repository
	// it lists is the ref the version holds for it. A project has one current version as soon as it has any.
	IsCurrent    bool                       `json:"is_current"`
	RepoRefs     []ProjectVersionRepo       `json:"repo_refs"`
	ReviewStatus ProjectVersionReviewStatus `json:"review_status"`
	ReviewRunID  string                     `json:"review_run_id,omitempty"`
	ReviewError  string                     `json:"review_error,omitempty"`
	Summary      string                     `json:"summary,omitempty"`
	ReviewItems  []ProjectVersionReviewItem `json:"review_items"`
	ReviewedAt   *time.Time                 `json:"reviewed_at,omitempty"`
	CreatedBy    string                     `json:"created_by"`
	CreatedAt    time.Time                  `json:"created_at"`
}

// CurrentProjectVersion is the version of versions that the repositories follow, or nil when there is none.
func CurrentProjectVersion(versions []*ProjectVersion) *ProjectVersion {
	for _, v := range versions {
		if v.IsCurrent {
			return v
		}
	}
	return nil
}

// ErrInvalidVersion is returned for a version number that cannot be ordered against another one.
var ErrInvalidVersion = errors.New("invalid version number")

// versionSegment is one dot-separated part of a version number: a number, then whatever follows it.
type versionSegment struct {
	number uint64
	suffix string
}

// CompareVersion orders two dotted version numbers such as 2.5, v2.5.1 or 2.5.10. A leading v is ignored and
// segments compare as numbers, so a version comes before one that continues it (2.5 < 2.5.1). What follows
// the digits of a segment, the -beta of 2.5.1-beta, compares as text and ranks below the bare segment, as a
// pre-release does. It returns -1, 0 or 1, and an error for a number it cannot order.
func CompareVersion(a, b string) (int, error) {
	left, err := parseVersion(a)
	if err != nil {
		return 0, err
	}
	right, err := parseVersion(b)
	if err != nil {
		return 0, err
	}
	for i := 0; i < len(left) || i < len(right); i++ {
		var l, r versionSegment
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		if c := cmp.Compare(l.number, r.number); c != 0 {
			return c, nil
		}
		if c := compareSegmentSuffix(l.suffix, r.suffix); c != 0 {
			return c, nil
		}
	}
	return 0, nil
}

// compareSegmentSuffix orders what follows a segment's digits. A segment without anything after its digits
// is a later state than one with a suffix, so 2.5.1 follows 2.5.1-beta.
func compareSegmentSuffix(a, b string) int {
	switch {
	case a == b:
		return 0
	case a == "":
		return 1
	case b == "":
		return -1
	default:
		return strings.Compare(a, b)
	}
}

func parseVersion(version string) ([]versionSegment, error) {
	text := strings.ToLower(strings.TrimSpace(version))
	text = strings.TrimPrefix(text, "v")
	if text == "" || len(text) > 64 {
		return nil, fmt.Errorf("%w: %q", ErrInvalidVersion, version)
	}
	parts := strings.Split(text, ".")
	segments := make([]versionSegment, 0, len(parts))
	for _, part := range parts {
		digits := 0
		for digits < len(part) && part[digits] >= '0' && part[digits] <= '9' {
			digits++
		}
		// Eighteen digits still fit whatever leading zeros the administrator typed.
		if digits == 0 || digits > 18 {
			return nil, fmt.Errorf("%w: %q", ErrInvalidVersion, version)
		}
		suffix := part[digits:]
		if strings.ContainsFunc(suffix, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '+' || r == '_')
		}) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidVersion, version)
		}
		number, err := strconv.ParseUint(part[:digits], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: %q", ErrInvalidVersion, version)
		}
		segments = append(segments, versionSegment{number: number, suffix: suffix})
	}
	return segments, nil
}

// ValidateVersion reports whether version is in the dotted form CompareVersion orders.
func ValidateVersion(version string) error {
	_, err := parseVersion(version)
	return err
}
