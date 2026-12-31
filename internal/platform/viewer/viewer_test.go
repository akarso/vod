package viewer_test

import (
	"context"
	"testing"

	"github.com/akarso/vod/internal/platform/viewer"
)

func TestWithFrom(t *testing.T) {
	if _, ok := viewer.From(context.Background()); ok {
		t.Fatal("principal in an empty context")
	}
	p := viewer.Principal{ID: "1", Email: "a@b.pl"}
	if got, ok := viewer.From(viewer.With(context.Background(), p)); !ok || got != p {
		t.Fatalf("From = %+v, %v", got, ok)
	}
}
