package hub

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/store"
)

func TestAUsedLinkCodeIsRememberedAsLongAsACodeLives(t *testing.T) {
	s, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	h, ctx := New(s, nil, FeedOptions{}), context.Background()
	maker, other, operator := store.User{ID: "u1"}, store.User{ID: "u2"}, store.User{ID: "u3", IsOperator: true}
	h.spend(store.Registration{ID: "p1", Owner: "u1", Code: "c1"})
	for _, user := range []store.User{maker, operator} {
		if project, err := h.LinkCodeProject(ctx, user, "c1"); err != nil || project != "p1" {
			t.Errorf("%s asking = %q, %v", user.ID, project, err)
		}
	}
	if project, err := h.LinkCodeProject(ctx, other, "c1"); !errors.Is(err, ErrNotFound) || project != "" {
		t.Errorf("somebody else asking = %q, %v", project, err)
	}

	used := h.spent["c1"]
	if left := time.Until(used.until); left <= 0 || left > store.LinkCodeLife {
		t.Errorf("remembered for %v", left)
	}
	used.until = time.Now()
	h.spent["c1"] = used
	if project, err := h.LinkCodeProject(ctx, maker, "c1"); !errors.Is(err, ErrNotFound) || project != "" {
		t.Errorf("a code used long ago = %q, %v", project, err)
	}
	if len(h.spent) != 0 {
		t.Errorf("still in memory: %v", h.spent)
	}
}
