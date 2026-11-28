package media

import (
	"slices"
	"strings"
	"testing"
)

func TestPlanAudioSegments_TruncatesLongAudio(t *testing.T) {
	// 18-minute audio (1080s) -> truncated to 10 minutes (600s) -> 4 segments (180, 180, 180, 60)
	plan := PlanAudioSegments(1080, 10, 180)
	if !plan.Truncated || plan.EffectiveSec != 600 || len(plan.Segments) != 4 {
		t.Fatalf("unexpected audio plan: %+v", plan)
	}
	if plan.Segments[3].StartSec != 540 || plan.Segments[3].DurationSec != 60 {
		t.Fatalf("unexpected last segment: %+v", plan.Segments[3])
	}

	// Short 2-minute audio -> not truncated, 1 segment
	short := PlanAudioSegments(120, 10, 180)
	if short.Truncated || len(short.Segments) != 1 || short.Segments[0].DurationSec != 120 {
		t.Fatalf("unexpected short audio plan: %+v", short)
	}
}

func TestPlanAudioSegments_ZeroValuesUseDefaults(t *testing.T) {
	plan := PlanAudioSegments(1080, 0, 0)
	if !plan.Truncated || plan.EffectiveSec != 600 || len(plan.Segments) != 4 {
		t.Fatalf("zero values should fall back to 10 minutes / 180 seconds: %+v", plan)
	}
}

func TestVideoKeyframeArgs(t *testing.T) {
	// Zero values fall back to a 0.15 threshold, a 2 second interval and 16 frames.
	args := BuildSceneKeyframeArgs("/tmp/v.mp4", "/tmp/f_%03d.jpg", 0, 0, 0)
	if !slices.Contains(args, "16") {
		t.Fatalf("expected max keyframes 16 in %v", args)
	}
	hasSelect := false
	for _, a := range args {
		if strings.Contains(a, "gt(scene,0.15)") && strings.Contains(a, "gte(t-prev_selected_t,2)") {
			hasSelect = true
		}
	}
	if !hasSelect {
		t.Fatalf("expected combined scene + fallback filter in %v", args)
	}
}

func TestMediaVectorIndex_ProjectIsolatedSimilarity(t *testing.T) {
	idx := NewMediaVectorIndex()
	idx.Upsert(MediaRecord{ProjectID: "p1", TicketID: "t1", TicketNumber: "ERP-1", FileID: "f1", Caption: "打印机红灯", Vector: []float32{1, 0, 0}})
	idx.Upsert(MediaRecord{ProjectID: "p1", TicketID: "t2", TicketNumber: "ERP-2", FileID: "f2", Caption: "登录页500", Vector: []float32{0, 1, 0}})
	idx.Upsert(MediaRecord{ProjectID: "p2", TicketID: "t3", TicketNumber: "CRM-1", FileID: "f3", Caption: "跨项目同图", Vector: []float32{1, 0, 0}})

	hits := idx.SearchSimilar("p1", []float32{0.98, 0.05, 0}, 5)
	if len(hits) != 2 || hits[0].TicketNumber != "ERP-1" {
		t.Fatalf("expected ERP-1 top hit strictly within p1, got %+v", hits)
	}
}
