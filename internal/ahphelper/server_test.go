// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package ahphelper

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/egzo-ai/egzo/internal/ahp"
)

const testToken = "secret-token"

// Path is where the adapter serves AHP in these tests.
const Path = "/ahp"

// hub is a client of the adapter the way the hub is: through `egzo agent ahp` (ahp.Bridge) and the link's filter.
type hub struct {
	t      *testing.T
	in     *io.PipeWriter
	lines  chan map[string]any
	filter *ahp.Filter
	next   int
	// backlog is what arrived while waiting for something else
	backlog []map[string]any
}

func connect(t *testing.T, h *Host, readOnly bool) *hub {
	t.Helper()
	server := httptest.NewServer(h.Handler(testToken, Path))
	t.Cleanup(server.Close)
	mainFile := filepath.Join(t.TempDir(), "main-session")
	os.WriteFile(mainFile, []byte(testSession+"\n"), 0o644)
	url := "ws" + strings.TrimPrefix(server.URL, "http") + Path
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); inW.Close() })
	go func() { _ = ahp.Bridge(ctx, url, testToken, mainFile, inR, outW); outW.Close() }()
	c := &hub{t: t, in: inW, lines: make(chan map[string]any, 1000), filter: &ahp.Filter{ReadOnly: readOnly}}
	go func() {
		scanner := bufio.NewScanner(outR)
		scanner.Buffer(make([]byte, 64<<10), ahp.MaxMessage)
		for scanner.Scan() {
			passed := c.filter.FromServer(scanner.Bytes())
			if passed == nil {
				continue
			}
			var m map[string]any
			if json.Unmarshal(passed, &m) == nil {
				c.lines <- m
			}
		}
		close(c.lines)
	}()
	return c
}

// send passes a line through the filter, as the link does; a refused request is answered by the filter.
func (c *hub) send(m map[string]any) {
	data, _ := json.Marshal(m)
	forward, reply := c.filter.FromClient(data)
	if reply != nil {
		var r map[string]any
		_ = json.Unmarshal(reply, &r)
		c.lines <- r
	}
	if forward != nil {
		c.in.Write(append(forward, '\n'))
	}
}

func (c *hub) ask(method string, params map[string]any) map[string]any {
	c.t.Helper()
	c.next++
	id := float64(c.next)
	c.send(map[string]any{"jsonrpc": "2.0", "id": c.next, "method": method, "params": params})
	return c.wait(method, func(m map[string]any) bool { return m["id"] == id })
}

func (c *hub) wait(what string, match func(map[string]any) bool) map[string]any {
	c.t.Helper()
	for i, m := range c.backlog {
		if match(m) {
			c.backlog = append(c.backlog[:i:i], c.backlog[i+1:]...)
			return m
		}
	}
	timeout := time.After(10 * time.Second)
	for {
		select {
		case m, ok := <-c.lines:
			if !ok {
				c.t.Fatalf("closed while waiting for %s", what)
			}
			if match(m) {
				return m
			}
			c.backlog = append(c.backlog, m)
		case <-timeout:
			c.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (c *hub) action(kind string) map[string]any {
	c.t.Helper()
	return c.wait(kind, func(m map[string]any) bool {
		params, _ := m["params"].(map[string]any)
		action, _ := params["action"].(map[string]any)
		return m["method"] == "action" && action["type"] == kind
	})["params"].(map[string]any)
}

var initialize = map[string]any{"channel": ahp.RootChannel, "clientId": "hub-1", "protocolVersions": []any{"1.0.0"}, "initialSubscriptions": []any{ahp.RootChannel}}

func TestTheHubReachesTheChatThroughTheBridgeAndTheFilter(t *testing.T) {
	h, ty := newHost(t)
	h.Events("b1", 0, []Event{{Kind: "ready", Provider: "claude-code", Session: testSession},
		{Kind: "prompt", Text: "explain the parser", Origin: "composer"},
		{Kind: "turnStart", TurnID: "cc-1", Text: "explain the parser"},
		{Kind: "text", TurnID: "cc-1", Step: 0, Block: 0, Text: "It is recursive descent."},
		{Kind: "turnEnd", TurnID: "cc-1", Reason: "complete", DurationMs: 800}})
	c := connect(t, h, false)

	result := c.ask("initialize", initialize)["result"].(map[string]any)
	if result["protocolVersion"] != "1.0.0" || result["serverInfo"].(map[string]any)["name"] != "egzo-ahp-helper" {
		t.Errorf("initialize = %v", result)
	}
	note := c.wait("the main session", func(m map[string]any) bool { return m["method"] == ahp.MainSessionMethod })
	main := ahp.SessionURIs(testSession)
	if p := note["params"].(map[string]any); p["session"] != main.Session || p["chat"] != main.Chat {
		t.Fatalf("main session = %v", p)
	}
	list := c.ask("listSessions", map[string]any{})["result"].(map[string]any)["items"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["resource"] != main.Session || list[0].(map[string]any)["provider"] != "claude-code" {
		t.Errorf("sessions = %v", list)
	}
	snap := c.ask("subscribe", map[string]any{"channel": main.Chat})["result"].(map[string]any)["snapshot"].(map[string]any)
	turns := snap["state"].(map[string]any)["turns"].([]any)
	if len(turns) != 1 || turns[0].(map[string]any)["message"].(map[string]any)["text"] != "explain the parser" {
		t.Fatalf("snapshot = %v", snap)
	}
	c.ask("subscribe", map[string]any{"channel": main.Session})

	// a prompt: echoed with the client's origin, put in the TUI's prompt box and submitted
	m := newMod(t, h)
	c.send(map[string]any{"jsonrpc": "2.0", "method": "dispatchAction", "params": map[string]any{"channel": main.Chat, "clientSeq": 1,
		"action": map[string]any{"type": "chat/turnStarted", "turnId": "t-2", "message": map[string]any{"text": "and the lexer?", "origin": map[string]any{"kind": "user"}}}}})
	started := c.action("chat/turnStarted")
	if started["action"].(map[string]any)["turnId"] != "t-2" || started["origin"].(map[string]any)["clientId"] != "hub-1" {
		t.Errorf("started = %v", started)
	}
	eventually(t, "submitted", func() bool { e, _ := ty.count(); return e == 1 })
	typedTurn(m, "cc-2", "and the lexer?")
	m.send(Event{Kind: "text", TurnID: "cc-2", Step: 0, Block: 0, Text: "A "}, Event{Kind: "text", TurnID: "cc-2", Step: 0, Block: 0, Text: "table."})
	c.action("chat/responsePart")
	if delta := c.action("chat/delta")["action"].(map[string]any); delta["content"] != "table." || delta["turnId"] != "t-2" {
		t.Errorf("the answer streams to the hub: %v", delta)
	}
	m.send(Event{Kind: "turnEnd", TurnID: "cc-2", Reason: "answer"})
	c.action("chat/turnComplete")

	// what the filter refuses never reaches the adapter
	refused := c.ask("resourceRead", map[string]any{"uri": "file:///etc/passwd"})
	if refused["error"] == nil {
		t.Errorf("resourceRead = %v", refused)
	}
	// and what it lets through that the adapter does not serve is an error, not silence
	if got := c.ask("subscribe", map[string]any{"channel": ahp.RootChannel})["result"]; got == nil {
		t.Error("the root channel can be subscribed to")
	}
}

func TestAClientThatReconnectsGetsWhatItMissed(t *testing.T) {
	h, _ := newHost(t)
	h.Events("b1", 0, []Event{{Kind: "ready", Provider: "claude-code", Session: testSession}})
	main := ahp.SessionURIs(testSession)
	first := connect(t, h, false)
	first.ask("initialize", initialize)
	first.wait("main", func(m map[string]any) bool { return m["method"] == ahp.MainSessionMethod })
	snap := first.ask("subscribe", map[string]any{"channel": main.Chat})["result"].(map[string]any)["snapshot"].(map[string]any)
	seen := int(snap["fromSeq"].(float64))
	h.Events("b1", 0, []Event{
		{Kind: "prompt", Text: "while away", Origin: "composer"},
		{Kind: "turnStart", TurnID: "cc-1", Text: "while away"},
		{Kind: "usage", TurnID: "cc-1", Step: 0, Usage: usage(20)},
		{Kind: "text", TurnID: "cc-1", Step: 0, Block: 0, Text: "done"},
	})

	again := connect(t, h, false)
	again.wait("main", func(m map[string]any) bool { return m["method"] == ahp.MainSessionMethod })
	result := again.ask("reconnect", map[string]any{"channel": ahp.RootChannel, "clientId": "hub-1", "lastSeenServerSeq": seen,
		"subscriptions": []any{main.Chat}})["result"].(map[string]any)
	if result["type"] != "replay" {
		t.Fatalf("a known client gets a replay: %v", result)
	}
	kinds := []string{}
	for _, a := range result["actions"].([]any) {
		kinds = append(kinds, a.(map[string]any)["action"].(map[string]any)["type"].(string))
	}
	if strings.Join(kinds, " ") != "chat/turnStarted chat/usage chat/responsePart" {
		t.Errorf("replayed = %v", kinds)
	}
	stranger := connect(t, h, false)
	stranger.wait("main", func(m map[string]any) bool { return m["method"] == ahp.MainSessionMethod })
	result = stranger.ask("reconnect", map[string]any{"channel": ahp.RootChannel, "clientId": "someone-else", "lastSeenServerSeq": 0,
		"subscriptions": []any{main.Chat}})["result"].(map[string]any)
	if result["type"] != "snapshot" || len(result["snapshots"].([]any)) != 1 {
		t.Errorf("an unknown client gets snapshots: %v", result)
	}
}

// A replay is what was sent, not what the turn became since: a part that held its later deltas too would show their text twice (#587).
func TestAReplayIsWhatWasSentLive(t *testing.T) {
	h, _ := newHost(t)
	h.Events("b1", 0, []Event{{Kind: "ready", Provider: "claude-code", Session: testSession}})
	main := ahp.SessionURIs(testSession)
	first := connect(t, h, false)
	first.ask("initialize", initialize)
	first.wait("main", func(m map[string]any) bool { return m["method"] == ahp.MainSessionMethod })
	snap := first.ask("subscribe", map[string]any{"channel": main.Chat})["result"].(map[string]any)["snapshot"].(map[string]any)
	seen := int(snap["fromSeq"].(float64))
	h.Events("b1", 0, []Event{
		{Kind: "prompt", Text: "tell me", Origin: "composer"},
		{Kind: "turnStart", TurnID: "cc-1", Text: "tell me"},
		{Kind: "thinking", TurnID: "cc-1", Step: 0, Block: 0, Text: "a st"},
		{Kind: "thinking", TurnID: "cc-1", Step: 0, Block: 0, Text: "ory"},
		{Kind: "text", TurnID: "cc-1", Step: 0, Block: 1, Text: "Once up"},
		{Kind: "text", TurnID: "cc-1", Step: 0, Block: 1, Text: "on a "},
		{Kind: "text", TurnID: "cc-1", Step: 0, Block: 1, Text: "time"},
		{Kind: "tool", TurnID: "cc-1", Step: 0, Block: 2, ID: "toolu_1", Name: "Bash"},
		{Kind: "toolCall", ID: "toolu_1", Tool: "Bash", Input: input(map[string]any{"command": "ls"}), Display: "Shell", Invocation: "Run `ls`", Past: "Ran `ls`"},
		{Kind: "toolResult", ID: "toolu_1", Tool: "Bash", Text: "ok"},
		{Kind: "text", TurnID: "cc-1", Step: 1, Block: 0, Text: "The "},
		{Kind: "text", TurnID: "cc-1", Step: 1, Block: 0, Text: "end."},
	})
	last := 0
	for _, e := range actions(h) {
		if e.Channel == main.Chat {
			last = e.ServerSeq
		}
	}
	live := []any{}
	for len(live) == 0 || int(live[len(live)-1].(map[string]any)["serverSeq"].(float64)) < last {
		m := first.wait("an action", func(m map[string]any) bool { return m["method"] == "action" })
		if m["params"].(map[string]any)["channel"] == main.Chat {
			live = append(live, m["params"])
		}
	}

	for missed := range live { // cut after each action
		from := seen
		if missed > 0 {
			from = int(live[missed-1].(map[string]any)["serverSeq"].(float64))
		}
		again := connect(t, h, false)
		again.wait("main", func(m map[string]any) bool { return m["method"] == ahp.MainSessionMethod })
		result := again.ask("reconnect", map[string]any{"channel": ahp.RootChannel, "clientId": "hub-1", "lastSeenServerSeq": from,
			"subscriptions": []any{main.Chat}})["result"].(map[string]any)
		if result["type"] != "replay" || !reflect.DeepEqual(result["actions"], live[missed:]) {
			t.Fatalf("cut after %d actions, the replay is not what was sent:\n%v\nwant\n%v", missed, result["actions"], live[missed:])
		}
	}
	text := map[string]string{}
	for _, a := range live {
		switch action := a.(map[string]any)["action"].(map[string]any); action["type"] {
		case "chat/responsePart":
			part := action["part"].(map[string]any)
			text[part["id"].(string)], _ = part["content"].(string)
		case "chat/delta", "chat/reasoning":
			text[action["partId"].(string)] += action["content"].(string)
		}
	}
	joined := fmt.Sprint(text)
	if !strings.Contains(joined, "Once upon a time") || !strings.Contains(joined, "The end.") || strings.Count(joined, "time") != 1 {
		t.Errorf("the parts put together = %v", text)
	}
}

func TestAWatchingClientCannotActInTheChat(t *testing.T) {
	h, _ := newHost(t)
	h.Events("b1", 0, []Event{{Kind: "ready", Provider: "claude-code", Session: testSession}})
	c := connect(t, h, true)
	c.ask("initialize", initialize)
	c.wait("main", func(m map[string]any) bool { return m["method"] == ahp.MainSessionMethod })
	answer := c.ask("dispatchAction", map[string]any{"channel": ahp.SessionURIs(testSession).Chat, "clientSeq": 1,
		"action": map[string]any{"type": "chat/turnStarted", "turnId": "t", "message": map[string]any{"text": "hi"}}})
	if answer["error"] == nil {
		t.Errorf("answer = %v", answer)
	}
	time.Sleep(100 * time.Millisecond)
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.commands) != 0 || h.live != nil {
		t.Error("nothing is submitted for a client that watches")
	}
}

func TestTheServerAsksForTheToken(t *testing.T) {
	h, _ := newHost(t)
	server := httptest.NewServer(h.Handler(testToken, Path))
	defer server.Close()
	for _, path := range []string{Path} {
		req, _ := http.NewRequest(http.MethodGet, server.URL+path, nil)
		req.Header.Set("Authorization", "Bearer wrong")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s with the wrong token: %s", path, resp.Status)
		}
	}
}

// The extension reaches the helper over its Unix socket the way egzo's mod does: events, commands, answers.
func TestTheExtensionReachesTheHelperOverItsSocket(t *testing.T) {
	h, _ := newHost(t)
	socket := filepath.Join(t.TempDir(), "extension.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: h.ExtensionHandler()}
	go server.Serve(listener)
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	post := func(body string) {
		t.Helper()
		resp, err := client.Post("http://egzo-ahp-helper/events", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("events: %s", resp.Status)
		}
	}
	get := func(path string) map[string]any {
		t.Helper()
		resp, err := client.Get("http://egzo-ahp-helper" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}
	post(`{"boot":"b1","lost":0,"events":[{"seq":1,"kind":"prompt","text":"clean up","origin":"composer"},
		{"seq":2,"kind":"turnStart","turnId":"cc-1","text":"clean up"},
		{"seq":3,"kind":"toolCall","id":"toolu_1","tool":"Bash","display":"Shell","input":{"command":"rm -rf build"}},
		{"seq":4,"kind":"permission","id":"toolu_1","tool":"Bash","input":{"command":"rm -rf build"}}]}`)
	if tc := toolCall(t, h, "toolu_1"); tc["status"] != "pending-confirmation" {
		t.Fatalf("tool call = %v", tc)
	}
	answered := make(chan map[string]any, 1)
	go func() { answered <- get("/answer?boot=b1&id=toolu_1") }()
	time.Sleep(100 * time.Millisecond)
	h.Dispatch(map[string]any{"type": "chat/toolCallConfirmed", "turnId": "cc-1", "toolCallId": "toolu_1", "approved": true}, nil)
	if got := <-answered; got["answer"].(map[string]any)["approved"] != true {
		t.Errorf("answer = %v", got)
	}
	// a command waits for the extension's long poll
	h.mu.Lock()
	_, _, _ = h.enqueuePromptLocked("hello", "turn")
	h.mu.Unlock()
	commands := get("/commands?boot=b1&after=0")["commands"].([]any)
	if len(commands) != 1 || commands[0].(map[string]any)["op"] != "prompt" || commands[0].(map[string]any)["text"] != "hello" {
		t.Errorf("commands = %v", commands)
	}
	// nothing to do: an empty list once the long poll is over
	longPoll = 100 * time.Millisecond
	defer func() { longPoll = 20 * time.Second }()
	n := int(commands[0].(map[string]any)["n"].(float64))
	if got := get(fmt.Sprintf("/commands?boot=b1&after=%d", n))["commands"].([]any); len(got) != 0 {
		t.Errorf("commands = %v", got)
	}
	post(fmt.Sprintf(`{"boot":"b1","lost":0,"events":[{"seq":5,"kind":"commandResult","n":%d,"ok":true}]}`, n))
}
