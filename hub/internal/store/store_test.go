package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/rbac"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

var ctx = context.Background()

const issuer = "https://idp.example.com"

// login signs in at the test issuer as sub, with a profile named after it.
func login(t *testing.T, s *Store, sub string) User {
	t.Helper()
	u, _, _, _, err := s.LoginIdentity(ctx, issuer, sub, Profile{Email: sub + "@example.com", Name: sub, PreferredUsername: sub}, invited(t, s))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// invited is a code that lets one new person in, with nothing else.
func invited(t *testing.T, s *Store) string {
	t.Helper()
	admin, err := s.EnsureStarter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, code, err := s.CreateInvite(ctx, Invite{CreatedBy: admin.ID}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func count(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestADatabaseOfAnotherVersionIsRefusedAndANewOneIsMade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.db.Exec(`PRAGMA user_version = 0`)
	s.Close()
	if _, err := Open(path); !errors.Is(err, ErrOldSchema) || !strings.Contains(err.Error(), "remove "+path) {
		t.Errorf("an old database: %v", err)
	}
	if _, err := Open(filepath.Join(t.TempDir(), "new.db")); err != nil {
		t.Errorf("a new database: %v", err)
	}
}

func TestADatabaseOfANewerHubIsRefusedUntouchedAndSaysToUpgradeTheHub(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Open(path)
	if !errors.Is(err, ErrNewerSchema) || !strings.Contains(err.Error(), "upgrade the hub") || strings.Contains(err.Error(), "remove") {
		t.Errorf("a newer database: %v", err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the refused database was changed (%v)", err)
	}
}

func TestOpeningADatabaseFromBeforeMessageArchivesArchivesPastReplies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO projects (id, key, name, state, created_at) VALUES ('p', 'key', 'web', 'approved', 1)`); err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct {
		id, from, to, kind, text, re, outcome string
		at                                    int64
	}{
		{"m1", "user:u1", "agent:a", "request", "fix it", "", "", 1000},
		{"m2", "agent:a", "user:u1", "update", "working", "m1", "", 1500},
		{"m3", "agent:a", "user:u1", "resolution", "done", "m1", "done", 2000},
		{"m4", "user:u1", "agent:a", "request", "another", "", "", 2100},
		{"m5", "operator", "user:u1", "resolution", "agent a was removed", "m4", "failed", 2200},
		{"m6", "user:u1", "agent:a", "resolution", "answer", "m1", "done", 2300},
	} {
		if _, err := s.db.Exec(`INSERT INTO messages (id, project, at, sender, recipient, kind, subject, text, re, choices, outcome)
			VALUES (?, 'p', ?, ?, ?, ?, 'subject', ?, ?, '', ?)`, m.id, m.at, m.from, m.to, m.kind, m.text, m.re, m.outcome); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`DROP TABLE message_archives`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	open, err := s.InboxReplies(ctx, "user:u1", false, 10)
	if err != nil || len(open) != 0 {
		t.Errorf("past replies opened in the inbox: %+v %v", open, err)
	}
	archived, err := s.InboxReplies(ctx, "user:u1", true, 10)
	if err != nil || len(archived) != 3 {
		t.Fatalf("archived replies = %+v %v", archived, err)
	}
	for _, m := range archived {
		if m.ArchivedAt.IsZero() {
			t.Errorf("past reply %s has no archived time", m.ID)
		}
		if m.ID == "m5" && m.AgentAddress != "agent:a" {
			t.Errorf("operator failure reply's agent = %q", m.AgentAddress)
		}
	}
}

func TestANewIdentityMakesAUserWithNoAccessAndAReturningOneFindsThem(t *testing.T) {
	s := open(t)
	u, identity, _, created, err := s.LoginIdentity(ctx, issuer, "s1", Profile{Email: "alex@corp.com", Name: "Alex", PreferredUsername: "alex@corp.com"}, invited(t, s))
	if err != nil || !created || u.IsOperator || u.Username != "alex" || identity == "" {
		t.Fatalf("first sign-in: %+v %q created=%v %v", u, identity, created, err)
	}
	again, identity2, _, created, _ := s.LoginIdentity(ctx, issuer, "s1", Profile{Email: "alex@new.com", Name: "Alex B", PreferredUsername: "alexb"}, "")
	if created || again.ID != u.ID || identity2 != identity {
		t.Fatalf("a returning sign-in made %+v (created=%v)", again, created)
	}
	if again.Username != "alex" || again.Email != "alex@new.com" || again.Name != "Alex B" {
		t.Errorf("the username follows the provider, or the snapshot was not refreshed: %+v", again)
	}
	if other := login(t, s, "s2"); other.ID == u.ID {
		t.Error("another subject found the same user")
	}
	if u3, _, _, created, _ := s.LoginIdentity(ctx, "https://other.example.com", "s1", Profile{}, invited(t, s)); !created || u3.ID == u.ID {
		t.Error("the same subject at another issuer found the same user")
	}
}

func TestNothingIsMatchedByEmail(t *testing.T) {
	s := open(t)
	a, _, _, _, _ := s.LoginIdentity(ctx, issuer, "a", Profile{Email: "same@corp.com", EmailVerified: true}, invited(t, s))
	b, _, _, created, _ := s.LoginIdentity(ctx, issuer, "b", Profile{Email: "same@corp.com", EmailVerified: true}, invited(t, s))
	if !created || a.ID == b.ID || b.Username != "same-2" {
		t.Errorf("two subjects with one email: %+v %+v", a, b)
	}
}

func TestADisabledUserIsRefusedAndNoNewUserIsMadeNorAnythingRefreshed(t *testing.T) {
	s := open(t)
	u := login(t, s, "bob")
	if _, _, err := s.SetDisabled(ctx, u.ID, true); err != nil {
		t.Fatal(err)
	}
	users, identities := count(t, s, "users"), count(t, s, "user_identities")
	_, _, _, _, err := s.LoginIdentity(ctx, issuer, "bob", Profile{Email: "changed@example.com"}, "")
	if !errors.Is(err, ErrDisabled) {
		t.Fatalf("a disabled user signed in: %v", err)
	}
	if count(t, s, "users") != users || count(t, s, "user_identities") != identities {
		t.Error("a disabled user's sign-in made a row")
	}
	if got, _ := s.User(ctx, u.ID); got.Email != "bob@example.com" {
		t.Errorf("a refused sign-in refreshed the snapshot: %+v", got)
	}
}

func TestTheStarterAccountIsMadeAndRepaired(t *testing.T) {
	s := open(t)
	admin, err := s.EnsureStarter(ctx)
	if err != nil || admin.Username != "admin" || !admin.IsOperator || admin.Disabled() {
		t.Fatalf("starter = %+v, %v", admin, err)
	}
	other := login(t, s, "root")
	s.SetOperator(ctx, other.ID, true)
	s.SetOperator(ctx, admin.ID, false)
	again, _ := s.EnsureStarter(ctx)
	if again.ID != admin.ID || !again.IsOperator {
		t.Errorf("the starter account was not repaired: %+v", again)
	}
	if count(t, s, "users") != 2 {
		t.Error("the starter account was made twice")
	}
	if u := login(t, s, "admin"); u.Username != "admin-2" {
		t.Errorf("a provider's admin got %q", u.Username)
	}
}

func TestOperatorsAreMadeAndUnmadeAndTheLastOneCannotBe(t *testing.T) {
	s := open(t)
	a, _ := s.EnsureStarter(ctx)
	b := login(t, s, "b")
	if _, err := s.SetOperator(ctx, a.ID, false); !errors.Is(err, ErrLastOperator) {
		t.Fatalf("demoting the last operator: %v", err)
	}
	if changed, err := s.SetOperator(ctx, b.ID, true); err != nil || !changed {
		t.Fatalf("making b an operator: changed=%v %v", changed, err)
	}
	if changed, err := s.SetOperator(ctx, b.ID, true); err != nil || changed {
		t.Errorf("making b an operator twice: changed=%v %v", changed, err)
	}
	if changed, err := s.SetOperator(ctx, a.ID, false); err != nil || !changed {
		t.Fatalf("demoting a while b is one: changed=%v %v", changed, err)
	}
	if _, err := s.SetOperator(ctx, b.ID, false); !errors.Is(err, ErrLastOperator) {
		t.Errorf("demoting the last operator, now b: %v", err)
	}
	if _, err := s.SetOperator(ctx, "uGHOST", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("a user that does not exist: %v", err)
	}
	c := login(t, s, "c")
	s.SetDisabled(ctx, c.ID, true)
	if _, err := s.SetOperator(ctx, c.ID, true); !errors.Is(err, ErrDisabled) {
		t.Errorf("a disabled user was made an operator: %v", err)
	}
}

func TestDisablingEndsTheSessionsAndNeverAppliesToAnOperator(t *testing.T) {
	s := open(t)
	op, _ := s.EnsureStarter(ctx)
	u := login(t, s, "u")
	s.SetRole(ctx, registered(t, s, "web"), u.ID, rbac.User)
	token, _ := s.NewSession(ctx, u.ID, MethodIdentity, "", time.Hour)
	changed, ended, err := s.SetDisabled(ctx, u.ID, true)
	if err != nil || !changed || len(ended) != 1 || ended[0] != HashToken(token) {
		t.Fatalf("disable: changed=%v ended=%v %v", changed, ended, err)
	}
	if _, err := s.SessionUser(ctx, token); err == nil {
		t.Error("the session survived")
	}
	if got, _ := s.User(ctx, u.ID); !got.Disabled() {
		t.Error("not disabled")
	}
	if grants, _ := s.GrantsOf(ctx, u.ID); len(grants) != 1 {
		t.Error("the grants did not stay, dormant")
	}
	if changed, _, _ := s.SetDisabled(ctx, u.ID, true); changed {
		t.Error("disabling twice changed something")
	}
	if changed, _, err := s.SetDisabled(ctx, u.ID, false); err != nil || !changed {
		t.Errorf("enable: %v %v", changed, err)
	}
	if _, _, err := s.SetDisabled(ctx, op.ID, true); !errors.Is(err, ErrOperator) {
		t.Errorf("disabling an operator: %v", err)
	}
}

func TestUsersComeBackInTheOrderTheyWereMade(t *testing.T) {
	s := open(t)
	admin, err := s.EnsureStarter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{admin.ID}
	for i := 0; i < 12; i++ { // within the same second, whatever their ids sort like
		want = append(want, login(t, s, string(rune('a'+i))).ID)
	}
	users, err := s.Users(ctx)
	if err != nil || len(users) != len(want) {
		t.Fatalf("users = %d, %v", len(users), err)
	}
	for i, u := range users {
		if u.ID != want[i] {
			t.Fatalf("user %d is %s, want %s", i, u.ID, want[i])
		}
	}
}

func TestLinkingAddsAnIdentityAndNeverMovesOne(t *testing.T) {
	s := open(t)
	admin, _ := s.EnsureStarter(ctx)
	alice := login(t, s, "alice")
	if _, err := s.LinkIdentity(ctx, admin.ID, issuer, "alice", Profile{}); err == nil {
		t.Fatal("alice's identity moved to admin")
	} else if taken := (*IdentityTakenError)(nil); !errors.As(err, &taken) || taken.Username != "alice" {
		t.Fatalf("the refusal does not name the owner: %v", err)
	}
	s.SetDisabled(ctx, alice.ID, true)
	if _, err := s.LinkIdentity(ctx, admin.ID, issuer, "alice", Profile{}); err == nil {
		t.Fatal("a disabled user's identity moved by a link")
	}
	identity, err := s.LinkIdentity(ctx, admin.ID, issuer, "admin-sub", Profile{Email: "admin@corp.com"})
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.LinkIdentity(ctx, admin.ID, issuer, "admin-sub", Profile{}); err != nil || again.ID != identity.ID {
		t.Errorf("linking the same identity twice: %+v %v", again, err)
	}
	if _, err := s.LinkIdentity(ctx, admin.ID, issuer, "admin-second", Profile{}); !errors.Is(err, ErrIssuerLinked) {
		t.Errorf("a second identity at one issuer: %v", err)
	}
	if _, err := s.LinkIdentity(ctx, admin.ID, "https://next.example.com", "admin-next", Profile{}); err != nil {
		t.Errorf("an identity at another issuer: %v", err)
	}
	u, _, _, created, _ := s.LoginIdentity(ctx, issuer, "admin-sub", Profile{}, "")
	if created || u.ID != admin.ID {
		t.Errorf("the linked identity signs in as %+v", u)
	}
}

func TestUnlinkingEndsItsSessionsAndKeepsAWayIn(t *testing.T) {
	s := open(t)
	admin, _ := s.EnsureStarter(ctx)
	s.SetPassword(ctx, admin.ID, "hash")
	identity, _ := s.LinkIdentity(ctx, admin.ID, issuer, "admin-sub", Profile{})
	old, _ := s.LinkIdentity(ctx, admin.ID, "https://old.example.com", "admin-old", Profile{})
	token, _ := s.NewSession(ctx, admin.ID, MethodIdentity, identity.ID, time.Hour)
	password, _ := s.NewSession(ctx, admin.ID, MethodPassword, "", time.Hour)

	// with local login off, the password is no way in: the identity at the configured issuer is the last one
	if _, _, err := s.UnlinkIdentity(ctx, admin.ID, identity.ID, issuer, false); !errors.Is(err, ErrLastWayIn) {
		t.Fatalf("unlinking the last way in: %v", err)
	}
	if _, _, err := s.UnlinkIdentity(ctx, admin.ID, old.ID, issuer, false); err != nil {
		t.Errorf("an identity of a former issuer is never the last way in: %v", err)
	}
	_, ended, err := s.UnlinkIdentity(ctx, admin.ID, identity.ID, issuer, true)
	if err != nil || len(ended) != 1 || ended[0] != HashToken(token) {
		t.Fatalf("unlink with a password left: ended=%v %v", ended, err)
	}
	if _, err := s.SessionUser(ctx, token); err == nil {
		t.Error("the identity's session survived")
	}
	if _, err := s.SessionUser(ctx, password); err != nil {
		t.Error("the password session ended")
	}
	bob := login(t, s, "bob")
	if _, _, err := s.UnlinkIdentity(ctx, admin.ID, bobIdentity(t, s, bob).ID, issuer, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("unlinking somebody else's identity: %v", err)
	}
}

func bobIdentity(t *testing.T, s *Store, u User) Identity {
	t.Helper()
	list, err := s.Identities(ctx, u.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("identities = %v %v", list, err)
	}
	return list[0]
}

func TestAnOperatorRemovesAnIdentityOnlyFromADisabledUser(t *testing.T) {
	s := open(t)
	admin, _ := s.EnsureStarter(ctx)
	accident := login(t, s, "admin-at-idp")
	identity := bobIdentity(t, s, accident)
	if _, err := s.RemoveIdentity(ctx, accident.ID, identity.ID); !errors.Is(err, ErrNotDisabled) {
		t.Fatalf("removing an enabled user's identity: %v", err)
	}
	s.SetDisabled(ctx, accident.ID, true)
	if _, err := s.RemoveIdentity(ctx, accident.ID, identity.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LinkIdentity(ctx, admin.ID, issuer, "admin-at-idp", Profile{}); err != nil {
		t.Errorf("the freed identity cannot be linked: %v", err)
	}
}

func TestPasswordsAreTheirOwnRowAndChangingOneEndsThePasswordSessions(t *testing.T) {
	s := open(t)
	admin, _ := s.EnsureStarter(ctx)
	if _, err := s.PasswordHash(ctx, admin.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a password before any: %v", err)
	}
	s.SetPassword(ctx, admin.ID, "hash-1")
	identity, _ := s.LinkIdentity(ctx, admin.ID, issuer, "admin-sub", Profile{})
	password, _ := s.NewSession(ctx, admin.ID, MethodPassword, "", time.Hour)
	sso, _ := s.NewSession(ctx, admin.ID, MethodIdentity, identity.ID, time.Hour)
	ended, err := s.SetPassword(ctx, admin.ID, "hash-2")
	if err != nil || len(ended) != 1 || ended[0] != HashToken(password) {
		t.Fatalf("set password: ended=%v %v", ended, err)
	}
	if hash, _ := s.PasswordHash(ctx, admin.ID); hash != "hash-2" {
		t.Errorf("hash = %q", hash)
	}
	if _, err := s.SessionUser(ctx, sso); err != nil {
		t.Error("an SSO session ended with the password")
	}
	if got, _ := s.User(ctx, admin.ID); !got.HasPassword {
		t.Error("HasPassword is not set")
	}
}

func TestSessionsOfAFormerIssuerAndPasswordSessionsEndInBulk(t *testing.T) {
	s := open(t)
	admin, _ := s.EnsureStarter(ctx)
	old, _ := s.LinkIdentity(ctx, admin.ID, "https://old.example.com", "a", Profile{})
	current, _ := s.LinkIdentity(ctx, admin.ID, issuer, "a", Profile{})
	oldSession, _ := s.NewSession(ctx, admin.ID, MethodIdentity, old.ID, time.Hour)
	currentSession, _ := s.NewSession(ctx, admin.ID, MethodIdentity, current.ID, time.Hour)
	password, _ := s.NewSession(ctx, admin.ID, MethodPassword, "", time.Hour)
	issuers, ended, err := s.EndSessionsNotAt(ctx, issuer)
	if err != nil || len(issuers) != 1 || issuers[0] != "https://old.example.com" {
		t.Fatalf("issuers = %v %v", issuers, err)
	}
	if len(ended) != 1 || ended[0] != HashToken(oldSession) {
		t.Errorf("sessions of the former issuer ended: %v", ended)
	}
	if _, err := s.SessionUser(ctx, oldSession); err == nil {
		t.Error("a session of the former issuer survived")
	}
	if _, err := s.SessionUser(ctx, currentSession); err != nil {
		t.Error("a session of the current issuer ended")
	}
	if ended, _ := s.EndPasswordSessions(ctx); len(ended) != 1 || ended[0] != HashToken(password) {
		t.Errorf("password sessions ended: %v", ended)
	}
	if _, err := s.SessionUser(ctx, currentSession); err != nil {
		t.Error("ending password sessions ended an SSO one")
	}
}

func TestRolesAreGrantedReplacedAndRemoved(t *testing.T) {
	s := open(t)
	u := login(t, s, "a")
	web := registered(t, s, "web")
	if role, _ := s.Role(ctx, web, u.ID); role != rbac.None {
		t.Fatalf("role before any grant = %q", role)
	}
	s.SetRole(ctx, web, u.ID, rbac.User)
	s.SetRole(ctx, web, u.ID, rbac.Admin)
	if role, _ := s.Role(ctx, web, u.ID); role != rbac.Admin {
		t.Errorf("role = %q", role)
	}
	if role, _ := s.Role(ctx, registered(t, s, "web"), u.ID); role != rbac.None {
		t.Errorf("a grant on one project leaked to another of the same name: %q", role)
	}
	if err := s.SetRole(ctx, web, u.ID, "boss"); err == nil {
		t.Error("an invalid role was stored")
	}
	s.SetRole(ctx, web, u.ID, rbac.None)
	if grants, _ := s.GrantsOf(ctx, u.ID); len(grants) != 0 {
		t.Errorf("grants after removal: %+v", grants)
	}
}

func TestHeldRolesListEachPersonsRolesOnConnectedProjectsByName(t *testing.T) {
	s := open(t)
	u := login(t, s, "a")
	web, api, gone := registered(t, s, "web"), registered(t, s, "api"), registered(t, s, "gone")
	s.SetRole(ctx, web, u.ID, rbac.Viewer)
	s.SetRole(ctx, api, u.ID, rbac.Admin)
	s.SetRole(ctx, gone, u.ID, rbac.Owner)
	if _, err := s.Revoke(ctx, gone, "stolen"); err != nil {
		t.Fatal(err)
	}
	held, err := s.HeldRoles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mine := held[u.ID]
	if len(mine) != 2 || mine[0] != (HeldRole{Project: api, Name: "api", Host: "laptop", Role: rbac.Admin}) || mine[1] != (HeldRole{Project: web, Name: "web", Host: "laptop", Role: rbac.Viewer}) {
		t.Errorf("held = %+v", mine)
	}
	registrar, _ := s.UserByName(ctx, "registrar")
	if len(held[registrar.ID]) != 2 {
		t.Errorf("the registrar owns what it connected: %+v", held[registrar.ID])
	}
}

func TestSessionsExpireAndStoreOnlyAHash(t *testing.T) {
	s := open(t)
	u := login(t, s, "a")
	token, _ := s.NewSession(ctx, u.ID, MethodPassword, "", time.Hour)
	if got, err := s.SessionUser(ctx, token); err != nil || got.ID != u.ID {
		t.Fatalf("session user = %+v, %v", got, err)
	}
	var stored string
	s.db.QueryRow(`SELECT token_hash FROM sessions`).Scan(&stored)
	if stored == token || stored == "" {
		t.Errorf("the token is stored as %q", stored)
	}
	expired, _ := s.NewSession(ctx, u.ID, MethodPassword, "", -time.Minute)
	if _, err := s.SessionUser(ctx, expired); !errors.Is(err, ErrNotFound) {
		t.Errorf("an expired session works: %v", err)
	}
	s.EndSession(ctx, token)
	if _, err := s.SessionUser(ctx, token); !errors.Is(err, ErrNotFound) {
		t.Errorf("a ended session works: %v", err)
	}
	if _, err := s.SessionUser(ctx, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("an empty token works: %v", err)
	}
}

func TestTheAuditLogIsKeptPerProjectNewestFirst(t *testing.T) {
	s := open(t)
	u := login(t, s, "a")
	s.Audit(ctx, AuditEntry{Actor: rbac.Actor(u.ID), Action: "agent.stop", Project: "web", AgentID: "01JBX7Q0000000000000000001", Allowed: true})
	s.Audit(ctx, AuditEntry{Actor: rbac.Actor(u.ID), Action: "agent.rm", Project: "web", AgentID: "01JBX7Q0000000000000000001", Allowed: false, Detail: "not allowed"})
	s.Audit(ctx, AuditEntry{Actor: rbac.Actor(u.ID), Action: "agent.rm", Project: "other"})
	entries, err := s.AuditOf(ctx, "web", 10)
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries = %+v, %v", entries, err)
	}
	if entries[0].Action != "agent.rm" || entries[0].Allowed || entries[1].Action != "agent.stop" || !entries[1].Allowed {
		t.Errorf("entries = %+v", entries)
	}
}

func TestWrongCredentialsAreGroupedByTheAgentClaimedAndKeepTheLatestClient(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	at := time.Now().Truncate(time.Millisecond)
	attempt := func(claimed, client string, n int) Denial {
		return Denial{Project: web, ClaimedAgentID: claimed, Client: client, UserAgent: "curl/8.11.1", Protocol: "https",
			Host: "example.com", Code: "credentials", Event: "connect", Decision: "deny", Count: 1, First: at.Add(time.Duration(n) * time.Second),
			Last: at.Add(time.Duration(n) * time.Second)}
	}
	if err := s.RecordDenials(ctx, []Denial{attempt("01JBX7Q0000000000000000001", "10.0.0.2", 0), attempt("01JBX7Q0000000000000000002", "10.0.0.3", 1)}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDenials(ctx, []Denial{attempt("01JBX7Q0000000000000000001", "10.0.0.4", 2)}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Denials(ctx, web)
	if len(got) != 2 || got[0].ClaimedAgentID != "01JBX7Q0000000000000000001" || got[0].Count != 2 || got[0].Client != "10.0.0.4" || got[0].UserAgent != "curl/8.11.1" ||
		got[1].ClaimedAgentID != "01JBX7Q0000000000000000002" || got[1].AgentID != "" {
		t.Fatalf("groups = %+v", got)
	}
}

func TestDenialsGroupAndAreBoundedAndAFixHoldsUntilTheNextOne(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	at := time.Now().Truncate(time.Millisecond)
	group := Denial{Project: web, AgentID: "01JBX7Q0000000000000000000", Protocol: "https", Host: "evil.example",
		Code: "not-in-profile", Event: "connect", Decision: "deny", Actor: "user:alice", Profile: "default", Count: 2, First: at, Last: at}
	if err := s.RecordDenials(ctx, []Denial{group}); err != nil {
		t.Fatal(err)
	}
	later := group
	later.Count, later.First, later.Last, later.Actor, later.Text = 1, at.Add(time.Second), at.Add(time.Second), "", "again"
	if err := s.RecordDenials(ctx, []Denial{later}); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Denials(ctx, web)
	if len(got) != 1 || got[0].Count != 3 || !got[0].First.Equal(at) || !got[0].Last.Equal(at.Add(time.Second)) || got[0].Actor != "user:alice" || got[0].Text != "again" {
		t.Fatalf("group = %+v", got)
	}

	// a fix before the last denial does not count; one after it does, until the next denial
	s.FixDenials(ctx, web, group.AgentID, "https", "evil.example", []string{"connect"}, at.Add(500*time.Millisecond))
	if got, _ := s.Denials(ctx, web); !got[0].Fixed.IsZero() {
		t.Error("fixed by an allow older than the last denial")
	}
	s.FixDenials(ctx, web, group.AgentID, "https", "evil.example", []string{"connect"}, at.Add(2*time.Second))
	if got, _ := s.Denials(ctx, web); !got[0].Fixed.Equal(at.Add(2 * time.Second)) {
		t.Errorf("not fixed: %+v", got[0])
	}
	s.RecordDenials(ctx, []Denial{later})
	if got, _ := s.Denials(ctx, web); !got[0].Fixed.IsZero() {
		t.Error("a denial after the fix leaves it fixed")
	}

	// a project keeps MaxDenials groups, the most recent
	var many []Denial
	for i := range MaxDenials + 10 {
		d := group
		d.Host = fmt.Sprintf("h%03d.example", i)
		d.Last = at.Add(time.Duration(i) * time.Minute)
		many = append(many, d)
	}
	s.RecordDenials(ctx, many)
	got, _ = s.Denials(ctx, web)
	if len(got) != MaxDenials || got[0].Host != fmt.Sprintf("h%03d.example", MaxDenials+9) {
		t.Errorf("%d groups, newest %s", len(got), got[0].Host)
	}
	if err := s.PurgeDenials(ctx, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Denials(ctx, web); len(got) != MaxDenials-60+10 {
		t.Errorf("after the purge: %d", len(got))
	}
}

// registered makes a project that spent a code, for what is keyed by one.
func registered(t *testing.T, s *Store, name string) string {
	t.Helper()
	key := make([]byte, 32)
	rand.Read(key)
	u, err := s.UserByName(ctx, "registrar")
	if errors.Is(err, ErrNotFound) {
		u = login(t, s, "registrar")
		_, err = s.SetOperator(ctx, u.ID, true)
	}
	if err != nil {
		t.Fatal(err)
	}
	_, code, err := s.CreateLinkCode(ctx, u.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.RedeemLinkCode(ctx, code, Registration{Key: key, Name: name, Host: "laptop", Release: "dev", Templates: []string{"coder"}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func TestTheAuditCursorOnlyMovesForwardAndGoesWithItsProject(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	if at, err := s.AuditCursor(ctx, web); err != nil || !at.IsZero() {
		t.Fatalf("a project never read: %v %v", at, err)
	}
	at := time.Date(2026, 10, 23, 12, 0, 0, 123456789, time.UTC)
	s.SetAuditCursor(ctx, web, at)
	s.SetAuditCursor(ctx, web, at.Add(-time.Hour))
	if got, _ := s.AuditCursor(ctx, web); !got.Equal(at) {
		t.Errorf("cursor = %v", got)
	}
	s.RecordDenials(ctx, []Denial{{Project: web, Host: "h", Count: 1, First: at, Last: at}})
	if err := s.ForgetProject(ctx, web, hublink.StateApproved); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.AuditCursor(ctx, web); !got.IsZero() {
		t.Error("the cursor outlived its project")
	}
	if got, _ := s.Denials(ctx, web); len(got) != 0 {
		t.Error("the denials outlived their project")
	}
}

func TestACodeMakesAnApprovedProjectOnceAndIsKeptOnlyAsAHash(t *testing.T) {
	s := open(t)
	u := operatorNamed(t, s, "a")
	made, code, err := s.CreateLinkCode(ctx, u.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^egzo-link-[a-z2-7]{26}$`).MatchString(code) || !made.Expires.After(time.Now().Add(14*time.Minute)) {
		t.Fatalf("code = %q, %+v", code, made)
	}
	var stored int
	s.db.QueryRow(`SELECT COUNT(*) FROM link_codes WHERE hash = ? OR hash = ?`, []byte(code), code).Scan(&stored)
	if stored != 0 {
		t.Error("the code is in the database in clear")
	}
	key := make([]byte, 32)
	r, err := s.RedeemLinkCode(ctx, " "+code+"\n", Registration{Key: key, Name: "web", Host: "laptop", Release: "1.2", Templates: []string{"coder", "reviewer"}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if r.State != hublink.StateApproved || r.Owner != u.ID || !strings.HasPrefix(r.ID, "p") {
		t.Fatalf("registration = %+v", r)
	}
	if got, err := s.RegistrationByKey(ctx, key); err != nil || got.ID != r.ID || len(got.Templates) != 2 {
		t.Fatalf("by its key = %+v, %v", got, err)
	}
	if role, _ := s.Role(ctx, r.ID, u.ID); role != rbac.Owner {
		t.Errorf("who made the code holds %q", role)
	}
	if _, err := s.RedeemLinkCode(ctx, code, Registration{Key: []byte("another"), Name: "web"}, time.Now()); !errors.Is(err, ErrBadCode) {
		t.Errorf("a code used twice: %v", err)
	}
	if approved, _ := s.ApprovedProjects(ctx); len(approved) != 1 || approved[0].Owner != u.ID {
		t.Errorf("approved = %+v", approved)
	}
	if revoked, err := s.Revoke(ctx, r.ID, "no"); err != nil || revoked.State != hublink.StateRevoked {
		t.Errorf("revoke = %+v, %v", revoked, err)
	}
	if _, err := s.Revoke(ctx, r.ID, "no"); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoked twice: %v", err)
	}
}

func TestACodeOfAKeyThatIsTakenIsNotSpentAndNothingHalfDoneStays(t *testing.T) {
	s := open(t)
	u := operatorNamed(t, s, "a")
	key := make([]byte, 32)
	_, first, _ := s.CreateLinkCode(ctx, u.ID, time.Now())
	_, second, _ := s.CreateLinkCode(ctx, u.ID, time.Now())
	if _, err := s.RedeemLinkCode(ctx, first, Registration{Key: key, Name: "web"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedeemLinkCode(ctx, second, Registration{Key: key, Name: "web"}, time.Now()); !errors.Is(err, ErrKeyTaken) {
		t.Fatalf("a key registered twice: %v", err)
	}
	if codes, _ := s.LinkCodes(ctx, "", time.Now()); len(codes) != 1 {
		t.Errorf("codes = %+v", codes)
	}
	if projects, _ := s.Registrations(ctx); len(projects) != 1 {
		t.Errorf("projects = %+v", projects)
	}
}

func TestACodeIsWorthNothingOnceExpiredOrItsMakerMayNoLongerMakeOne(t *testing.T) {
	s := open(t)
	u := operatorNamed(t, s, "a")
	keep := operatorNamed(t, s, "b")
	_, expired, _ := s.CreateLinkCode(ctx, u.ID, time.Now().Add(-LinkCodeLife))
	if _, err := s.RedeemLinkCode(ctx, expired, Registration{Key: []byte("1"), Name: "web"}, time.Now()); !errors.Is(err, ErrBadCode) {
		t.Errorf("an expired code: %v", err)
	}
	_, former, _ := s.CreateLinkCode(ctx, u.ID, time.Now())
	if _, err := s.SetOperator(ctx, u.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedeemLinkCode(ctx, former, Registration{Key: []byte("2"), Name: "web"}, time.Now()); !errors.Is(err, ErrOverQuota) {
		t.Errorf("a code of someone who is no longer an operator and has no quota: %v", err)
	}
	if _, _, err := s.SetDisabled(ctx, u.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedeemLinkCode(ctx, former, Registration{Key: []byte("2"), Name: "web"}, time.Now()); !errors.Is(err, ErrBadCode) {
		t.Errorf("a code of someone who was disabled: %v", err)
	}
	made, cancelled, _ := s.CreateLinkCode(ctx, keep.ID, time.Now())
	if err := s.CancelLinkCode(ctx, made.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedeemLinkCode(ctx, cancelled, Registration{Key: []byte("3"), Name: "web"}, time.Now()); !errors.Is(err, ErrBadCode) {
		t.Errorf("a cancelled code: %v", err)
	}
	if err := s.CancelLinkCode(ctx, made.ID, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("cancelled twice: %v", err)
	}
	if projects, _ := s.Registrations(ctx); len(projects) != 0 {
		t.Errorf("projects = %+v", projects)
	}
}

func TestExpiredCodesArePurgedAndAreNotListed(t *testing.T) {
	s := open(t)
	u := operatorNamed(t, s, "a")
	s.CreateLinkCode(ctx, u.ID, time.Now().Add(-time.Hour))
	live, _, _ := s.CreateLinkCode(ctx, u.ID, time.Now())
	if codes, _ := s.LinkCodes(ctx, "", time.Now()); len(codes) != 1 || codes[0].ID != live.ID {
		t.Errorf("codes = %+v", codes)
	}
	if err := s.PurgeLinkCodes(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var kept int
	s.db.QueryRow(`SELECT COUNT(*) FROM link_codes`).Scan(&kept)
	if kept != 1 {
		t.Errorf("%d codes are kept", kept)
	}
}

func TestAProjectIsForgottenOnlyInTheStateItWasAskedFor(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	if _, err := s.Revoke(ctx, web, "stolen"); err != nil {
		t.Fatal(err)
	}
	if err := s.ForgetProject(ctx, web, hublink.StateApproved); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unlink of what was revoked: %v", err)
	}
	if r, err := s.Registration(ctx, web); err != nil || r.Message != "stolen" {
		t.Errorf("the revocation = %+v, %v", r, err)
	}
	if err := s.ForgetProject(ctx, web, hublink.StateRevoked); err != nil {
		t.Errorf("an operator forgetting it: %v", err)
	}
}

// operatorNamed signs someone in and makes them an operator.
func operatorNamed(t *testing.T, s *Store, sub string) User {
	t.Helper()
	u := login(t, s, sub)
	if _, err := s.SetOperator(ctx, u.ID, true); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestAProjectIsOfflineFromWhenItsLinkWentAwayUntilItComesBack(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	r, _ := s.Registration(ctx, web)
	if !r.Online() {
		t.Fatal("a project is registered by its link, which is there")
	}
	at := time.Now().Add(-time.Hour).Truncate(time.Millisecond)
	s.Disconnected(ctx, web, at)
	if r, _ = s.Registration(ctx, web); !r.Offline.Equal(at) {
		t.Errorf("offline since %v, want %v", r.Offline, at)
	}
	// a hub that starts leaves what was offline as it was
	s.AllOffline(ctx, time.Now())
	if r, _ = s.Registration(ctx, web); !r.Offline.Equal(at) {
		t.Errorf("offline since %v, want %v", r.Offline, at)
	}
	s.Connected(ctx, web, "web2", "server", "1.3")
	if r, _ = s.Registration(ctx, web); !r.Online() || r.Name != "web2" || r.Host != "server" || r.Release != "1.3" {
		t.Errorf("back = %+v", r)
	}
	s.AllOffline(ctx, time.Now())
	if r, _ = s.Registration(ctx, web); r.Online() {
		t.Error("a hub that started found a link connected")
	}
}

func TestForgettingAProjectTakesWhatIsKeyedByIt(t *testing.T) {
	s := open(t)
	u := login(t, s, "a")
	web := registered(t, s, "web")
	s.SetRole(ctx, web, u.ID, rbac.User)
	s.AddTask(ctx, Task{Verb: "spawn", Project: web, Name: "x", Actor: "operator"})
	s.Audit(ctx, AuditEntry{Actor: "operator", Action: "agent.stop", Project: web})
	if err := s.ForgetProject(ctx, web, hublink.StateApproved); err != nil {
		t.Fatal(err)
	}
	if grants, _ := s.GrantsOf(ctx, u.ID); len(grants) != 0 {
		t.Errorf("grants = %+v", grants)
	}
	if tasks, _ := s.TasksOf(ctx, web, "", 5); len(tasks) != 0 {
		t.Errorf("tasks = %+v", tasks)
	}
	if entries, _ := s.AuditOf(ctx, web, 5); len(entries) != 1 {
		t.Errorf("the audit log lost what happened: %+v", entries)
	}
	if err := s.ForgetProject(ctx, web, hublink.StateApproved); !errors.Is(err, ErrNotFound) {
		t.Errorf("forgetting twice: %v", err)
	}
}

func TestAQuotaGatesRegisteringAndOperatorsAreNotHeldToOne(t *testing.T) {
	s := open(t)
	alice := login(t, s, "alice")
	if changed, err := s.SetProjectQuota(ctx, alice.ID, 1); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if changed, _ := s.SetProjectQuota(ctx, alice.ID, 1); changed {
		t.Error("the same quota changed something")
	}
	_, first, _ := s.CreateLinkCode(ctx, alice.ID, time.Now())
	_, second, _ := s.CreateLinkCode(ctx, alice.ID, time.Now())
	web, err := s.RedeemLinkCode(ctx, first, Registration{Key: []byte("1"), Name: "web"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.RedeemLinkCode(ctx, second, Registration{Key: []byte("2"), Name: "api"}, time.Now())
	if !errors.Is(err, ErrOverQuota) || r.Owner != alice.ID {
		t.Fatalf("over the quota: %+v %v", r, err)
	}
	if codes, _ := s.LinkCodes(ctx, alice.ID, time.Now()); len(codes) != 1 {
		t.Errorf("a code that was turned away over quota went: %+v", codes)
	}
	// over-subscribed: lowering it removes nothing
	s.SetProjectQuota(ctx, alice.ID, 0)
	if _, err := s.Registration(ctx, web.ID); err != nil {
		t.Errorf("lowering the quota removed a project: %v", err)
	}
	// a revoked project is off the hub, and leaves room
	s.SetProjectQuota(ctx, alice.ID, 1)
	if _, err := s.Revoke(ctx, web.ID, ""); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.ConnectedProjects(ctx, alice.ID); n != 0 {
		t.Errorf("connected = %d", n)
	}
	if _, err := s.RedeemLinkCode(ctx, second, Registration{Key: []byte("2"), Name: "api"}, time.Now()); err != nil {
		t.Errorf("the code came back good once there was room: %v", err)
	}
	op := operatorNamed(t, s, "op")
	_, code, _ := s.CreateLinkCode(ctx, op.ID, time.Now())
	if _, err := s.RedeemLinkCode(ctx, code, Registration{Key: []byte("3"), Name: "data"}, time.Now()); err != nil {
		t.Errorf("an operator with no quota: %v", err)
	}
}

func TestLinkCodesAreListedAndCancelledByWhoMadeThem(t *testing.T) {
	s := open(t)
	alice, bob := login(t, s, "alice"), login(t, s, "bob")
	mine, _, _ := s.CreateLinkCode(ctx, alice.ID, time.Now())
	theirs, _, _ := s.CreateLinkCode(ctx, bob.ID, time.Now())
	if codes, _ := s.LinkCodes(ctx, alice.ID, time.Now()); len(codes) != 1 || codes[0].ID != mine.ID {
		t.Errorf("alice lists %+v", codes)
	}
	if codes, _ := s.LinkCodes(ctx, "", time.Now()); len(codes) != 2 {
		t.Errorf("everyone's: %+v", codes)
	}
	if err := s.CancelLinkCode(ctx, theirs.ID, alice.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("cancelling somebody else's: %v", err)
	}
}

func TestTheLastValidOwnerStaysOneInOneTransaction(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	alice, bob := login(t, s, "alice"), login(t, s, "bob")
	if err := s.SetRole(ctx, web, alice.ID, rbac.Owner); err != nil {
		t.Fatal(err)
	}
	registrar, _ := s.UserByName(ctx, "registrar")
	if err := s.SetRole(ctx, web, registrar.ID, rbac.None); err != nil {
		t.Fatal(err)
	}
	s.SetRole(ctx, web, bob.ID, rbac.Owner)
	if err := s.SetRole(ctx, web, alice.ID, rbac.User); err != nil {
		t.Errorf("one of two owners: %v", err)
	}
	if err := s.SetRole(ctx, web, bob.ID, rbac.None); !errors.Is(err, ErrLastOwner) {
		t.Errorf("the last owner: %v", err)
	}
	// a person who cannot sign in answers for nothing: bob can go if carol is there, and carol counts only while enabled
	carol := login(t, s, "carol")
	s.SetRole(ctx, web, carol.ID, rbac.Owner)
	s.SetDisabled(ctx, carol.ID, true)
	if err := s.SetRole(ctx, web, bob.ID, rbac.None); !errors.Is(err, ErrLastOwner) {
		t.Errorf("bob is the last valid owner: %v", err)
	}
	if err := s.SetRole(ctx, web, carol.ID, rbac.None); err != nil {
		t.Errorf("a disabled owner: %v", err)
	}
	if owners, _ := s.ValidOwners(ctx); len(owners[web]) != 1 || owners[web][0] != bob.ID {
		t.Errorf("owners = %v", owners)
	}
}

func TestAnAuditEntryHasAnActorTheHubKnows(t *testing.T) {
	s := open(t)
	u := login(t, s, "a")
	for actor, good := range map[string]bool{
		rbac.Actor(u.ID): true, "agent:01JBX7Q0000000000000000001": true, rbac.CLI: true, "hub": true,
		"": false, "user:": false, "agent:": false, "user:u000000000000": false, u.ID: false, u.Username: false,
	} {
		if err := s.Audit(ctx, AuditEntry{Actor: actor, Action: "a"}); (err == nil) != good {
			t.Errorf("an entry by %q: %v", actor, err)
		}
	}
}

func TestAnAuditEntryOutlivesTheRequestThatMadeIt(t *testing.T) {
	s := open(t)
	u := login(t, s, "a")
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Audit(gone, AuditEntry{Actor: rbac.Actor(u.ID), Action: "role.set", Project: "p1", Allowed: true}); err != nil {
		t.Fatal(err)
	}
	if entries, err := s.AuditOf(ctx, "p1", 10); err != nil || len(entries) != 1 {
		t.Errorf("entries = %v, %v", entries, err)
	}
}

func TestTheWholeAuditLogReadsInPagesNewestFirst(t *testing.T) {
	s := open(t)
	for _, project := range []string{"", "p1", "gone"} {
		if err := s.Audit(ctx, AuditEntry{Actor: "hub", Action: "a", Project: project}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.AuditAll(ctx, 0, 2)
	if err != nil || len(first) != 2 || first[0].Project != "gone" || first[1].Project != "p1" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	rest, err := s.AuditAll(ctx, first[1].ID, 2)
	if err != nil || len(rest) != 1 || rest[0].Project != "" {
		t.Errorf("the rest = %+v, %v", rest, err)
	}
}

func TestTheEventCursorCanGoBackAndGoesWithItsProject(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	if seq, err := s.EventCursor(ctx, web); err != nil || seq != -1 {
		t.Fatalf("a project never read: %d %v", seq, err)
	}
	s.SetEventCursor(ctx, web, 40)
	s.SetEventCursor(ctx, web, 3) // a control volume made anew numbers from one again
	if got, _ := s.EventCursor(ctx, web); got != 3 {
		t.Errorf("cursor = %d", got)
	}
	if err := s.ForgetProject(ctx, web, hublink.StateApproved); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.EventCursor(ctx, web); got != -1 {
		t.Error("the cursor outlived its project")
	}
}

func TestServiceUsesKeepTheLatestOfEachTime(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	at := time.Now().Truncate(time.Millisecond).UTC()
	if err := s.RecordServiceUses(ctx, []ServiceUse{{Project: web, Service: "github", LastUsed: at, LastRejected: at, RejectedStatus: 401}}); err != nil {
		t.Fatal(err)
	}
	// later: a success, and an older rejection that changes nothing
	if err := s.RecordServiceUses(ctx, []ServiceUse{{Project: web, Service: "github", LastUsed: at.Add(time.Second), LastOK: at.Add(time.Second),
		LastRejected: at.Add(-time.Second), RejectedStatus: 403}}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ServiceUses(ctx, web)
	if err != nil {
		t.Fatal(err)
	}
	g := got["github"]
	if len(got) != 1 || !g.LastUsed.Equal(at.Add(time.Second)) || !g.LastOK.Equal(at.Add(time.Second)) || !g.LastRejected.Equal(at) || g.RejectedStatus != 401 {
		t.Fatalf("uses = %+v", got)
	}
	if none, _ := s.ServiceUses(ctx, "other"); len(none) != 0 {
		t.Errorf("another project's: %+v", none)
	}
}

func TestTheArchiveOrdersResolvedAndArchivedRequestsTogether(t *testing.T) {
	s := open(t)
	web := registered(t, s, "web")
	for i, id := range []string{"m1", "m2", "m3"} {
		if _, err := s.KeepMessage(ctx, Message{ID: id, Project: web, At: time.UnixMilli(int64(1000 + i*1000)), From: "agent:a", To: "user:u1",
			Kind: "request", Subject: "subject", Text: "text"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.MessageResolved(ctx, web, "m2", "done", time.UnixMilli(4000)); err != nil {
		t.Fatal(err)
	}
	if err := s.ArchiveMessage(ctx, web, "m1", time.UnixMilli(5000)); err != nil {
		t.Fatal(err)
	}
	if err := s.ArchiveMessage(ctx, web, "m3", time.UnixMilli(6000)); err != nil {
		t.Fatal(err)
	}
	if open, err := s.Inbox(ctx, "user:u1", false, 10); err != nil || len(open) != 0 {
		t.Errorf("open = %+v, %v", open, err)
	}
	if n, err := s.InboxOpen(ctx, "user:u1"); err != nil || len(n) != 0 {
		t.Errorf("open counts = %+v, %v", n, err)
	}
	archived, err := s.Inbox(ctx, "user:u1", true, 10)
	if err != nil || len(archived) != 3 {
		t.Fatalf("archive = %+v, %v", archived, err)
	}
	if archived[0].ID != "m3" || archived[1].ID != "m1" || archived[2].ID != "m2" {
		t.Errorf("archive order = %s, %s, %s; want m3, m1, m2", archived[0].ID, archived[1].ID, archived[2].ID)
	}
	if archived[0].ArchivedAt.IsZero() || archived[1].ArchivedAt.IsZero() || archived[2].ResolvedAt.IsZero() ||
		!archived[0].ResolvedAt.IsZero() || !archived[1].ResolvedAt.IsZero() || !archived[2].ArchivedAt.IsZero() {
		t.Errorf("archive timestamps = %+v", archived)
	}
}
