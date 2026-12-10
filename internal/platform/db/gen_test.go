package db_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/akarso/vod/internal/platform/db/gen"
	"github.com/akarso/vod/internal/platform/db/testdb"
)

func TestGenerated_MarkProcessedReportsDuplicate(t *testing.T) {
	ctx := context.Background()
	pool := testdb.New(t)
	q := gen.New(pool)
	id := uuid.New()
	n, err := q.MarkProcessed(ctx, gen.MarkProcessedParams{EventID: id, Handler: "h"})
	if err != nil || n != 1 {
		t.Fatalf("first: n=%d err=%v", n, err)
	}
	n, err = q.MarkProcessed(ctx, gen.MarkProcessedParams{EventID: id, Handler: "h"})
	if err != nil || n != 0 {
		t.Fatalf("second: n=%d err=%v, want 0 rows", n, err)
	}
}
