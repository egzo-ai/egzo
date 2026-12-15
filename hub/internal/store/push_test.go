package store

import (
	"testing"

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
	// Deleting a user drops their subscriptions.
	bob := login(t, s, "bob")
	if err := s.SavePushSubscription(ctx, PushSubscription{Endpoint: "https://push.example.net/bob", UserID: bob.ID, P256dh: "p", Auth: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, bob.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.PushSubscriptionsOfUser(ctx, bob.ID); len(list) != 0 {
		t.Errorf("a deleted user's subscriptions = %+v", list)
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
