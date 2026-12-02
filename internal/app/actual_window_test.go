package app

import (
	"reflect"
	"testing"

	"github.com/kogriv/replan/internal/domain"
)

func TestStatusAuditsByTaskMatchesTheFullScan(t *testing.T) {
	records := []domain.AuditRecord{
		{ID: "b-finish", Operation: "actual_add_status", TargetRef: domain.Ref{Kind: "task", ID: "task.b"}, OccurredAt: "2026-07-08T10:00:00Z", NewStatus: "accepted", StatusDate: "2026-07-08"},
		{ID: "a-start", Operation: "actual_add_status", TargetRef: domain.Ref{Kind: "task", ID: "task.a"}, OccurredAt: "2026-07-06T10:00:00+07:00", NewStatus: "in_progress", StatusDate: "2026-07-06"},
		{ID: "a-ready", Operation: "actual_add_status", TargetRef: domain.Ref{Kind: "task", ID: "task.a"}, OccurredAt: "2026-07-07T03:00:00Z", NewStatus: "review_ready", StatusDate: "2026-07-07"},
		{ID: "note", Operation: "evidence_add", TargetRef: domain.Ref{Kind: "task", ID: "task.a"}, OccurredAt: "2026-07-06T12:00:00Z"},
		{ID: "a-correct", Operation: "actual_correct_status", CorrectsRef: &domain.Ref{Kind: "audit_record", ID: "a-start"}, OccurredAt: "2026-07-09T10:00:00Z", StatusDate: "2026-07-05"},
	}
	grouped := statusAuditsByTask(records)
	full := EffectiveStatusAudits(records)
	seen := map[string]int{}
	for _, audit := range full {
		taskID := audit.TargetRef.ID
		index := seen[taskID]
		seen[taskID] = index + 1
		got := grouped[taskID]
		if index >= len(got) || got[index].ID != audit.ID || got[index].StatusDate != audit.StatusDate || got[index].NewStatus != audit.NewStatus {
			t.Fatalf("task %s index %d = %+v, want %+v", taskID, index, got, audit)
		}
	}
	if len(grouped["task.a"]) != 2 || grouped["task.a"][0].StatusDate != "2026-07-05" || len(grouped["task.b"]) != 1 || len(grouped["note"]) != 0 {
		t.Fatalf("grouped = %#v", grouped)
	}

	ws := domain.Workspace{Project: domain.Project{Timezone: "UTC"}, AuditRecords: records}
	direct := deriveTaskActualWindow(ws, "task.a", nil, false)
	indexed := deriveIndexedTaskActualWindow(ws, "task.a", nil, false, grouped, nil)
	if !reflect.DeepEqual(direct, indexed) {
		t.Fatalf("window direct=%+v indexed=%+v", direct, indexed)
	}
	other := deriveIndexedTaskActualWindow(ws, "task.b", nil, false, grouped, nil)
	if other.Start != "" || other.Finish == "" {
		t.Fatalf("task.b window = %+v", other)
	}
}
