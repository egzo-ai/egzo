package store

import (
	"testing"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/push"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
)

func TestVAPIDKeysAreGeneratedOnceAndKept(t *testing.T) {
	s := open(t)
	if _, ok, err := s.VAPIDKeys(ctx); err != nil || ok {
		t.Fatalf("a new database has VAPID keys: %v %v", ok, err)
	}
	first, err := push.GenerateVAPID()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := s.EnsureVAPIDKeys(ctx, first)
	if err != nil || stored != first {
		t.Fatalf("stored = %+v %v, want %+v", stored, err, first)
	}
	second := push.Keys{Private: "another-private", Public: "another-public"}
	again, err := s.EnsureVAPIDKeys(ctx, second)
	if err != nil || again != first {
		t.Errorf("a second start replaced the keys: %+v %v", again, err)
	}
	got, ok, err := s.VAPIDKeys(ctx)
	if err != nil || !ok || got != first {
		t.Errorf("VAPIDKeys = %+v %v %v", got, ok, err)
	}
	if _, err := push.NewVAPID(got); err != nil {
		t.Errorf("the stored keys do not parse: %v", err)
	}
}

func TestPushSubscriptionsArePerUserAndEndpointAndGoneWithTheUser(t *testing.T) {
	s := open(t)
	admin, err := s.EnsureStarter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	alice := login(t, s, "alice")
	subA := PushSubscription{Endpoint: "https://push.example.net/a", UserID: alice.ID, P256dh: "p256dh-a", Auth: "auth-a"}
	subB := PushSubscription{Endpoint: "https://push.example.net/b", UserID: alice.ID, P256dh: "p256dh-b", Auth: "auth-b"}
	if err := s.SavePushSubscription(ctx, subA); err != nil {
		t.Fatal(err)
	}
	if err := s.SavePushSubscription(ctx, subB); err != nil {
		t.Fatal(err)
	}
	list, err := s.PushSubscriptionsOfUser(ctx, alice.ID)
	if err != nil || len(list) != 2 || list[0].Endpoint != subA.Endpoint || list[1].Endpoint != subB.Endpoint {
		t.Fatalf("alice's subscriptions = %+v %v", list, err)
	}
	if list, _ := s.PushSubscriptionsOfUser(ctx, admin.ID); len(list) != 0 {
		t.Errorf("admin has %+v", list)
	}
	// The same endpoint now belongs to admin (another person signed in on that browser).
	moved := subA
	moved.UserID = admin.ID
	moved.P256dh = "p256dh-new"
	if err := s.SavePushSubscription(ctx, moved); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.PushSubscriptionsOfUser(ctx, admin.ID); len(list) != 1 || list[0].P256dh != "p256dh-new" {
		t.Errorf("admin's moved subscription = %+v", list)
	}
	if list, _ := s.PushSubscriptionsOfUser(ctx, alice.ID); len(list) != 1 || list[0].Endpoint != subB.Endpoint {
		t.Errorf("alice keeps only her other browser: %+v", list)
	}
	if err := s.DeletePushSubscription(ctx, alice.ID, subB.Endpoint); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.PushSubscriptionsOfUser(ctx, alice.ID); len(list) != 0 {
		t.Errorf("alice's subscription was not removed: %+v", list)
	}
	// A push service reporting an endpoint gone removes it whoever it belonged to.
	if err := s.DeletePushSubscriptionByEndpoint(ctx, moved.Endpoint); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.PushSubscriptionsOfUser(ctx, admin.ID); len(list) != 0 {
		t.Errorf("the gone endpoint stayed: %+v", list)
	}
	// A disabled user has no subscriptions sent to them.
	if err := s.SavePushSubscription(ctx, subB); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SetDisabled(ctx, alice.ID, true); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.PushSubscriptionsOfUser(ctx, alice.ID); len(list) != 0 {
		t.Errorf("a disabled user's subscriptions = %+v", list)
	}
	// Deleting a user, which their audit entries otherwise stop, drops their subscriptions.
	bob := login(t, s, "bob")
	if err := s.SavePushSubscription(ctx, PushSubscription{Endpoint: "https://push.example.net/bob", UserID: bob.ID, P256dh: "p", Auth: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM audit WHERE user_id = ?`, bob.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, bob.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.PushSubscriptionsOfUser(ctx, bob.ID); len(list) != 0 {
		t.Errorf("a deleted user's subscriptions = %+v", list)
	}
}

func TestPushDevicesStoreIdsUserAgentsDeliveryHistoryAndCounts(t *testing.T) {
	s := open(t)
	alice, bob := login(t, s, "alice"), login(t, s, "bob")
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	if err := s.SavePushSubscription(ctx, PushSubscription{
		Endpoint: "https://push.example.net/a", UserID: alice.ID, P256dh: "p", Auth: "a",
		UserAgent: "Mozilla/5.0 (Linux; Android 14; Pixel 8) Chrome/131.0.0.0 Mobile Safari/537.36", CreatedAt: at,
	}); err != nil {
		t.Fatal(err)
	}
	subs, err := s.PushSubscriptionsOfUser(ctx, alice.ID)
	if err != nil || len(subs) != 1 {
		t.Fatalf("subscriptions = %+v %v", subs, err)
	}
	sub := subs[0]
	if sub.ID == "" || len(sub.ID) < 4 || sub.UserAgent == "" || !sub.CreatedAt.Equal(at) ||
		!sub.LastSuccessAt.IsZero() || !sub.LastFailureAt.IsZero() || sub.LastFailureStatus != 0 {
		t.Fatalf("stored subscription = %+v", sub)
	}
	got, err := s.PushSubscriptionOfUserByID(ctx, alice.ID, sub.ID)
	if err != nil || got.Endpoint != sub.Endpoint || got.ID != sub.ID {
		t.Errorf("by id = %+v %v", got, err)
	}
	if _, err := s.PushSubscriptionOfUserByID(ctx, bob.ID, sub.ID); err != ErrNotFound {
		t.Errorf("bob reading alice's device = %v", err)
	}
	if ok, err := s.DeletePushSubscriptionByID(ctx, bob.ID, sub.ID); err != nil || ok {
		t.Errorf("bob deleting alice's device = %v %v", ok, err)
	}
	if list, _ := s.PushSubscriptionsOfUser(ctx, alice.ID); len(list) != 1 {
		t.Error("bob's refused delete removed alice's device")
	}
	// Delivery history: last success, then a failure with its status.
	successAt := at.Add(time.Hour)
	if err := s.RecordPushDelivery(ctx, sub.ID, true, 201, successAt); err != nil {
		t.Fatal(err)
	}
	failAt := successAt.Add(time.Minute)
	if err := s.RecordPushDelivery(ctx, sub.ID, false, 503, failAt); err != nil {
		t.Fatal(err)
	}
	got, _ = s.PushSubscriptionOfUserByID(ctx, alice.ID, sub.ID)
	if !got.LastSuccessAt.Equal(successAt) || !got.LastFailureAt.Equal(failAt) || got.LastFailureStatus != 503 {
		t.Errorf("delivery history = %+v", got)
	}
	// Counts per user for the staff views.
	if err := s.SavePushSubscription(ctx, PushSubscription{Endpoint: "https://push.example.net/b", UserID: alice.ID, P256dh: "p", Auth: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SavePushSubscription(ctx, PushSubscription{Endpoint: "https://push.example.net/c", UserID: bob.ID, P256dh: "p", Auth: "a"}); err != nil {
		t.Fatal(err)
	}
	counts, err := s.PushSubscriptionCounts(ctx)
	if err != nil || counts[alice.ID] != 2 || counts[bob.ID] != 1 {
		t.Errorf("counts = %v %v", counts, err)
	}
	// A disabled user's devices are not counted for the staff views.
	if _, _, err := s.SetDisabled(ctx, bob.ID, true); err != nil {
		t.Fatal(err)
	}
	counts, err = s.PushSubscriptionCounts(ctx)
	if err != nil || counts[alice.ID] != 2 || counts[bob.ID] != 0 {
		t.Errorf("counts with a disabled user = %v %v", counts, err)
	}
	if _, _, err := s.SetDisabled(ctx, bob.ID, false); err != nil {
		t.Fatal(err)
	}
	// Re-subscribing the same user keeps the id and delivery history; another user taking the browser over resets them.
	same, err := s.PushSubscriptionOfUserByID(ctx, alice.ID, sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	same.P256dh = "p2"
	same.UserAgent = "new ua"
	if err := s.SavePushSubscription(ctx, same); err != nil {
		t.Fatal(err)
	}
	kept, _ := s.PushSubscriptionOfUserByID(ctx, alice.ID, sub.ID)
	if kept.P256dh != "p2" || kept.UserAgent != "new ua" || !kept.CreatedAt.Equal(at) || !kept.LastSuccessAt.Equal(successAt) || kept.LastFailureStatus != 503 {
		t.Errorf("same-user re-subscribe changed history: %+v", kept)
	}
	takeover := at.Add(2 * time.Hour)
	if err := s.SavePushSubscription(ctx, PushSubscription{Endpoint: same.Endpoint, UserID: bob.ID, P256dh: "p", Auth: "a", UserAgent: "bob ua", CreatedAt: takeover}); err != nil {
		t.Fatal(err)
	}
	owned, err := s.PushSubscriptionOfUserByID(ctx, bob.ID, sub.ID)
	if err != nil || owned.UserAgent != "bob ua" || !owned.CreatedAt.Equal(takeover) || !owned.LastSuccessAt.IsZero() || !owned.LastFailureAt.IsZero() || owned.LastFailureStatus != 0 {
		t.Errorf("takeover did not reset history: %+v %v", owned, err)
	}
	if _, err := s.PushSubscriptionOfUserByID(ctx, alice.ID, sub.ID); err != ErrNotFound {
		t.Error("the endpoint still belonged to alice")
	}
	// Delete by id removes only the signed-in user's own device.
	if ok, err := s.DeletePushSubscriptionByID(ctx, bob.ID, sub.ID); err != nil || !ok {
		t.Errorf("delete own = %v %v", ok, err)
	}
	if ok, _ := s.DeletePushSubscriptionByID(ctx, bob.ID, sub.ID); ok {
		t.Error("deleting a missing device reported success")
	}
}

func TestProjectApproversAreAdminsAndOwnersOnlyAndEnabled(t *testing.T) {
	s := open(t)
	admin, _ := s.EnsureStarter(ctx)
	web := registered(t, s, "web")
	if err := s.SetRole(ctx, web, admin.ID, rbac.Owner); err != nil {
		t.Fatal(err)
	}
	alice, bob, carol := login(t, s, "alice"), login(t, s, "bob"), login(t, s, "carol")
	dave := login(t, s, "dave")
	for user, role := range map[string]rbac.Role{
		alice.ID: rbac.Admin, bob.ID: rbac.Owner, carol.ID: rbac.User, dave.ID: rbac.Viewer,
	} {
		if err := s.SetRole(ctx, web, user, role); err != nil {
			t.Fatal(err)
		}
	}
	approvers, err := s.ProjectApprovers(ctx, web)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, u := range approvers {
		names[u.Username] = true
	}
	// registrar made the link code, so it owns the project too.
	if !names["admin"] || !names["alice"] || !names["bob"] || !names["registrar"] || names["carol"] || names["dave"] || len(names) != 4 {
		t.Errorf("approvers = %v", names)
	}
	if _, _, err := s.SetDisabled(ctx, alice.ID, true); err != nil {
		t.Fatal(err)
	}
	approvers, _ = s.ProjectApprovers(ctx, web)
	for _, u := range approvers {
		if u.ID == alice.ID {
			t.Error("a disabled admin is an approver")
		}
	}
	if approvers, err := s.ProjectApprovers(ctx, "p-missing"); err != nil || len(approvers) != 0 {
		t.Errorf("a missing project = %+v %v", approvers, err)
	}
}
