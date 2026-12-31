package web_test

import (
	"github.com/egzo-ai/egzo/internal/version"

	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/egzo-ai/egzo/hub/internal/links"
	"github.com/egzo-ai/egzo/hub/internal/links/fake"
	"github.com/egzo-ai/egzo/hub/internal/rbac"
)

func TestTheAppIsServedForItsOwnAddressesAndTheAPIAnswersJSONWhenSignedOut(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	for _, path := range []string{"/", "/login", "/settings/links", "/link/QXRB-7KPM", "/p/p0123456789ab", "/p/p0123456789ab/a/coder-1/logs"} {
		code, page := b.page(path)
		if code != 200 || !strings.Contains(page, "<title>egzo hub</title>") {
			t.Errorf("%s = %d %q, want the app", path, code, page)
		}
	}
	if code, page := b.page("/assets/app-1234.js"); code != 200 || page != "//js" {
		t.Errorf("an asset = %d %q", code, page)
	}
	if code, _ := b.page("/healthz"); code != 200 {
		t.Errorf("healthz = %d", code)
	}
	for _, path := range []string{"/session", "/projects", "/p/p0123456789ab", "/p/p0123456789ab/a/x/terminal", "/links", "/links/codes"} {
		code, body := b.get(path)
		if code != http.StatusUnauthorized || body["code"] != "unauthorized" {
			t.Errorf("%s signed out = %d %v, want a JSON 401", path, code, body)
		}
	}
	if code, body := b.get("/nothing-here"); code != 404 || body["code"] != "not_found" {
		t.Errorf("an unknown API call = %d %v", code, body)
	}
}

func TestTheStarterAccountIsAnOperator(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	b := r.browser()
	b.signIn("admin")
	code, session := b.get("/session")
	if code != 200 || at(session, "user", "username") != "admin" || at(session, "user", "isOperator") != true {
		t.Fatalf("session = %d %v", code, session)
	}
	_, projects := b.get("/projects")
	got := list(projects, "projects")
	if len(got) != 1 || got[0]["name"] != "web" || got[0]["id"] != r.id("web") || got[0]["host"] != "laptop" || got[0]["role"] != "owner" {
		t.Errorf("projects = %v", projects)
	}
	if grants, _ := r.store.GrantsOf(ctx, r.userID("admin")); len(grants) != 1 {
		t.Errorf("an operator holds a project without a grant, but for what they approved: %+v", grants)
	}
}

func TestANewcomerSeesNothing(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	r.browser().signIn("admin")
	b := r.browser()
	b.signIn("alice")
	_, projects := b.get("/projects")
	if got := list(projects, "projects"); len(got) != 0 {
		t.Errorf("a newcomer sees %v", got)
	}
	if code, _ := b.get("/p/" + r.id("web")); code != 404 {
		t.Errorf("a project without a role = %d, want 404", code)
	}
	if code, _ := b.get("/links"); code != 403 {
		t.Errorf("the links for a non-operator = %d", code)
	}
}

func TestAProjectOffersOnlyWhatTheRoleAllows(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	r.fakes["web"].SetAgent(agent("coder-1", "operator"))
	root := r.browser()
	root.signIn("admin")
	alice := r.browser()
	alice.signIn("alice")
	r.store.SetRole(ctx, r.id("web"), r.userID("alice"), rbac.User)

	_, owner := root.get("/p/" + r.id("web"))
	if owner["canSpawn"] != true || owner["canManage"] != true || owner["canAudit"] != true || owner["role"] != "owner" {
		t.Errorf("owner view = %v", owner)
	}
	a := list(owner, "agents")[0]
	if a["canOperate"] != true || a["status"] != "reading the code" || !isActor(a["creator"], "cli", "") {
		t.Errorf("owner's agent = %v", a)
	}
	_, user := alice.get("/p/" + r.id("web"))
	if user["canSpawn"] != true || user["canManage"] != false || user["canAudit"] != false {
		t.Errorf("user view = %v", user)
	}
	if list(user, "agents")[0]["canOperate"] != false {
		t.Errorf("a user may operate the operator's agent: %v", user)
	}
	if code, _ := alice.post("/p/"+r.id("web")+"/a/"+fake.IDOf("coder-1")+"/stop", nil); code != 403 {
		t.Errorf("a user stopping an agent of the operator = %d", code)
	}
	for _, path := range []string{"/members", "/audit"} {
		if code, _ := alice.get("/p/" + r.id("web") + path); code != 403 {
			t.Errorf("%s for a user = %d", path, code)
		}
	}
}

func TestTheAgentsActivityComesFromTheStatusFeedAndTheFeedIsReported(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	working := agent("coder-1", "operator")
	working.Activity, working.Waiting = "working", true
	r.fakes["web"].SetAgent(working)
	silent := fake.New("mute", "laptop", "coder")
	silent.SetAgent(agent("coder-1", "operator"))
	silent.SetFeedSilent(true) // its control sidecar logs no status
	r.adopt(silent)
	b := r.browser()
	b.signIn("admin")

	var web, mute map[string]any
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, projects := b.get("/projects")
		for _, p := range list(projects, "projects") {
			if p["name"] == "web" {
				web = p
			} else {
				mute = p
			}
		}
		if at(json_(web), "feed", "state") == "live" && at(json_(mute), "feed", "state") == "unavailable" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if at(json_(web), "feed", "state") != "live" {
		t.Fatalf("web feed = %v", web["feed"])
	}
	if a := list(json_(web), "agents")[0]; a["activity"] != "working" || a["waiting"] != true {
		t.Errorf("the list shows what the feed said: %v", a)
	}
	if at(json_(mute), "feed", "state") != "unavailable" || !strings.Contains(at(json_(mute), "feed", "message").(string), "writes no status") {
		t.Fatalf("mute feed = %v", mute["feed"])
	}
	if a := list(json_(mute), "agents")[0]; a["activity"] != "unknown" || a["running"] != true {
		t.Errorf("a running agent whose status cannot be read is unknown, not starting: %v", a)
	}
	// the project page says the same
	_, page := b.get("/p/" + r.id("mute"))
	if at(page, "feed", "state") != "unavailable" || list(page, "agents")[0]["activity"] != "unknown" {
		t.Errorf("project page = %v", page)
	}
}

func TestSpawnStopStartAndRemoveAreTasks(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	b := r.browser()
	b.signIn("admin")
	uid := r.userID("admin")
	agentNamed := func(name string) map[string]any {
		_, v := b.get("/p/" + r.id("web"))
		for _, a := range list(v, "agents") {
			if a["name"] == name {
				return a
			}
		}
		return nil
	}
	taskOf := func(a map[string]any) map[string]any {
		task, _ := a["task"].(map[string]any)
		return task
	}

	// a spawn needs a name, and is answered at once, before the agent exists, which is in the project from then on
	if code, out := b.post("/p/"+r.id("web")+"/spawn", json_{"template": "coder"}); code != http.StatusBadRequest {
		t.Errorf("a spawn without a name = %d %v", code, out)
	}
	r.fakes["web"].Hold()
	code, out := b.post("/p/"+r.id("web")+"/spawn", json_{"template": "coder", "name": "fix-bug"})
	started, _ := out["task"].(map[string]any)
	if code != http.StatusAccepted || started["state"] != "running" || started["id"] == "" || started["verb"] != "spawn" || !isAgent(started["agent"], "", "fix-bug") ||
		started["template"] != "coder" || !isActor(started["creator"], "user", "admin") {
		t.Fatalf("spawn = %d %v", code, out)
	}
	a := agentNamed("fix-bug")
	if a == nil || a["state"] != "" || taskOf(a)["id"] != started["id"] || taskOf(a)["step"] != "create network web-fix-bug" {
		t.Errorf("while it is made: %v", a)
	}
	if code, out := b.post("/p/"+r.id("web")+"/spawn", json_{"template": "coder", "name": "fix-bug"}); code != http.StatusConflict ||
		out["message"] != "fix-bug is being made. Wait for it to end." {
		t.Errorf("a second spawn of the name = %d %v", code, out)
	}
	if code, _ := b.del("/p/" + r.id("web") + "/tasks/" + started["id"].(string)); code != http.StatusConflict {
		t.Errorf("dismissing a task that runs = %d", code)
	}
	r.fakes["web"].Release()
	r.hub.WaitForTasks()
	made := agentNamed("fix-bug")
	if made["state"] != "running" || made["task"] != nil || made["id"] == "" {
		t.Errorf("once made: %v", made)
	}
	fixBug, _ := made["id"].(string)
	if code, out := b.get("/p/" + r.id("web") + "/tasks/" + started["id"].(string)); code != 200 || taskOf(out)["state"] != "done" || taskOf(out)["endedAt"] == nil {
		t.Errorf("the task once ended = %d %v", code, out)
	}
	if calls := r.fakes["web"].Calls(); calls[0] != "spawn fix-bug user:"+uid {
		t.Errorf("calls = %v", calls)
	}
	if code, out := b.post("/p/"+r.id("web")+"/spawn", json_{"template": "coder", "name": "fix-bug"}); code != http.StatusConflict ||
		out["message"] != "There is already an agent named fix-bug. Pick another name." {
		t.Errorf("a spawn of a name an agent has = %d %v", code, out)
	}

	// start, stop and rm too
	for _, step := range []struct {
		verb    string
		running bool
	}{{"stop", false}, {"start", true}} {
		code, out := b.post("/p/"+r.id("web")+"/a/"+fixBug+"/"+step.verb, nil)
		if task, _ := out["task"].(map[string]any); code != http.StatusAccepted || task["verb"] != step.verb {
			t.Errorf("%s = %d %v", step.verb, code, out)
		}
		r.hub.WaitForTasks()
		if a := agentNamed("fix-bug"); a["running"] != step.running {
			t.Errorf("after %s: %v", step.verb, a)
		}
	}
	if code, _ := b.post("/p/"+r.id("web")+"/a/"+fixBug+"/rm", nil); code != http.StatusAccepted {
		t.Errorf("rm = %d", code)
	}
	r.hub.WaitForTasks()
	// a removed agent is still read by its id, removed, for its history; its name means nothing any more
	if code, out := b.get("/p/" + r.id("web") + "/a/" + fixBug); code != 200 || at(out, "agent", "name") != "fix-bug" || at(out, "agent", "removedAt") == nil {
		t.Errorf("a removed agent = %d %v", code, out)
	}
	if code, _ := b.get("/p/" + r.id("web") + "/a/fix-bug"); code != 404 {
		t.Errorf("an agent by its name = %d", code)
	}

	// a failed spawn stays an agent, with why, until it is dismissed; the activity keeps it
	_, out = b.post("/p/"+r.id("web")+"/spawn", json_{"template": "ghost", "name": "lost"})
	failed, _ := out["task"].(map[string]any)
	r.hub.WaitForTasks()
	if task := taskOf(agentNamed("lost")); task["state"] != "failed" || !strings.Contains(task["error"].(string), "ghost") || task["canDismiss"] != true {
		t.Errorf("a spawn that fails = %v", task)
	}
	if code, out := b.del("/p/" + r.id("web") + "/tasks/" + failed["id"].(string)); code != 200 || out["ok"] != true {
		t.Errorf("dismiss = %d %v", code, out)
	}
	if a := agentNamed("lost"); a != nil {
		t.Errorf("a dismissed spawn is an agent: %v", a)
	}
	if code, _ := b.del("/p/" + r.id("web") + "/tasks/" + failed["id"].(string)); code != 404 {
		t.Errorf("dismissing it again = %d", code)
	}
	_, out = b.get("/p/" + r.id("web") + "/tasks")
	if rows := list(out, "tasks"); len(rows) != 5 || !isAgent(rows[0]["agent"], "", "lost") || rows[0]["state"] != "failed" || rows[4]["verb"] != "spawn" {
		t.Errorf("the activity = %v", rows)
	}
	if _, out = b.get("/p/" + r.id("web") + "/tasks?agent=" + fixBug); len(list(out, "tasks")) != 4 {
		t.Errorf("one agent's activity = %v", out)
	}
	if code, _ := b.post("/p/"+r.id("web")+"/a/x/explode", nil); code != 404 {
		t.Errorf("an unknown verb = %d", code)
	}
}

func TestAnAgentWaitingOnAQuestion(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	a := agent("coder-1", "operator")
	a.Waiting = true
	r.fakes["web"].SetAgent(a)
	b := r.browser()
	b.signIn("admin")
	_, v := b.get("/p/" + r.id("web") + "/a/" + fake.IDOf("coder-1"))
	got := v["agent"].(map[string]any)
	if got["waiting"] != true || got["status"] != "reading the code" || got["activity"] != "idle" {
		t.Errorf("agent = %v", got)
	}
	_, projects := b.get("/projects")
	if w := list(projects, "projects")[0]["agents"].([]any)[0].(map[string]any)["waiting"]; w != true {
		t.Errorf("the project list does not say the agent is waiting: %v", projects)
	}
}

func TestTheBackgroundTasksOfAnIdleAgentAreInTheAPIAndAbsentWithoutAny(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	a := agent("coder-1", "operator")
	a.BackgroundTasks = []links.BackgroundTask{{Type: "shell", Text: "Run the Docker specs"}}
	r.fakes["web"].SetAgent(a)
	r.fakes["web"].SetAgent(agent("coder-2", "operator"))
	b := r.browser()
	b.signIn("admin")
	one := func(name string) map[string]any {
		_, v := b.get("/p/" + r.id("web") + "/a/" + fake.IDOf(name))
		return v["agent"].(map[string]any)
	}
	if tasks := list(one("coder-1"), "backgroundTasks"); len(tasks) != 1 || tasks[0]["type"] != "shell" || tasks[0]["text"] != "Run the Docker specs" {
		t.Errorf("tasks = %v", tasks)
	}
	if got := one("coder-2"); got["activity"] != "idle" || got["backgroundTasks"] != nil {
		t.Errorf("an agent with none = %v", got)
	}
}

func TestStateChangingRequestsNeedTheOriginAndJSON(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	b := r.browser()
	b.signIn("admin")
	try := func(origin, contentType string) int {
		req, _ := http.NewRequest("POST", b.base+"/api/v1/p/"+r.id("web")+"/spawn", strings.NewReader(`{"template":"coder","name":"x"}`))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, _ := b.client.Do(req)
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := try("", "application/json"); got != http.StatusForbidden {
		t.Errorf("no origin = %d, want 403", got)
	}
	if got := try("https://evil.example", "application/json"); got != http.StatusForbidden {
		t.Errorf("another origin = %d, want 403", got)
	}
	if got := try(b.base, "application/x-www-form-urlencoded"); got != http.StatusUnsupportedMediaType {
		t.Errorf("a form = %d, want 415", got)
	}
	if got := try(b.base, ""); got != http.StatusUnsupportedMediaType {
		t.Errorf("no content type = %d, want 415", got)
	}
	if calls := r.fakes["web"].Calls(); len(calls) != 0 {
		t.Errorf("a refused request did something: %v", calls)
	}
}

func TestMembersCanBeAddedChangedAndRemovedByAnOwner(t *testing.T) {
	r := newRig(t)
	r.link("web")
	root := r.browser()
	root.signIn("admin")
	alice := r.browser()
	alice.signIn("alice")
	uid := r.userID("alice")

	_, m := root.get("/p/" + r.id("web") + "/members")
	if cands := list(m, "candidates"); len(cands) != 1 || cands[0]["email"] != "alice@example.com" || m["me"] != r.userID("admin") {
		t.Fatalf("members = %v", m)
	}
	// the operator is listed, as owner, marked: their access is not a role
	if rows := list(m, "members"); len(rows) != 1 || at(rows[0], "user", "username") != "admin" || rows[0]["role"] != "owner" {
		t.Errorf("members = %v", rows)
	}
	if code, _ := root.post("/p/"+r.id("web")+"/members", json_{"user": uid, "role": "admin"}); code != 200 {
		t.Errorf("grant = %d", code)
	}
	if role, _ := r.store.Role(ctx, r.id("web"), uid); role != rbac.Admin {
		t.Errorf("role = %q", role)
	}
	if code, _ := alice.get("/p/" + r.id("web") + "/audit"); code != 200 {
		t.Errorf("a new administrator cannot read the audit log: %d", code)
	}
	if code, _ := alice.post("/p/"+r.id("web")+"/members", json_{"user": uid, "role": "owner"}); code != 403 {
		t.Errorf("an administrator granting owner = %d", code)
	}
	root.post("/p/"+r.id("web")+"/members", json_{"user": uid, "role": "owner"})
	if code, out := alice.post("/p/"+r.id("web")+"/members", json_{"user": uid, "role": "none"}); code != 403 || !strings.Contains(out["message"].(string), "cannot remove or lower themselves") {
		t.Errorf("an owner removing themselves = %d %v", code, out)
	}
	// the operator made the code, so they own it like anybody else, and a co-owner can change that
	if code, out := alice.post("/p/"+r.id("web")+"/members", json_{"user": r.userID("admin"), "role": "user"}); code != 200 {
		t.Errorf("an owner setting an operator's role = %d %v", code, out)
	}
	if code, out := alice.post("/p/"+r.id("web")+"/members", json_{"user": r.userID("admin"), "role": "owner"}); code != 200 {
		t.Errorf("an owner giving it back = %d %v", code, out)
	}
	root.post("/p/"+r.id("web")+"/members", json_{"user": uid, "role": "none"})
	if code, _ := alice.get("/p/" + r.id("web")); code != 404 {
		t.Errorf("a removed member still sees the project: %d", code)
	}
}

func TestOnlyAnOperatorListsUsersAndMakesOperators(t *testing.T) {
	r := newRig(t)
	r.link("web")
	root := r.browser()
	root.signIn("admin")
	alice := r.browser()
	alice.signIn("alice")
	uid := r.userID("alice")

	if code, _ := alice.get("/users"); code != 403 {
		t.Errorf("a user listing users = %d", code)
	}
	if code, _ := alice.put("/users/"+uid, json_{"isOperator": true}); code != 403 {
		t.Errorf("a user making themselves an operator = %d", code)
	}
	code, out := root.get("/users")
	rows := list(out, "users")
	if code != 200 || len(rows) != 2 || out["me"] != r.userID("admin") || rows[0]["isOperator"] != true || rows[1]["isOperator"] != false || rows[1]["createdAt"] == nil {
		t.Fatalf("users = %d %v", code, out)
	}
	if rows[1]["identity"] != nil {
		t.Errorf("the identity is shown: %v", rows[1])
	}
	if roles := list(rows[0], "roles"); len(roles) != 1 || roles[0]["project"] != r.id("web") || roles[0]["name"] != "web" || roles[0]["host"] != "laptop" || roles[0]["role"] != "owner" {
		t.Errorf("the roles of the one who connected web = %v", rows[0]["roles"])
	}
	if roles, ok := rows[1]["roles"].([]any); !ok || len(roles) != 0 {
		t.Errorf("a user with no role has roles %v", rows[1]["roles"])
	}
	r.store.SetRole(ctx, r.id("web"), uid, rbac.Viewer)
	_, out = root.get("/users")
	if roles := list(list(out, "users")[1], "roles"); len(roles) != 1 || roles[0]["role"] != "viewer" {
		t.Errorf("alice's roles = %v", roles)
	}
	if code, out := root.put("/users/"+uid, json_{}); code != 400 {
		t.Errorf("no value = %d %v", code, out)
	}
	if code, _ := root.put("/users/uGHOST", json_{"isOperator": true}); code != 404 {
		t.Errorf("a user that does not exist = %d", code)
	}
	if code, _ := root.put("/users/"+uid, json_{"isOperator": true}); code != 200 {
		t.Fatalf("making an operator = %d", code)
	}
	if code, _ := alice.get("/links"); code != 200 {
		t.Errorf("a new operator manages links: %d", code)
	}
	if _, projects := alice.get("/projects"); len(list(projects, "projects")) != 1 {
		t.Errorf("a new operator holds every project: %v", projects)
	}
	if code, _ := root.put("/users/"+r.userID("admin"), json_{"isOperator": false}); code != 200 {
		t.Errorf("an operator stepping down while another is one = %d", code)
	}
	if code, _ := root.get("/links"); code != 403 {
		t.Errorf("a demoted operator still manages links: %d", code)
	}
	if code, out := alice.put("/users/"+uid, json_{"isOperator": false}); code != 409 || out["code"] != "conflict" {
		t.Errorf("the last operator stepping down = %d %v", code, out)
	}
	if code, _ := alice.put("/users/"+uid, json_{"isOperator": true}); code != 200 {
		t.Errorf("setting the same value = %d", code)
	}
}

func TestLogoutEndsTheSession(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.signIn("admin")
	if code, _ := b.get("/session"); code != 200 {
		t.Fatal(code)
	}
	if code, _ := b.post("/logout", nil); code != 200 {
		t.Fatalf("logout = %d", code)
	}
	if code, _ := b.get("/session"); code != 401 {
		t.Errorf("after logout = %d", code)
	}
}

func TestALoginThatFailsReturnsToTheSignInScreenWithTheReason(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, _ := b.client.Get(b.base + "/auth/callback?state=x")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login?error=") {
		t.Errorf("a callback that did not start here = %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestTheLoginNextAddressStaysOnTheHub(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// browsers drop tabs and newlines from a URL, so "/<tab>/evil.example" is "//evil.example" to them
	for _, next := range []string{"https://evil.example/", "//evil.example/", "/\\evil.example", "/\t/evil.example", "/\n/evil.example", "/\r/evil.example", "/\x00/evil.example"} {
		resp, err := b.client.Get(b.base + "/login/start?next=" + url.QueryEscape(next))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		for _, c := range resp.Cookies() {
			if value, _ := url.QueryUnescape(c.Value); strings.Contains(value, "evil.example") {
				t.Errorf("next=%q is kept for the redirect after the login: %q", next, value)
			}
		}
	}
}

func (b *browser) dial(path string) (*websocket.Conn, error) {
	u, _ := url.Parse(b.base)
	var cookies []string
	for _, c := range b.client.Jar.Cookies(u) {
		cookies = append(cookies, c.Name+"="+c.Value)
	}
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(b.base, "http")+"/api/v1"+path, &websocket.DialOptions{
		HTTPHeader: http.Header{"Cookie": {strings.Join(cookies, "; ")}, "Origin": {b.base}},
	})
	return conn, err
}

func readControl(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	kind, data, err := conn.Read(c)
	if err != nil || kind != websocket.MessageText {
		t.Fatalf("control frame: %v %v", kind, err)
	}
	var m map[string]any
	json.Unmarshal(data, &m)
	return m
}

func readUntil(t *testing.T, conn *websocket.Conn, want string) string {
	t.Helper()
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var got strings.Builder
	for {
		kind, data, err := conn.Read(c)
		if err != nil {
			t.Fatalf("waiting for %q, got %q: %v", want, got.String(), err)
		}
		if kind == websocket.MessageBinary {
			got.Write(data)
			if strings.Contains(got.String(), want) {
				return got.String()
			}
		}
	}
}

func TestTheTerminalBridgesTheBrowserToTheAgent(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	r.fakes["web"].SetAgent(agent("coder-1", "operator"))
	root := r.browser()
	root.signIn("admin")
	path := "/p/" + r.id("web") + "/a/" + fake.IDOf("coder-1") + "/terminal"

	writer, err := root.dial(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.CloseNow()
	writer.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":100,"rows":30}`))
	readUntil(t, writer, "attached to web/coder-1 (100x30)")
	writer.Write(ctx, websocket.MessageBinary, []byte("hello\r"))
	readUntil(t, writer, "you said: hello")
	writer.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":120,"rows":40}`))
	readUntil(t, writer, "resized to 120x40")

	// the agent says who is at the terminal
	if _, v := root.get("/p/" + r.id("web") + "/a/" + fake.IDOf("coder-1")); !isActor(at(v, "agent", "holder"), "user", "admin") {
		t.Errorf("presence missing: %v", v)
	}

	// a second person is told it is in use, and may take it over
	alice := r.browser()
	alice.signIn("alice")
	r.store.SetRole(ctx, r.id("web"), r.userID("alice"), rbac.Admin)
	busy, err := alice.dial(path)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.CloseNow()
	if m := readControl(t, busy); m["type"] != "busy" || !isActor(m["holder"], "user", "admin") {
		t.Errorf("the second terminal should be refused: %v", m)
	}
	taker, err := alice.dial(path + "?takeover=1")
	if err != nil {
		t.Fatal(err)
	}
	defer taker.CloseNow()
	taker.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":80,"rows":24}`))
	readUntil(t, taker, "attached to web/coder-1 (80x24)")
	if m := readControl(t, writer); m["type"] != "taken" || !isActor(m["holder"], "user", "alice") {
		t.Errorf("the first terminal should be told: %v", m)
	}
	taker.Write(ctx, websocket.MessageBinary, []byte("mine\r"))
	readUntil(t, taker, "you said: mine")
}

func TestTheTerminalRefusesWhatTheAPIRefuses(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	r.fakes["web"].SetAgent(agent("coder-1", "operator"))
	r.browser().signIn("admin")
	eve := r.browser()
	eve.signIn("eve")
	if _, err := eve.dial("/p/" + r.id("web") + "/a/" + fake.IDOf("coder-1") + "/terminal"); err == nil {
		t.Error("a person without a role opened a terminal")
	}
	anon := r.browser()
	if _, err := anon.dial("/p/" + r.id("web") + "/a/" + fake.IDOf("coder-1") + "/terminal"); err == nil {
		t.Error("an anonymous visitor opened a terminal")
	}
	// another origin is refused even with a valid cookie
	root := r.browser()
	root.signIn("admin")
	u, _ := url.Parse(root.base)
	var cookies []string
	for _, c := range root.client.Jar.Cookies(u) {
		cookies = append(cookies, c.Name+"="+c.Value)
	}
	_, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(root.base, "http")+"/api/v1/p/"+r.id("web")+"/a/"+fake.IDOf("coder-1")+"/terminal", &websocket.DialOptions{
		HTTPHeader: http.Header{"Cookie": {strings.Join(cookies, "; ")}, "Origin": {"https://evil.example"}},
	})
	if err == nil {
		t.Error("a cross-origin websocket was accepted")
	}
}

func TestALinkFollowedFromAnotherSiteTakesNoTerminal(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	r.fakes["web"].SetAgent(agent("coder-1", "operator"))
	holder := r.browser()
	holder.signIn("admin")
	path := "/p/" + r.id("web") + "/a/" + fake.IDOf("coder-1") + "/terminal"
	term, err := holder.dial(path)
	if err != nil {
		t.Fatal(err)
	}
	defer term.CloseNow()
	term.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":80,"rows":24}`))
	readUntil(t, term, "attached to web/coder-1")

	// what a browser sends for a top-level link: the cookie, no Origin, no Upgrade
	if code, _ := holder.get(path + "?takeover=1"); code != 403 {
		t.Errorf("a plain GET of the terminal = %d", code)
	}
	if _, v := holder.get("/p/" + r.id("web") + "/a/" + fake.IDOf("coder-1")); !isActor(at(v, "agent", "holder"), "user", "admin") {
		t.Errorf("the seat changed: %v", v)
	}
	term.Write(ctx, websocket.MessageBinary, []byte("still here\r"))
	readUntil(t, term, "you said: still here")
	_, audit := holder.get("/p/" + r.id("web") + "/audit")
	attached := 0
	for _, e := range list(audit, "entries") {
		if e["action"] == "agent.attach" {
			attached++
		}
	}
	if attached != 1 {
		t.Errorf("the plain GET was audited as an attach: %v", audit)
	}
}

func TestSpecAndLogsAreReadOnlyText(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	r.fakes["web"].SetAgent(agent("coder-1", "operator"))
	b := r.browser()
	b.signIn("admin")
	if _, v := b.get("/p/" + r.id("web") + "/spec"); !strings.Contains(v["text"].(string), "name: web") {
		t.Errorf("spec: %v", v)
	}
	if _, v := b.get("/p/" + r.id("web") + "/a/" + fake.IDOf("coder-1") + "/logs"); !strings.Contains(v["text"].(string), "log of coder-1") {
		t.Errorf("logs: %v", v)
	}
}

func TestTheProjectSaysItsSpecHashSoThePageReadsTheTemplatesAgain(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	b := r.browser()
	b.signIn("admin")
	spec := func() any {
		_, v := b.get("/p/" + r.id("web"))
		return v["specHash"]
	}
	r.fakes["web"].SetPublished(links.Published{Templates: map[string]string{"coder": "hash-1"}, Spec: "spec-1"})
	if got := spec(); got != "spec-1" {
		t.Fatalf("specHash = %v", got)
	}
	r.fakes["web"].SetPublished(links.Published{Templates: map[string]string{"coder": "hash-1"}, Spec: "spec-2"})
	if got := spec(); got != "spec-2" {
		t.Errorf("specHash after an egress change = %v", got)
	}
}

func TestAuditListsRefusals(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	r.fakes["web"].SetAgent(agent("coder-1", "operator"))
	root := r.browser()
	root.signIn("admin")
	alice := r.browser()
	alice.signIn("alice")
	r.store.SetRole(ctx, r.id("web"), r.userID("alice"), rbac.User)
	alice.post("/p/"+r.id("web")+"/a/"+fake.IDOf("coder-1")+"/rm", nil)
	_, v := root.get("/p/" + r.id("web") + "/audit")
	var refused map[string]any
	for _, e := range list(v, "entries") {
		if e["allowed"] == false {
			refused = e
		}
	}
	if refused == nil || refused["action"] != "agent.rm" || !isActor(refused["actor"], "user", "alice") || !isAgent(refused["agent"], fake.IDOf("coder-1"), "coder-1") {
		t.Errorf("audit = %v", v)
	}
}

func TestTheSessionSaysTheHubVersion(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.signIn("admin")
	if status, session := b.get("/session"); status != 200 || session["version"] != version.Version {
		t.Errorf("session = %d %v, want version %q", status, session, version.Version)
	}
}

// isActor says an actor of the API is of that kind and, when name is not empty, has that name; a user's carries an id, never a name alone.
func isActor(v any, kind, name string) bool {
	a, ok := v.(map[string]any)
	if !ok || a["kind"] != kind || (name != "" && a["name"] != name) {
		return false
	}
	if kind == "user" {
		id, _ := a["id"].(string)
		return id != ""
	}
	return true
}

// isAgent says v is an agent reference with that id ("" for one a spawn has not made yet) and name.
func isAgent(v any, id, name string) bool {
	a, ok := v.(map[string]any)
	got, _ := a["id"].(string)
	return ok && a["kind"] == "agent" && got == id && a["name"] == name
}

func TestASpawnGivesAnAgentItsGitIdentityAndTheDetailsShowItReadOnly(t *testing.T) {
	r := newRig(t)
	r.link("web", "coder")
	b := r.browser()
	b.signIn("admin")
	path := "/p/" + r.id("web")

	for _, bad := range []json_{
		{"template": "coder", "name": "a", "gitName": "Ada"},
		{"template": "coder", "name": "b", "gitName": "Ada\nLovelace", "gitEmail": "ada@example.com"},
		{"template": "coder", "name": "c", "gitName": "Ada", "gitEmail": "not-an-email"},
	} {
		if code, out := b.post(path+"/spawn", bad); code != http.StatusBadRequest || out["code"] != "bad_request" || out["message"] == "" {
			t.Errorf("spawn %v = %d %v, want 400", bad, code, out)
		}
	}
	if len(r.fakes["web"].Spawns()) != 0 {
		t.Fatalf("a malformed identity reached the project: %+v", r.fakes["web"].Spawns())
	}

	code, out := b.post(path+"/spawn", json_{"template": "coder", "name": "ada", "gitName": " Ada Lovelace ", "gitEmail": "ada@example.com", "gitCoAuthor": true})
	if code != http.StatusAccepted {
		t.Fatalf("spawn = %d %v", code, out)
	}
	r.hub.WaitForTasks()
	got := r.fakes["web"].Spawns()
	if len(got) != 1 || got[0].GitName != "Ada Lovelace" || got[0].GitEmail != "ada@example.com" || !got[0].GitCoAuthor {
		t.Fatalf("the project was asked %+v", got)
	}

	var agent map[string]any
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, page := b.get(path)
		for _, a := range list(page, "agents") {
			if a["name"] == "ada" {
				agent = a
			}
		}
		if agent != nil && agent["state"] == "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if agent == nil || at(agent, "gitIdentity", "name") != "Ada Lovelace" || at(agent, "gitIdentity", "email") != "ada@example.com" ||
		at(agent, "gitIdentity", "coAuthor") != true {
		t.Fatalf("the agent's details = %v", agent)
	}
	id, _ := agent["id"].(string)
	_, answer := b.get(path + "/a/" + id)
	if at(answer, "agent", "gitIdentity", "name") != "Ada Lovelace" || at(answer, "agent", "gitIdentity", "coAuthor") != true {
		t.Errorf("the agent page = %v", answer)
	}

	// the identity stays with the agent's history after it is removed
	if code, _ := b.post(path+"/a/"+id+"/rm", nil); code != http.StatusAccepted {
		t.Fatalf("rm = %d", code)
	}
	r.hub.WaitForTasks()
	_, gone := b.get(path + "/a/" + id)
	if at(gone, "agent", "gitIdentity", "name") != "Ada Lovelace" || at(gone, "agent", "gitIdentity", "email") != "ada@example.com" ||
		at(gone, "agent", "removedAt") == nil {
		t.Errorf("the removed agent = %v", gone)
	}
}
