// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package discordbridge is egzo-discord: the bridge between Discord and the hub's agents (docs/hub-bridges.md). An agent is added to a
// channel as a role people mention, which the bot creates and nobody holds. A mention of the role, a reply to what the agent posted, or a
// message in a thread it started goes to the agent; what the agent says to a person comes back where that person last talked to it,
// mentioning them, or by DM. The hub checks every message; the bridge vets Discord's side.
package discordbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egzo-ai/egzo/hub/internal/discord"
)

// Config is what the bridge is told at start.
type Config struct {
	Token  string // the bot's token
	Hub    *HubAPI
	State  *State
	Log    *slog.Logger
	API    string // Discord's API; a fake's in tests
	Bridge string // the bridge's name on the hub: discord
	// Retention is how long an agent that left its project keeps its roles and channels: re-creating an agent removes it and starts it
	// again under the same name, and it gets them back. AgentRetention by default.
	Retention time.Duration
	// SweepEvery is how often the bridge asks the hub which agents are still in their projects. SweepEvery by default.
	SweepEvery time.Duration
	// RetryFor is how long a post Discord did not take, and may take later, is tried again: inside the few minutes Discord remembers a
	// nonce. RetryFor by default. RetryBase is the first wait between tries, a second by default.
	RetryFor, RetryBase time.Duration
	// DeliverFor is how long what a person says, which may have reached the agent, is tried again with the same key before they are told
	// it was not confirmed. DeliverFor by default.
	DeliverFor time.Duration
}

// The defaults of Config.Retention and Config.SweepEvery.
const (
	AgentRetention = 7 * 24 * time.Hour
	SweepEvery     = 10 * time.Minute
	RetryFor       = 2 * time.Minute
	DeliverFor     = time.Minute
)

// Bridge is egzo-discord.
type Bridge struct {
	cfg   Config
	rest  *discord.REST
	hub   *HubAPI
	state *State
	log   *slog.Logger

	mu       sync.Mutex
	app      discord.Snowflake
	accounts map[discord.Snowflake]Account // by Discord id
	roles    map[discord.Snowflake]map[discord.Snowflake]discord.Role
	channels map[discord.Snowflake]discord.Channel
	hinted   map[discord.Snowflake]time.Time // people told to link their account, and when
	asked    map[discord.Snowflake]time.Time // people the hub was asked about, and when
	noted    map[discord.Snowflake]time.Time // people told how to talk to an agent in a DM, and when
	noDMs    map[discord.Snowflake]time.Time // people whose DMs Discord refused, and when
	running  int                             // interactions being worked on
	runs     map[discord.Snowflake]int       // and how many of them each person's are
	stopped  bool                            // Run is returning

	work    sync.WaitGroup // the interactions' goroutines
	agentMu sync.Mutex     // adding and removing agents, one at a time: two adds of an agent would make two roles
}

// Interactions are worked on beside the gateway's events, not in their line: Discord waits 3 seconds for an answer. These bound how many,
// in all and for each person; one more is answered at once that the bridge is busy.
const (
	maxInteractions      = 16
	maxPersonal          = 2
	autocompleteDeadline = 2500 * time.Millisecond // the hub's answer to an autocomplete must leave time to send it within Discord's 3 s
	busyDeadline         = 3 * time.Second
)

// New makes the bridge.
func New(cfg Config) *Bridge {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.API == "" {
		cfg.API = discord.DefaultURL
	}
	if cfg.Bridge == "" {
		cfg.Bridge = "discord"
	}
	if cfg.Retention <= 0 {
		cfg.Retention = AgentRetention
	}
	if cfg.SweepEvery <= 0 {
		cfg.SweepEvery = SweepEvery
	}
	if cfg.RetryFor <= 0 {
		cfg.RetryFor = RetryFor
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = time.Second
	}
	if cfg.DeliverFor <= 0 {
		cfg.DeliverFor = DeliverFor
	}
	return &Bridge{cfg: cfg, rest: discord.NewREST(cfg.Token, cfg.API, nil), hub: cfg.Hub, state: cfg.State, log: cfg.Log,
		accounts: map[discord.Snowflake]Account{}, roles: map[discord.Snowflake]map[discord.Snowflake]discord.Role{},
		channels: map[discord.Snowflake]discord.Channel{}, hinted: map[discord.Snowflake]time.Time{}, asked: map[discord.Snowflake]time.Time{},
		noted: map[discord.Snowflake]time.Time{}, noDMs: map[discord.Snowflake]time.Time{},
		runs: map[discord.Snowflake]int{}}
}

// Run keeps the bridge up until ctx ends, or Discord refuses the bot in a way that trying again cannot fix.
func (b *Bridge) Run(ctx context.Context) error {
	app, err := b.rest.Application(ctx)
	if err != nil {
		return fmt.Errorf("discord: %w", err)
	}
	gw, err := b.rest.GatewayBot(ctx)
	if err != nil {
		return fmt.Errorf("discord: %w", err)
	}
	b.mu.Lock()
	b.app = app.ID
	b.mu.Unlock()
	defer b.work.Wait() // after cancel, below: the interactions end with ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer func() {
		b.mu.Lock()
		b.stopped = true // no interaction starts once Run waits for those that did
		b.mu.Unlock()
	}()
	events := make(chan discord.Event, 256)
	handler := func(e discord.Event) {
		if e.Type == "INTERACTION_CREATE" { // not in line behind the other events: Discord waits 3 seconds for an answer
			var i discord.Interaction
			if json.Unmarshal(e.Data, &i) == nil {
				b.start(ctx, i)
			}
			return
		}
		select {
		case events <- e:
		case <-ctx.Done():
		}
	}
	gateway := &discord.Gateway{Token: b.cfg.Token, Intents: discord.IntentGuilds | discord.IntentGuildMessages | discord.IntentDirectMessages | discord.IntentMessageContent,
		URL: gw.URL, Handler: handler, Log: b.log, Sessions: b.rest.GatewayBot}
	failed := make(chan error, 1)
	go func() { failed <- gateway.Run(ctx) }()
	go b.outbound(ctx)
	go b.tidy(ctx)
	go b.keep(ctx)
	b.log.Info("egzo-discord is up", "application", app.Name)
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			return err
		case e := <-events:
			b.handle(ctx, e)
		}
	}
}

// tidy forgets posts nobody will reply to any more.
func (b *Bridge) tidy(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		_ = b.state.PurgePosts(ctx, time.Now().Add(-30*24*time.Hour))
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// keep asks the hub, every SweepEvery, which agents with a role are still in their projects. One that is back gets its roles again at
// once; one that is gone is marked, which covers a removal the hub never told (it was down, or the project's link was); and one gone for
// longer than Retention loses its roles. An agent the hub cannot say about keeps them: its project is offline, or the hub just started.
func (b *Bridge) keep(ctx context.Context) {
	tick := time.NewTicker(b.cfg.SweepEvery)
	defer tick.Stop()
	for {
		if err := b.sweep(ctx); err != nil && ctx.Err() == nil {
			b.log.Warn("ask the hub which agents are still in their projects", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// presenceBatch is how many agents one call asks the hub about.
const presenceBatch = 1000

func (b *Bridge) sweep(ctx context.Context) error {
	kept, err := b.state.KeptAgents(ctx)
	if err != nil {
		return err
	}
	absent := map[[2]string]bool{}
	for len(kept) > 0 {
		n := min(len(kept), presenceBatch)
		refs := make([]AgentRef, n)
		for i, pa := range kept[:n] {
			refs[i] = AgentRef{Project: pa[0], Agent: pa[1]}
		}
		kept = kept[n:]
		list, err := b.hub.Presence(ctx, refs)
		if err != nil {
			return err
		}
		for _, p := range list {
			switch p.State {
			case Present:
				_ = b.state.MarkBack(ctx, p.Project, p.Agent)
			case Absent:
				absent[[2]string{p.Project, p.Agent}] = true
				_ = b.state.MarkGone(ctx, p.Project, p.Agent, time.Now())
			}
		}
	}
	b.agentMu.Lock() // an add marks an agent back: not between reading what expired and deleting it
	defer b.agentMu.Unlock()
	expired, err := b.state.GoneBefore(ctx, time.Now().Add(-b.cfg.Retention))
	if err != nil {
		return err
	}
	for _, a := range expired {
		if absent[[2]string{a.Project, a.Agent}] { // the hub said so just now: an agent back since keeps its role
			b.dropRole(ctx, a, "egzo: the agent left its project more than "+days(b.cfg.Retention)+" ago")
		}
	}
	return nil
}

// days writes a retention: in days when it is whole days.
func days(d time.Duration) string {
	if d >= 24*time.Hour && d%(24*time.Hour) == 0 {
		return strconv.Itoa(int(d/(24*time.Hour))) + " days"
	}
	return d.String()
}

func (b *Bridge) refreshAccounts(ctx context.Context) error {
	list, err := b.hub.Accounts(ctx)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.accounts = map[discord.Snowflake]Account{}
	for _, a := range list {
		b.accounts[discord.Snowflake(a.Account)] = a
	}
	return nil
}

// handle is one gateway event.
func (b *Bridge) handle(ctx context.Context, e discord.Event) {
	switch e.Type {
	case "GUILD_CREATE":
		var g discord.Guild
		if json.Unmarshal(e.Data, &g) != nil || g.Unavailable {
			return
		}
		b.mu.Lock()
		b.roles[g.ID] = map[discord.Snowflake]discord.Role{}
		for _, r := range g.Roles {
			b.roles[g.ID][r.ID] = r
		}
		for _, c := range append(g.Channels, g.Threads...) {
			c.GuildID = g.ID
			b.channels[c.ID] = c
		}
		app := b.app
		b.mu.Unlock()
		if err := b.rest.SetGuildCommands(ctx, app, g.ID, commands()); err != nil {
			b.log.Warn("register the commands", "guild", g.Name, "err", err)
		}
		b.log.Info("in a guild", "guild", g.Name, "id", g.ID)
	case "GUILD_ROLE_CREATE", "GUILD_ROLE_UPDATE":
		var d struct {
			GuildID discord.Snowflake `json:"guild_id"`
			Role    discord.Role      `json:"role"`
		}
		if json.Unmarshal(e.Data, &d) == nil {
			b.mu.Lock()
			if b.roles[d.GuildID] == nil {
				b.roles[d.GuildID] = map[discord.Snowflake]discord.Role{}
			}
			b.roles[d.GuildID][d.Role.ID] = d.Role
			b.mu.Unlock()
		}
	case "GUILD_ROLE_DELETE":
		var d struct {
			GuildID discord.Snowflake `json:"guild_id"`
			RoleID  discord.Snowflake `json:"role_id"`
		}
		if json.Unmarshal(e.Data, &d) == nil {
			b.mu.Lock()
			delete(b.roles[d.GuildID], d.RoleID)
			b.mu.Unlock()
			_ = b.state.RemoveAgent(ctx, d.GuildID, d.RoleID) // somebody deleted an agent's role: it is out of the guild
		}
	case "CHANNEL_CREATE", "CHANNEL_UPDATE", "THREAD_CREATE", "THREAD_UPDATE":
		var c discord.Channel
		if json.Unmarshal(e.Data, &c) != nil {
			return
		}
		b.mu.Lock()
		b.channels[c.ID] = c
		b.mu.Unlock()
		if c.Obfuscated() { // the bot can no longer see it: the agents in it leave
			if _, err := b.state.RemoveChannel(ctx, c.GuildID, c.ID); err == nil {
				b.log.Warn("lost a channel the bot cannot view any more: its agents left it", "guild", c.GuildID, "channel", c.ID)
			}
		}
	case "CHANNEL_DELETE", "THREAD_DELETE":
		var c discord.Channel
		if json.Unmarshal(e.Data, &c) == nil {
			b.mu.Lock()
			delete(b.channels, c.ID)
			b.mu.Unlock()
			_, _ = b.state.RemoveChannel(ctx, c.GuildID, c.ID)
		}
	case "MESSAGE_CREATE":
		var m discord.Message
		if json.Unmarshal(e.Data, &m) == nil {
			b.onMessage(ctx, m)
		}
	}
}

// place is the channel an agent is added to for a message in channel: the channel, or a thread's parent.
func (b *Bridge) place(channel discord.Snowflake) (discord.Snowflake, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.channels[channel]
	if ok && (c.Type == discord.ChannelPublicThread || c.Type == discord.ChannelPrivateThread) && c.ParentID != "" {
		return c.ParentID, true
	}
	return channel, false
}

func (b *Bridge) linked(user discord.Snowflake) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.accounts[user]
	return ok
}

// target is an agent a message goes to, and the question it answers if it is an answer.
type target struct {
	agent  Agent
	answer string
}

// onMessage sends a person's message to the agents it addresses: those whose role it mentions in a channel they are in, the agent whose
// message it replies to, or the agent of the thread it is in. Anything else is not for the bridge.
func (b *Bridge) onMessage(ctx context.Context, m discord.Message) {
	if m.Author.Bot {
		return
	}
	if m.GuildID == "" {
		b.onDM(ctx, m)
		return
	}
	place, inThread := b.place(m.ChannelID)
	var targets []target
	seen := map[string]bool{}
	add := func(t target) {
		key := t.agent.Project + "/" + t.agent.Agent
		if !seen[key] {
			seen[key] = true
			targets = append(targets, t)
		}
	}
	for _, role := range m.MentionRoles {
		a, ok, _ := b.state.AgentByRole(ctx, m.GuildID, role)
		if !ok {
			continue
		}
		if in, _ := b.state.InPlace(ctx, m.GuildID, role, place); in {
			add(target{agent: a})
		}
	}
	if m.MessageReference != nil && m.MessageReference.MessageID != "" {
		if p, ok, _ := b.state.PostOf(ctx, m.MessageReference.MessageID); ok {
			add(replyTo(p, m))
		}
	}
	if inThread {
		if p, ok, _ := b.state.PostOf(ctx, m.ChannelID); ok { // a thread started from a message has its id
			add(target{agent: Agent{Guild: p.Guild, Project: p.Project, Agent: p.Agent}})
		}
	}
	b.deliver(ctx, m, place, targets)
}

// replyTo is the agent a reply to one of its posts goes to: a reply to what it asked answers it, if the person it asked wrote it. Anyone
// else's is a message to the agent.
func replyTo(p Post, m discord.Message) target {
	t := target{agent: Agent{Guild: p.Guild, Project: p.Project, Agent: p.Agent}}
	if (p.Kind == "question" || p.Kind == "request") && p.Person == m.Author.ID {
		t.answer = p.Egzo
	}
	return t
}

// onDM is a message in the bot's DM with a person: a reply to what an agent posted there goes to it. There are no roles to mention in a
// DM, so anything else is told how.
func (b *Bridge) onDM(ctx context.Context, m discord.Message) {
	if m.MessageReference != nil && m.MessageReference.MessageID != "" {
		if p, ok, _ := b.state.PostOf(ctx, m.MessageReference.MessageID); ok && p.Channel == m.ChannelID {
			b.deliver(ctx, m, m.ChannelID, []target{replyTo(p, m)})
			return
		}
	}
	b.mu.Lock()
	last := b.noted[m.Author.ID]
	if time.Since(last) < 10*time.Minute {
		b.mu.Unlock()
		return
	}
	b.noted[m.Author.ID] = time.Now()
	b.mu.Unlock()
	b.say(ctx, m, "To talk to an agent here, reply to one of its messages.")
}

// deliver sends a person's message to its agents, and tells them of one the hub did not deliver. place is the channel the agents are in:
// the message's channel, or a thread's parent.
func (b *Bridge) deliver(ctx context.Context, m discord.Message, place discord.Snowflake, targets []target) {
	if len(targets) == 0 {
		return
	}
	if !b.known(ctx, m.Author.ID) {
		b.hint(ctx, m)
		return
	}
	text := strings.TrimSpace(stripRoles(m.Content, m.MentionRoles))
	if text == "" {
		return
	}
	for _, t := range targets {
		// The key is the Discord message: with more than one agent, the agent's name tells them apart. Each project keeps its own keys, so
		// two projects' agents of one name never meet.
		in := Inbound{Project: t.agent.Project, Agent: t.agent.Agent, Account: string(m.Author.ID), Text: text, Answer: t.answer, Key: string(m.ID)}
		if len(targets) > 1 {
			in.Key += ":" + t.agent.Agent
		}
		id, err := b.toHub(ctx, in)
		if errors.Is(err, ErrAnsweredAlready) {
			b.say(ctx, m, "You already answered **"+t.agent.Agent+"**: an answer is final.")
			continue
		}
		if err != nil {
			b.say(ctx, m, b.notDelivered(ctx, m.GuildID, t.agent.Project, t.agent.Agent, err))
			continue
		}
		_ = b.state.MarkBack(ctx, t.agent.Project, t.agent.Agent)
		if id != "" { // an answer has none: the question's post is already between them, here
			_ = b.state.AddPost(ctx, Post{Message: m.ID, Channel: m.ChannelID, Place: place, Guild: m.GuildID, Project: t.agent.Project, Agent: t.agent.Agent,
				Egzo: id, Person: m.Author.ID, Kind: "said"})
		}
	}
}

func offlineNote(err error) string {
	var nd ErrNotDelivered
	if errors.As(err, &nd) && nd.Offline {
		return ": its project is offline"
	}
	return ""
}

// goneNote says that an agent left its project, when the bridge knows it did: until when its role stays.
func (b *Bridge) goneNote(ctx context.Context, guild discord.Snowflake, project, agent string, err error) (string, bool) {
	if offlineNote(err) != "" {
		return "", false
	}
	a, ok, _ := b.state.AgentInGuild(ctx, guild, project, agent)
	if !ok || a.Gone.IsZero() {
		return "", false
	}
	return fmt.Sprintf("⚠️ **%s** is not running: it left its project. Its role stays until <t:%d:f>, for an agent re-created under the same name.",
		agent, a.Gone.Add(b.cfg.Retention).Unix()), true
}

// notDelivered is what a person is told of a message the hub did not deliver: that the agent left its project, when the bridge knows,
// that the project is offline, or nothing of why.
func (b *Bridge) notDelivered(ctx context.Context, guild discord.Snowflake, project, agent string, err error) string {
	if note, gone := b.goneNote(ctx, guild, project, agent, err); gone {
		return note
	}
	if hubAgain(err) {
		return "⚠️ Not confirmed: **" + agent + "**'s project did not answer in time. It may have arrived."
	}
	return "⚠️ Not delivered to **" + agent + "**" + offlineNote(err) + "."
}

// stripRoles takes the role mentions out of a text: the agent reads what the person said to it, not its own address.
func stripRoles(text string, roles []discord.Snowflake) string {
	for _, r := range roles {
		text = strings.ReplaceAll(text, "<@&"+string(r)+">", "")
	}
	return text
}

// known reports whether a person's account is linked. One the bridge does not know is asked of the hub once, at most every minute per
// person: the account may have been linked a moment ago.
func (b *Bridge) known(ctx context.Context, user discord.Snowflake) bool {
	if b.linked(user) {
		return true
	}
	b.mu.Lock()
	last := b.asked[user]
	if time.Since(last) < time.Minute {
		b.mu.Unlock()
		return false
	}
	b.asked[user] = time.Now()
	b.mu.Unlock()
	if err := b.refreshAccounts(ctx); err != nil {
		return false
	}
	return b.linked(user)
}

// hint tells a person who is not linked how to be, at most once in ten minutes.
func (b *Bridge) hint(ctx context.Context, m discord.Message) {
	b.mu.Lock()
	last := b.hinted[m.Author.ID]
	if time.Since(last) < 10*time.Minute {
		b.mu.Unlock()
		return
	}
	b.hinted[m.Author.ID] = time.Now()
	b.mu.Unlock()
	b.say(ctx, m, "To talk to agents, link your Discord account to your egzo hub user first: run `/egzo register`.")
}

// say replies to a message with plain text that pings nobody.
func (b *Bridge) say(ctx context.Context, m discord.Message, text string) {
	no := false
	_, err := b.rest.CreateMessage(ctx, m.ChannelID, discord.MessageCreate{Content: text, AllowedMentions: &discord.AllowedMentions{Parse: []string{}},
		MessageReference: &discord.MessageReference{MessageID: m.ID, FailIfNotExists: &no}})
	if err != nil {
		b.log.Warn("reply on discord", "err", err)
	}
}

// --- what agents say -------------------------------------------------------------------------------------------------------------

// outbound follows the hub's outbox, from where the bridge was, for as long as ctx lasts.
func (b *Bridge) outbound(ctx context.Context) {
	delay := time.Second
	for ctx.Err() == nil {
		began := time.Now()
		err := b.follow(ctx)
		if ctx.Err() != nil {
			return
		}
		b.log.Warn("the hub's stream ended, reading it again", "err", err)
		if time.Since(began) > time.Minute {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, time.Minute)
	}
}

// follow reads the linked accounts, then the outbox from the cursor. The hub names the account of each message it gives the bridge; the
// accounts are what the bridge checks people against when they talk. Reading them at every connection covers a hub that was not up yet
// when the bridge started, and one that comes back with accounts linked while it was away.
func (b *Bridge) follow(ctx context.Context) error {
	if err := b.refreshAccounts(ctx); err != nil {
		return fmt.Errorf("read the linked accounts: %w", err)
	}
	after, err := b.state.Cursor(ctx)
	if err != nil {
		return fmt.Errorf("read the cursor: %w", err)
	}
	return b.hub.Stream(ctx, after, func(e Event) error {
		b.outgoing(ctx, e)
		return b.state.SetCursor(ctx, e.Seq)
	})
}

// outgoing is one event of the outbox.
func (b *Bridge) outgoing(ctx context.Context, e Event) {
	switch e.Type {
	case "message":
		if strings.HasPrefix(e.From, "agent:") {
			_ = b.state.MarkBack(ctx, e.Project, e.Agent) // it speaks: it is there
		}
		if strings.HasPrefix(e.To, "user:") {
			b.post(ctx, e)
		}
	case "agent.removed": // or re-created: it keeps its roles for a while, in case it comes back under its name
		if err := b.state.MarkGone(ctx, e.Project, e.Agent, time.Now()); err != nil {
			b.log.Warn("mark an agent gone", "agent", e.Agent, "err", err)
		}
	case "project.removed":
		b.dropAgents(ctx, e.Project, "its project left the hub")
	case "account.linked", "account.unlinked":
		if err := b.refreshAccounts(ctx); err != nil {
			b.log.Warn("read the linked accounts", "err", err)
		}
	}
}

// dropAgents deletes the roles of a project's agents, everywhere: the project left the hub, and its agents never come back.
func (b *Bridge) dropAgents(ctx context.Context, project, why string) {
	list, err := b.state.AgentEverywhere(ctx, project, "")
	if err != nil {
		return
	}
	b.agentMu.Lock()
	defer b.agentMu.Unlock()
	for _, a := range list {
		b.dropRole(ctx, a, "egzo: "+why)
	}
}

// dropRole deletes an agent's role in a guild, and forgets it there. why is for Discord's audit log.
func (b *Bridge) dropRole(ctx context.Context, a Agent, why string) {
	if err := b.rest.DeleteRole(ctx, a.Guild, a.Role, why); err != nil {
		b.log.Warn("delete an agent's role", "agent", a.Agent, "err", err)
	}
	_ = b.state.RemoveAgent(ctx, a.Guild, a.Role)
	b.log.Info("an agent's role is deleted", "guild", a.Guild, "project", a.Project, "agent", a.Agent, "why", why)
}

// post shows what an agent says to a person, mentioning them. The hub gives the bridge only the messages it carries, with the person's
// account. Agents only answer: what they say is about a message, which is either one the bridge posted or the person wrote, or one from
// elsewhere (the hub, an unattended agent's task). It goes as a reply to that message when the person was part of it; otherwise where the
// person last talked to the agent; otherwise by DM. Never in another channel the agent is in: an agent can be in several servers, and the
// person in none of the others.
//
// Each part is posted with a nonce from the event's id, so a post Discord may have taken (a lost connection, a 500, a 504) is sent again
// without showing twice. What may pass later is tried again for RetryFor, holding the outbox where it is; what cannot, or does not pass in
// time, is reported to the hub, which tells the agent.
func (b *Bridge) post(ctx context.Context, e Event) {
	if e.Account == "" {
		return // the hub names the account of every message it gives a bridge
	}
	person := discord.Snowflake(e.Account)
	deadline := time.Now().Add(b.cfg.RetryFor)
	var where Post
	var found bool
	var reference *discord.MessageReference
	if e.Re != "" {
		if where, found, _ = b.state.PostFor(ctx, e.Re, person); found {
			no := false
			reference = &discord.MessageReference{MessageID: where.Message, FailIfNotExists: &no}
		}
	}
	if !found {
		where, found, _ = b.state.LastPost(ctx, person, e.Project, e.Agent)
	}
	if !found {
		dm, code, err := b.dm(ctx, person, deadline)
		if code != "" {
			b.undelivered(ctx, e, code, err)
			return
		}
		where = Post{Channel: dm, Place: dm}
	}
	for i, msg := range render(e, person) {
		if i == 0 {
			msg.MessageReference = reference
		}
		msg.Nonce, msg.EnforceNonce = nonce(e.ID, i), true
		sent, err := retry(ctx, b.cfg.RetryBase, deadline, discordAgain, func() (discord.Message, error) { return b.rest.CreateMessage(ctx, where.Channel, msg) })
		if err != nil {
			code := failure(err)
			if where.Guild == "" && refusedDM(err) {
				b.refuseDMs(person)
				code = UndeliveredUnreachable
			}
			b.undelivered(ctx, e, code, err)
			return
		}
		_ = b.state.AddPost(ctx, Post{Message: sent.ID, Channel: where.Channel, Place: where.Place, Guild: where.Guild, Project: e.Project, Agent: e.Agent,
			Egzo: e.ID, Person: person, Kind: e.Kind, Choices: e.Choices})
	}
}

// nonce is the nonce of one part of what an agent said: the same for every try, and 25 characters, Discord's most.
func nonce(event string, part int) string {
	sum := sha256.Sum256([]byte(event + ":" + strconv.Itoa(part)))
	return hex.EncodeToString(sum[:])[:25]
}

// retry calls f until it succeeds, fails for good, or the deadline passes, waiting more between tries each time.
func retry[T any](ctx context.Context, base time.Duration, deadline time.Time, again func(error) bool, f func() (T, error)) (T, error) {
	wait := base
	for {
		v, err := f()
		if err == nil || !again(err) || ctx.Err() != nil {
			return v, err
		}
		left := time.Until(deadline)
		if left <= 0 {
			return v, err
		}
		select {
		case <-ctx.Done():
			return v, err
		case <-time.After(min(wait, left)):
		}
		wait = min(wait*2, 15*time.Second)
	}
}

// discordAgain is an error of Discord's that may pass if tried again.
func discordAgain(err error) bool {
	return !discord.Permanent(err) && !errors.Is(err, discord.ErrTooManyInvalid)
}

// hubAgain is a delivery that may have reached the agent: tried again with the same key, it is the same message.
func hubAgain(err error) bool {
	var nd ErrNotDelivered
	return errors.As(err, &nd) && nd.Again
}

// toHub hands what a person said, or answered, to the hub, and tries again for DeliverFor what may have passed.
func (b *Bridge) toHub(ctx context.Context, in Inbound) (string, error) {
	return retry(ctx, b.cfg.RetryBase, time.Now().Add(b.cfg.DeliverFor), hubAgain, func() (string, error) { return b.hub.Deliver(ctx, in) })
}

// failure is the code the hub is told for an error Discord gave: refused for good, or not taken in time.
func failure(err error) string {
	if discord.Permanent(err) {
		return UndeliveredRefused
	}
	return UndeliveredUnavailable
}

// undelivered tells the hub that a message it gave the bridge did not reach the person, and the hub tells the agent. What Discord said
// goes as the detail, for the audit log. A hub that cannot be told is logged: the outbox goes on.
func (b *Bridge) undelivered(ctx context.Context, e Event, code string, err error) {
	detail := ""
	if err != nil {
		detail = err.Error()
	}
	b.log.Warn("what an agent said was not delivered", "agent", e.Agent, "message", e.ID, "code", code, "err", err)
	if err := b.hub.Undelivered(ctx, e.ID, e.Account, code, detail); err != nil {
		b.log.Warn("tell the hub a message was not delivered", "message", e.ID, "err", err)
	}
}

// dmRefusal is how long the bridge does not try again to DM someone Discord refused it: a refusal counts toward Discord's invalid
// requests, past which it bans the bot's IP.
const dmRefusal = 10 * time.Minute

// dm is the bot's DM channel with a person, or the code of why there is none: Discord refused to DM them a moment ago, or now.
func (b *Bridge) dm(ctx context.Context, person discord.Snowflake, deadline time.Time) (discord.Snowflake, string, error) {
	b.mu.Lock()
	refused := time.Since(b.noDMs[person]) < dmRefusal
	b.mu.Unlock()
	if refused {
		return "", UndeliveredUnreachable, errors.New("discord refused to DM them a moment ago")
	}
	c, err := retry(ctx, b.cfg.RetryBase, deadline, discordAgain, func() (discord.Channel, error) { return b.rest.CreateDM(ctx, person) })
	switch {
	case err == nil:
		return c.ID, "", nil
	case refusedDM(err):
		b.refuseDMs(person)
		return "", UndeliveredUnreachable, err
	case discord.Permanent(err):
		return "", UndeliveredNoPlace, err
	default:
		return "", UndeliveredUnavailable, err
	}
}

func (b *Bridge) refuseDMs(person discord.Snowflake) {
	b.mu.Lock()
	b.noDMs[person] = time.Now()
	b.mu.Unlock()
}

func refusedDM(err error) bool {
	var de *discord.Error
	return errors.As(err, &de) && de.Code == discord.ErrCodeCannotMessageUser
}

// --- commands and buttons --------------------------------------------------------------------------------------------------------

func commands() []discord.Command {
	agentOption := func(description string) map[string]any {
		return map[string]any{"type": 3, "name": "agent", "description": description, "required": true, "autocomplete": true}
	}
	options, _ := json.Marshal([]any{
		map[string]any{"type": 1, "name": "register", "description": "Link your Discord account to your egzo hub user"},
		map[string]any{"type": 2, "name": "agent", "description": "The agents of this channel", "options": []any{
			map[string]any{"type": 1, "name": "add", "description": "Add an agent to this channel, as a role to mention", "options": []any{
				agentOption("The agent"),
				map[string]any{"type": 3, "name": "name", "description": "The role's name, the agent's by default", "max_length": 90},
			}},
			map[string]any{"type": 1, "name": "remove", "description": "Take an agent out of this channel", "options": []any{
				agentOption("The agent"),
				map[string]any{"type": 5, "name": "everywhere", "description": "Out of every channel of this server, and its role deleted"},
			}},
			map[string]any{"type": 1, "name": "list", "description": "The agents of this channel"},
		}},
		map[string]any{"type": 1, "name": "say", "description": "Say something to an agent", "options": []any{
			agentOption("The agent"),
			map[string]any{"type": 3, "name": "text", "description": "What to say", "required": true, "max_length": 4000},
			map[string]any{"type": 5, "name": "interrupt", "description": "Interrupt what it is doing"},
		}},
	})
	return []discord.Command{{Name: "egzo", Description: "Talk to egzo agents", Options: options, Contexts: []int{0}}}
}

// path is a command's subcommands, and the options of the last.
func path(options []discord.CommandOption) ([]string, map[string]discord.CommandOption) {
	var names []string
	for len(options) == 1 && (options[0].Type == 1 || options[0].Type == 2) {
		names = append(names, options[0].Name)
		options = options[0].Options
	}
	out := map[string]discord.CommandOption{}
	for _, o := range options {
		out[o.Name] = o
	}
	return names, out
}

func str(o discord.CommandOption) string {
	var s string
	_ = json.Unmarshal(o.Value, &s)
	return s
}

func boolean(o discord.CommandOption) bool {
	var v bool
	_ = json.Unmarshal(o.Value, &v)
	return v
}

// start works on an interaction on its own goroutine, or answers at once that the bridge is busy. It does not block: the gateway's handler
// calls it.
func (b *Bridge) start(ctx context.Context, i discord.Interaction) {
	user := i.Person()
	if user == nil || i.GuildID == "" && i.Type != discord.InteractionComponent { // in a DM, only buttons: the commands are a guild's
		return
	}
	person := user.ID
	busy := ""
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return
	}
	b.work.Add(1)
	switch {
	case b.runs[person] >= maxPersonal:
		busy = "⏳ Your earlier commands are still running. Try again in a moment."
	case b.running >= maxInteractions:
		busy = "⏳ egzo is busy. Try again in a moment."
	default:
		b.running++
		b.runs[person]++
	}
	b.mu.Unlock()
	if busy != "" {
		go func() {
			defer b.work.Done()
			b.busy(ctx, i, busy)
		}()
		return
	}
	go func() {
		defer b.work.Done()
		defer func() {
			b.mu.Lock()
			b.running--
			if b.runs[person]--; b.runs[person] == 0 {
				delete(b.runs, person)
			}
			b.mu.Unlock()
		}()
		b.onInteraction(ctx, i)
	}()
}

// busy answers an interaction that the bridge is busy: a message only the person sees, or the one choice of an autocomplete.
func (b *Bridge) busy(ctx context.Context, i discord.Interaction, text string) {
	ctx, cancel := context.WithTimeout(ctx, busyDeadline)
	defer cancel()
	r := discord.InteractionResponse{Type: discord.ResponseMessage,
		Data: map[string]any{"content": text, "flags": discord.Ephemeral, "allowed_mentions": discord.AllowedMentions{Parse: []string{}}}}
	if i.Type == discord.InteractionAutocomplete {
		r = discord.InteractionResponse{Type: discord.ResponseAutocomplete, Data: map[string]any{"choices": []discord.Choice{{Name: "Busy, try again in a moment", Value: "-"}}}}
	}
	if err := b.rest.Respond(ctx, i, r); err != nil {
		b.log.Warn("answer that the bridge is busy", "err", err)
	}
}

func (b *Bridge) onInteraction(ctx context.Context, i discord.Interaction) {
	switch i.Type {
	case discord.InteractionAutocomplete:
		b.autocomplete(ctx, i)
	case discord.InteractionCommand:
		b.command(ctx, i)
	case discord.InteractionComponent:
		b.click(ctx, i)
	}
}

// autocomplete offers the agents: those the person may chat with, or for remove, those in this channel.
func (b *Bridge) autocomplete(ctx context.Context, i discord.Interaction) {
	names, options := path(i.Data.Options)
	typed := strings.ToLower(str(options["agent"]))
	var choices []discord.Choice
	if len(names) == 2 && names[1] == "remove" {
		place, _ := b.place(i.ChannelID)
		list, _ := b.state.AgentsIn(ctx, i.GuildID, place)
		for _, a := range list {
			if strings.Contains(strings.ToLower(a.Agent+" "+a.Name), typed) {
				choices = append(choices, discord.Choice{Name: a.Agent + " (@" + a.Name + ")", Value: a.Project + "/" + a.Agent})
			}
		}
	} else {
		hubCtx, cancel := context.WithTimeout(ctx, autocompleteDeadline)
		list, err := b.hub.Agents(hubCtx, string(i.Member.User.ID))
		cancel()
		switch {
		case errors.Is(err, ErrNotLinked):
			choices = []discord.Choice{{Name: "Link your account first: /egzo register", Value: "-"}}
		case err != nil:
			choices = []discord.Choice{{Name: "The hub is not answering, try again in a moment", Value: "-"}}
		}
		for _, a := range list {
			if len(names) == 2 && names[1] == "add" && !a.Admin {
				continue
			}
			label := a.ProjectName + "/" + a.Agent
			if strings.Contains(strings.ToLower(label), typed) {
				choices = append(choices, discord.Choice{Name: truncate(label+" · "+a.State, 100), Value: a.Project + "/" + a.Agent})
			}
		}
	}
	if len(choices) > 25 {
		choices = choices[:25]
	}
	if choices == nil {
		choices = []discord.Choice{}
	}
	if err := b.rest.Respond(ctx, i, discord.InteractionResponse{Type: discord.ResponseAutocomplete, Data: map[string]any{"choices": choices}}); err != nil {
		b.log.Warn("answer an autocomplete", "err", err)
	}
}

// defer answers an interaction at once, as "thinking": the hub may take longer than the 3 seconds Discord allows. Private answers are
// seen by the person only.
func (b *Bridge) deferAnswer(ctx context.Context, i discord.Interaction, private bool) bool {
	data := map[string]any{}
	if private {
		data["flags"] = discord.Ephemeral
	}
	if err := b.rest.Respond(ctx, i, discord.InteractionResponse{Type: discord.ResponseDeferredMessage, Data: data}); err != nil {
		b.log.Warn("answer an interaction", "err", err)
		return false
	}
	return true
}

// maxContent is the most characters Discord takes as the content of a message: it refuses a longer one whole.
const maxContent = 2000

// finish replaces the "thinking" answer. A text past what Discord takes is cut: /egzo say takes up to 4000 characters, which reach the agent
// whole, and what the channel sees of them ends with an ellipsis.
func (b *Bridge) finish(ctx context.Context, i discord.Interaction, text string) {
	_, _ = b.finishMessage(ctx, i, text) // logged there: nothing else to do when Discord refuses an answer
}

// finishMessage is finish, and returns the message it posts.
func (b *Bridge) finishMessage(ctx context.Context, i discord.Interaction, text string) (discord.Message, error) {
	b.mu.Lock()
	app := b.app
	b.mu.Unlock()
	m, err := b.rest.EditOriginal(ctx, app, i.Token, discord.MessageCreate{Content: truncate(text, maxContent), AllowedMentions: &discord.AllowedMentions{Parse: []string{}}})
	if err != nil {
		b.log.Warn("finish an interaction", "err", err)
	}
	return m, err
}

// splitAgent reads an agent option: project/agent.
func splitAgent(value string) (string, string, bool) {
	project, agent, ok := strings.Cut(value, "/")
	return project, agent, ok && project != "" && agent != ""
}

func (b *Bridge) command(ctx context.Context, i discord.Interaction) {
	names, options := path(i.Data.Options)
	user := i.Member.User
	sub := strings.Join(names, " ")
	public := sub == "say"
	if !b.deferAnswer(ctx, i, !public) {
		return
	}
	switch sub {
	case "register":
		_, url, expires, err := b.hub.Code(ctx, string(user.ID), user.Username)
		if err != nil {
			b.finish(ctx, i, "⚠️ The hub cannot make a code now. Try again in a moment.")
			return
		}
		b.finish(ctx, i, fmt.Sprintf("Open this link, signed in to the egzo hub, to link your Discord account to your hub user. It is good until <t:%d:t>, and only for you:\n%s", expires.Unix(), url))
	case "agent add":
		b.addAgent(ctx, i, str(options["agent"]), strings.TrimSpace(str(options["name"])))
	case "agent remove":
		b.removeAgent(ctx, i, str(options["agent"]), boolean(options["everywhere"]))
	case "agent list":
		place, _ := b.place(i.ChannelID)
		list, _ := b.state.AgentsIn(ctx, i.GuildID, place)
		if len(list) == 0 {
			b.finish(ctx, i, "No agent is in this channel. Add one with `/egzo agent add`.")
			return
		}
		var lines []string
		for _, a := range list {
			line := fmt.Sprintf("<@&%s> is **%s**", a.Role, a.Agent)
			if !a.Gone.IsZero() {
				line += fmt.Sprintf(", which left its project: its role goes <t:%d:R> unless it is re-created", a.Gone.Add(b.cfg.Retention).Unix())
			}
			lines = append(lines, line)
		}
		b.finish(ctx, i, "In this channel:\n"+strings.Join(lines, "\n"))
	case "say":
		project, agent, ok := splitAgent(str(options["agent"]))
		if !ok {
			b.finish(ctx, i, "Pick an agent from the list.")
			return
		}
		text := str(options["text"])
		id, err := b.toHub(ctx, Inbound{Project: project, Agent: agent, Account: string(user.ID), Text: text, Key: string(i.ID), Interrupt: boolean(options["interrupt"])})
		if err != nil {
			b.finish(ctx, i, b.notDelivered(ctx, i.GuildID, project, agent, err))
			return
		}
		_ = b.state.MarkBack(ctx, project, agent)
		m, err := b.finishMessage(ctx, i, fmt.Sprintf("💬 <@%s> to **%s**: %s", user.ID, agent, text))
		if err == nil && m.ID != "" { // what the agent answers comes back as a reply to this
			place, _ := b.place(i.ChannelID)
			_ = b.state.AddPost(ctx, Post{Message: m.ID, Channel: i.ChannelID, Place: place, Guild: i.GuildID, Project: project, Agent: agent, Egzo: id,
				Person: user.ID, Kind: "said"})
		}
	default:
		b.finish(ctx, i, "Unknown command.")
	}
}

// addAgent adds an agent to the channel: Discord's Manage Roles, and admin on the agent's project on the hub.
func (b *Bridge) addAgent(ctx context.Context, i discord.Interaction, value, name string) {
	project, agent, ok := splitAgent(value)
	if !ok {
		b.finish(ctx, i, "Pick an agent from the list.")
		return
	}
	if !i.Member.Has(discord.PermissionManageRoles) {
		b.finish(ctx, i, "Adding an agent takes Discord's Manage Roles permission.")
		return
	}
	allowed, err := b.hub.MayAdd(ctx, string(i.Member.User.ID), project, agent)
	if err != nil {
		b.finish(ctx, i, "⚠️ The hub cannot say now. Try again in a moment.")
		return
	}
	if !allowed {
		b.finish(ctx, i, "You may not add this agent: it takes admin on its project, with a linked account (`/egzo register`).")
		return
	}
	b.agentMu.Lock()
	defer b.agentMu.Unlock()
	place, _ := b.place(i.ChannelID)
	a, exists, err := b.state.AgentInGuild(ctx, i.GuildID, project, agent)
	if err != nil {
		b.finish(ctx, i, "⚠️ Something went wrong.")
		return
	}
	if !exists {
		if name == "" {
			name = agent
		}
		if b.roleNamed(i.GuildID, name) {
			b.finish(ctx, i, fmt.Sprintf("A role named %q exists already. Choose another with `name:`.", name))
			return
		}
		role, err := b.rest.CreateRole(ctx, i.GuildID, name, "egzo agent add by "+i.Member.User.Username)
		if err != nil {
			b.finish(ctx, i, "⚠️ Discord refused to make the role: the bot needs Manage Roles.")
			return
		}
		a = Agent{Guild: i.GuildID, Role: role.ID, Project: project, Agent: agent, Name: name}
		if err := b.state.AddAgent(ctx, a); err != nil {
			b.finish(ctx, i, "⚠️ Something went wrong.")
			return
		}
	}
	if err := b.state.MarkBack(ctx, project, agent); err != nil { // the hub just found it in its project
		b.finish(ctx, i, "⚠️ Something went wrong.")
		return
	}
	if err := b.state.AddPlace(ctx, i.GuildID, a.Role, place); err != nil {
		b.finish(ctx, i, "⚠️ Something went wrong.")
		return
	}
	b.finish(ctx, i, fmt.Sprintf("**%s** is in this channel: mention <@&%s> to talk to it, or reply to what it posts.", agent, a.Role))
}

func (b *Bridge) roleNamed(guild discord.Snowflake, name string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range b.roles[guild] {
		if strings.EqualFold(r.Name, name) {
			return true
		}
	}
	return false
}

func (b *Bridge) removeAgent(ctx context.Context, i discord.Interaction, value string, everywhere bool) {
	project, agent, ok := splitAgent(value)
	if !ok {
		b.finish(ctx, i, "Pick an agent from the list.")
		return
	}
	if !i.Member.Has(discord.PermissionManageRoles) {
		b.finish(ctx, i, "Removing an agent takes Discord's Manage Roles permission.")
		return
	}
	b.agentMu.Lock()
	defer b.agentMu.Unlock()
	a, exists, _ := b.state.AgentInGuild(ctx, i.GuildID, project, agent)
	if !exists {
		b.finish(ctx, i, "That agent is in no channel of this server.")
		return
	}
	left := 0
	if !everywhere {
		place, _ := b.place(i.ChannelID)
		left, _ = b.state.RemovePlace(ctx, i.GuildID, a.Role, place)
	}
	if everywhere || left == 0 {
		b.dropRole(ctx, a, "egzo agent remove by "+i.Member.User.Username)
		b.finish(ctx, i, fmt.Sprintf("**%s** left this server, and its role is deleted.", agent))
		return
	}
	b.finish(ctx, i, fmt.Sprintf("**%s** left this channel. It is still in %d other.", agent, left))
}

// click is a button: a choice of the question the message is.
func (b *Bridge) click(ctx context.Context, i discord.Interaction) {
	n, ok := strings.CutPrefix(i.Data.CustomID, "egzo:c:")
	if !ok || i.Message == nil {
		return
	}
	index, err := strconv.Atoi(n)
	if !b.deferAnswer(ctx, i, true) {
		return
	}
	p, found, _ := b.state.PostOf(ctx, i.Message.ID)
	if err != nil || !found || p.Kind != "question" || index < 0 || index >= len(p.Choices) {
		b.finish(ctx, i, "This question is not open any more.")
		return
	}
	user := i.Person()
	if p.Person != user.ID {
		b.finish(ctx, i, fmt.Sprintf("This question is for <@%s>.", p.Person))
		return
	}
	if !b.known(ctx, user.ID) {
		b.finish(ctx, i, "Link your Discord account to the hub first: `/egzo register`.")
		return
	}
	choice := p.Choices[index]
	_, err = b.toHub(ctx, Inbound{Project: p.Project, Agent: p.Agent, Account: string(user.ID), Text: choice, Answer: p.Egzo, Key: string(i.ID)})
	if errors.Is(err, ErrAnsweredAlready) {
		b.finish(ctx, i, "You already answered **"+p.Agent+"**: an answer is final.")
		return
	}
	if err != nil {
		b.finish(ctx, i, b.notDelivered(ctx, i.GuildID, p.Project, p.Agent, err))
		return
	}
	b.finish(ctx, i, fmt.Sprintf("You answered **%s**: %s", p.Agent, choice))
}
