package app_test

import (
	"context"
	"testing"

	"github.com/kogriv/replan/internal/app"
	"github.com/kogriv/replan/internal/storage/filestore"
)

func BenchmarkDashboardSelfPlan(b *testing.B) {
	store := filestore.New("../../examples/replan-self")
	service := app.NewReportService(store)
	req := app.DashboardReportRequest{ProjectPath: "../../examples/replan-self"}
	ctx := context.Background()
	if _, err := service.Dashboard(ctx, req); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := service.Dashboard(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}
