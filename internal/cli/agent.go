// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/egzo-ai/egzo/internal/agentclient"
	"github.com/egzo-ai/egzo/internal/ahp"
	"github.com/egzo-ai/egzo/internal/browser"
	"github.com/egzo-ai/egzo/internal/gitprep"
	"github.com/egzo-ai/egzo/internal/harness"
	"github.com/egzo-ai/egzo/internal/hublink"
	"github.com/egzo-ai/egzo/internal/portforward"
	"github.com/egzo-ai/egzo/internal/proxy"
	sess "github.com/egzo-ai/egzo/internal/session"
)

// newAgentCommand is the group of commands about agents: the ones you run (spawn, ls, rm, start, stop, attach)
// and, hidden, the roles that run inside an agent container (run, browser, forward).
func newAgentCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Spawn, list, remove, start, stop and attach to agents",
	}
	run := &cobra.Command{
		Use:    "run [--] [PROGRAM [ARG...]]",
		Short:  "Run a harness on a terminal that clients can attach to (the session holder)",
		Hidden: true,
		Long: "Run a harness TUI on a terminal inside the agent container: prepare its configuration for its\n" +
			"harness (EGZO_HARNESS), run it, serve `egzo agent attach`, report its state to the control sidecar and\n" +
			"type queued messages into it. This is the entrypoint of an egzo harness image.",
		RunE: func(cmd *cobra.Command, args []string) error { return runAgent(args) },
	}
	run.Flags().SetInterspersed(false)
	browserCommand := &cobra.Command{
		Use:    "browser",
		Short:  "Run the Playwright MCP server, configured for this agent's proxy",
		Hidden: true,
		Long: "Run `playwright-mcp` with a configuration built from this container's environment: a forwarder on\n" +
			"127.0.0.1 that adds the credentials of HTTPS_PROXY to everything Chromium sends, a headless isolated Chromium,\n" +
			"and its output in a temporary directory. The harness's MCP configuration starts this instead of `playwright-mcp`.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			code, err := browser.Run(os.Environ(), os.Stdin, os.Stdout, os.Stderr)
			if err != nil {
				return err
			}
			if code != 0 {
				return ExitError{Code: code}
			}
			return nil
		},
	}
	var announce, closeOnEOF bool
	forward := &cobra.Command{
		Use:    "forward PORT",
		Short:  "Carry one connection to a port of this container's loopback over stdin and stdout",
		Hidden: true,
		Long: "Connect to PORT on this container's loopback and copy bytes between it and stdin and stdout. What\n" +
			"the project's link runs in the agent's container for a preview, once per connection. It takes a port and never an\n" +
			"address: it reaches nothing but this container. --announce says on stderr when it reached the server, and\n" +
			"--close-on-eof ends at the end of stdin, for a client that never half closes.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			port, err := portforward.ParsePort(args[0])
			if err != nil {
				return err
			}
			options := portforward.Options{CloseOnEOF: closeOnEOF}
			if announce {
				options.Connected = func() { fmt.Fprintln(os.Stderr, portforward.Connected) }
			}
			if err := portforward.Forward(port, os.Stdin, os.Stdout, options); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return ExitError{Code: 1}
			}
			return nil
		},
	}
	var prompt bool
	ahpCommand := &cobra.Command{
		Use:    "ahp",
		Short:  "Carry the chat of this agent's AHP server over stdin and stdout",
		Hidden: true,
		Long: "Connect to the AHP server of this agent's harness, on this container's loopback, and copy its messages, one line of\n" +
			"JSON each, between it and stdin and stdout. It also says, as the notification " + ahp.MainSessionMethod + ", which\n" +
			"session is the agent's main one, once the harness has one. What the project's link runs in the agent's container for the\n" +
			"hub. It fails when the agent was not spawned in AHP mode (`egzo agent spawn --ahp`).",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			home := os.Getenv("HOME")
			if home == "" {
				home = "/home/agent"
			}
			var wait time.Duration
			if os.Getenv(harness.AHPEnv) == "1" {
				wait = 30 * time.Second // the agent may have just started
			}
			endpoint, err := harness.WaitAHPEndpoint(cmd.Context(), home, wait)
			if err != nil {
				fmt.Fprintln(os.Stderr, "egzo:", err)
				return ExitError{Code: 1}
			}
			if prompt {
				// what the session holder runs to hand a line to the main session (harness.Plan.Prompt): {"text": line}
				var body struct {
					Text string `json:"text"`
				}
				if len(args) != 1 || json.Unmarshal([]byte(args[0]), &body) != nil || body.Text == "" {
					return fmt.Errorf(`--prompt takes {"text": ...}`)
				}
				ctx, cancel := context.WithTimeout(cmd.Context(), time.Minute)
				defer cancel()
				if err := ahp.Prompt(ctx, endpoint.URL, endpoint.Token, endpoint.MainSession, body.Text); err != nil {
					fmt.Fprintln(os.Stderr, "egzo:", err)
					return ExitError{Code: 1}
				}
				return nil
			}
			if len(args) > 0 {
				return fmt.Errorf("unexpected argument %q", args[0])
			}
			if err := ahp.Bridge(cmd.Context(), endpoint.URL, endpoint.Token, endpoint.MainSession, os.Stdin, os.Stdout); err != nil {
				fmt.Fprintln(os.Stderr, "egzo:", err)
				return ExitError{Code: 1}
			}
			return nil
		},
	}
	ahpCommand.Flags().BoolVar(&prompt, "prompt", false, `start a turn of the main session with {"text": ...} (the argument), as a person's prompt, and wait for the server to take it`)
	forward.Flags().BoolVar(&announce, "announce", false, "say on stderr when the server has been reached")
	forward.Flags().BoolVar(&closeOnEOF, "close-on-eof", false, "end at the end of stdin")
	cmd.AddCommand(newSpawnCommand(opts), newAgentListCommand(opts), newAgentRmCommand(opts), newAgentRecreateCommand(opts), newAgentPruneCommand(opts),
		newLifecycleCommand(opts, "start", "Start an agent's container"), newLifecycleCommand(opts, "stop", "Stop an agent's container"),
		newAttachCommand(opts), run, browserCommand, forward, ahpCommand, newAHPHelperCommand(), newSSHSetupCommand(), newAgentAccessCommand())
	return group(cmd)
}

// attachInContainer attaches this terminal to the session of the container egzo runs in: what the CLI runs
// in an agent's container (`egzo agent attach`, with no instance) to attach you to it.
func attachInContainer(detachKeys string, readOnly bool) error {
	key, err := sess.DetachKeys(detachKeys)
	if err != nil {
		return err
	}
	code, err := sess.Attach(sess.SocketPath(), readOnly, key, os.Stdin, os.Stdout)
	if err != nil {
		return err
	}
	if code != 0 {
		return ExitError{Code: code}
	}
	return nil
}

// writeInstructions writes what an agent is told, as harness.InstructionsFor makes it, to egzo/instructions.md under dir, and returns its path.
func writeInstructions(dir string, options harness.Options) (string, error) {
	path := filepath.Join(dir, "egzo", "instructions.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, harness.InstructionsFor(options), 0o644)
}

func durationEnv(name string, fallback time.Duration) time.Duration {
	if value := os.Getenv(name); value != "" {
		if parsed, err := time.ParseDuration(value); err == nil && parsed > 0 {
			return parsed
		}
	}
	return fallback
}

func runAgent(args []string) error {
	integration, hasIntegration := harness.For(os.Getenv("EGZO_HARNESS"))
	command := args
	environment := os.Environ()
	interrupt := "\x03"
	readyFile := ""
	var prompt, background []string

	home := os.Getenv("HOME")
	if home == "" {
		home = "/home/agent"
	}
	harness.ForgetAHPEndpoint(home)
	// Chromium reads its own database, not SSL_CERT_FILE. Best effort: a browser that does not trust the
	// project CA is a smaller problem than a harness that does not start.
	if err := browser.TrustProjectCA(home, browser.ProjectCA, exec.LookPath, browser.ExecRunner); err != nil {
		fmt.Fprintf(os.Stderr, "egzo: could not trust the project CA in the browser's database: %v\n", err)
	}

	// Best effort, like the browser: an agent that cannot ssh is a smaller problem than a harness that does not start.
	if err := setupSSH(home, os.Getenv("EGZO_TOKEN"), filepath.Join(proxy.AgentCADir, "ssh_config")); err != nil {
		fmt.Fprintf(os.Stderr, "egzo: could not set up ssh: %v\n", err)
	}
	// The proxy publishes the servers again whenever `up` loads a policy: follow it, so that a server added to the profile
	// is reached without restarting the agent, and a removed one leaves its config.
	ssh := &sshFollower{home: home, token: os.Getenv("EGZO_TOKEN"), published: filepath.Join(proxy.AgentCADir, "ssh_config")}
	go ssh.Follow(sshFollowInterval, nil)

	options := harness.Options{
		Agent:            os.Getenv("EGZO_AGENT_NAME"),
		Template:         os.Getenv("EGZO_TEMPLATE"),
		Harness:          os.Getenv("EGZO_HARNESS"),
		Home:             home,
		Model:            os.Getenv("EGZO_MODEL"),
		Starter:          os.Getenv(harness.StarterEnv),
		StarterName:      os.Getenv(harness.StarterNameEnv),
		Unattended:       os.Getenv(harness.UnattendedEnv) == "1",
		GitName:          os.Getenv(harness.GitNameEnv),
		GitEmail:         os.Getenv(harness.GitEmailEnv),
		CoAuthor:         os.Getenv(harness.CoAuthorEnv) == "1",
		AHP:              os.Getenv(harness.AHPEnv) == "1",
		Exists:           func(path string) bool { _, err := os.Stat(path); return err == nil },
		ReadFile:         os.ReadFile,
		ControlURL:       os.Getenv("EGZO_CONTROL_URL"),
		InstructionsFile: home + "/.egzo/instructions.md",
		LookPath:         exec.LookPath,
		Getenv:           os.Getenv,
	}
	if workspaces := os.Getenv("EGZO_WORKSPACES"); workspaces != "" {
		options.Workspaces = strings.Split(workspaces, ":")
	}
	options.Workdir = os.Getenv("EGZO_WORKDIR")
	if options.Workdir == "" {
		options.Workdir, _ = os.Getwd()
	}
	if agent, token := os.Getenv("EGZO_AGENT"), os.Getenv("EGZO_TOKEN"); agent != "" && token != "" {
		options.Authorization = "Basic " + base64.StdEncoding.EncodeToString([]byte(agent+":"+token))
	}
	options.Prompt = os.Getenv("EGZO_PROMPT")
	settings, err := harness.ParseSettings(os.Getenv(harness.SettingsEnv))
	if err != nil {
		return err
	}
	options.Settings = settings
	ports, err := harness.ParsePorts(os.Getenv(harness.PortsEnv))
	if err != nil {
		return err
	}
	options.Ports = ports
	workspaces, err := harness.ParseWorkspaces(os.Getenv(harness.WorkspacesEnv))
	if err != nil {
		return err
	}
	options.WorkspaceInfo = workspaces
	files, err := harness.ParseFiles(os.Getenv(harness.FilesEnv))
	if err != nil {
		return err
	}
	options.Files = files
	options.TmpfsBytes = harness.TmpfsBytes()
	if err := makeClones(workspaces, os.Getenv("EGZO_AGENT_NAME")); err != nil {
		return err
	}
	if !hasIntegration {
		// custom has no integration to hand the instructions to: they are written to a file, named by EGZO_INSTRUCTIONS, for the
		// image's program to give its model. Best effort, like ssh: a program that has no instructions still runs.
		if path, err := writeInstructions(os.TempDir(), options); err != nil {
			fmt.Fprintf(os.Stderr, "egzo: could not write the agent's instructions: %v\n", err)
		} else {
			environment = append(environment, harness.InstructionsEnv+"="+path)
		}
	} else {
		plan, err := integration.Plan(options, args)
		if err != nil {
			return err
		}
		if err := plan.Write(); err != nil {
			return fmt.Errorf("prepare %s: %w", integration.Name(), err)
		}
		command, interrupt, readyFile, prompt, background = plan.Command, plan.InterruptKey, plan.ReadyFile, plan.Prompt, plan.Background
		for key, value := range plan.Env {
			environment = append(environment, key+"="+value)
		}
		runSetup(plan.Setup, environment)
	}
	if len(command) == 0 {
		return fmt.Errorf("no program to run: pass one after --, or set EGZO_HARNESS to a harness with a default")
	}
	if _, err := exec.LookPath(command[0]); err != nil {
		return fmt.Errorf("cannot run %s: %w", command[0], err)
	}
	environment = withDefault(environment, "TERM", "xterm-256color")
	environment = withDefault(environment, "COLORTERM", "truecolor")

	reportBoot()
	holder, err := sess.Start(command, environment, options.Workdir)
	if err != nil {
		return err
	}
	listener, err := sess.Listen(sess.SocketPath())
	if err != nil {
		holder.Terminate()
		return err
	}
	defer func() { _ = listener.Close() }() // done with it: a failed close changes nothing
	api, apiErr := agentclient.FromEnv()
	if apiErr == nil {
		holder.HoldAttach() // until control says whether a task waits, and the task is typed if one does
	}
	go holder.Serve(listener)
	holder.ForwardSignals()
	if len(background) > 0 {
		go runBackground(holder.Done(), background, environment)
	}

	idle := "quiescence"
	var readyMarkers []string
	if hasIntegration {
		idle = integration.IdleSignal()
		readyMarkers = integration.ReadyMarkers()
	}
	if value := os.Getenv("EGZO_IDLE_SIGNAL"); value == "state" || value == "quiescence" {
		idle = value
	}
	if apiErr == nil {
		go holder.RunDelivery(context.Background(), api, sess.Delivery{
			HumanQuiet:   durationEnv("EGZO_HUMAN_QUIET", 30*time.Second),
			AckTimeout:   durationEnv("EGZO_ACK_TIMEOUT", 60*time.Second),
			IdleSignal:   idle,
			Quiescence:   durationEnv("EGZO_QUIESCENCE", 5*time.Second),
			InterruptKey: interrupt,
			RequireRaw:   hasIntegration, // a known TUI: it is ready when it has taken the terminal over
			ReadyMarkers: readyMarkers,
			ReadyFile:    readyFile,
			Submit:       submitter(prompt, environment),
			BeforeInject: ssh.Check,
		})
	}

	<-holder.Done()
	// Nobody may have been attached: leave what the program last wrote where `egzo logs` finds it.
	if tail := holder.Output(); len(tail) > 0 {
		if len(tail) > 4096 {
			tail = tail[len(tail)-4096:]
		}
		_, _ = os.Stderr.Write(append(tail, '\n')) // nowhere else to say it
	}
	if code := holder.ExitCode(); code != 0 {
		return ExitError{Code: code}
	}
	return nil
}

// makeClones makes the agent's own clone of each of its git workspaces in clone mode that holds no valid repository (gitprep.MakeClone),
// before the harness starts, from the workspace's remote; the agent shows as preparing meanwhile. A clone that is there (a restart) is
// left as it is. An agent that cannot have its clone does not start: it would work in an empty directory.
func makeClones(workspaces []harness.Workspace, agent string) error {
	api, apiErr := agentclient.FromEnv()
	activity := func(body map[string]string) {
		if apiErr != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = api.Do(ctx, "POST", "/v1/activity", body) // best effort: what people see, not what the agent needs
	}
	preparing := false
	defer func() {
		if preparing {
			activity(map[string]string{"state": "starting", "if": "preparing"})
		}
	}()
	for _, ws := range workspaces {
		if ws.Layout != harness.LayoutClone || gitprep.ValidRepository(ws.Path) {
			continue
		}
		if !preparing {
			activity(map[string]string{"state": "preparing"})
			preparing = true
		}
		// the clone is a directory of the instance's own, in its home, which the worker on the disk may not have made
		if err := os.MkdirAll(ws.Path, 0o755); err != nil {
			return fmt.Errorf("could not make the directory of the workspace %s in %s: %w", ws.Name, ws.Path, err)
		}
		cloned, err := gitprep.MakeClone(ws.Path, ws.Origin, ws.From, agent)
		if err != nil {
			// One retry: a remote or the proxy dropping a connection once is not a reason for the agent to start with no
			// workspace. A URL or an egress profile that is wrong fails again, and the second error is the one reported.
			time.Sleep(2 * time.Second)
			cloned, err = gitprep.MakeClone(ws.Path, ws.Origin, ws.From, agent)
		}
		if err != nil {
			return fmt.Errorf("could not make the clone of the workspace %s in %s: %w", ws.Name, ws.Path, err)
		}
		if cloned {
			fmt.Fprintf(os.Stderr, "egzo: cloned the workspace %s into %s, on the branch %s\n", ws.Name, ws.Path, ws.Branch)
		}
	}
	return nil
}

// bootLimit is how long a harness waits for the control sidecar to hear that the sandbox is new. An agent starts once the sidecar is healthy,
// so this is for a sidecar that is down, and a harness that does not start is the bigger problem.
const bootLimit = 10 * time.Second

// reportBoot tells the control sidecar that this sandbox is new, which ends what an earlier boot exposed. It comes before the harness starts:
// the first thing a harness does may be to expose a port, and that must not be undone.
func reportBoot() {
	api, err := agentclient.FromEnv()
	if err != nil {
		return // no control sidecar to tell, as for delivery
	}
	ctx, cancel := context.WithTimeout(context.Background(), bootLimit)
	defer cancel()
	for {
		_, err := api.Do(ctx, "POST", "/v1/boot", nil)
		if err == nil {
			return
		}
		if !agentclient.Temporary(err) || ctx.Err() != nil {
			fmt.Fprintf(os.Stderr, "egzo: what an earlier boot exposed may still be exposed: %v\n", err)
			return
		}
		select {
		case <-time.After(250 * time.Millisecond):
		case <-ctx.Done():
		}
	}
}

func withDefault(environment []string, key, value string) []string {
	for _, entry := range environment {
		if strings.HasPrefix(entry, key+"=") {
			return environment
		}
	}
	return append(environment, key+"="+value)
}

// newStateCommand is what a harness runs to report its state to the control sidecar. It never waits long
// on the sidecar, so it can never hold the harness up. A harness that passes its own event on stdin (a
// JSON object) has its tool_name and prompt forwarded; the control sidecar records no more than that.
func newStateCommand() *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use:    "state STATE",
		Short:  "Report the agent's state (starting, idle, working or blocked) to the control sidecar",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			state := args[0]
			if !validStates[state] {
				return fmt.Errorf("state %q is not starting, idle, working or blocked", state)
			}
			report := map[string]any{"state": state}
			if reason != "" {
				report["reason"] = reason
			}
			if info, err := os.Stdin.Stat(); err == nil && info.Mode()&os.ModeCharDevice == 0 {
				done := make(chan []byte, 1)
				go func() { data, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20)); done <- data }()
				select {
				case data := <-done:
					var event map[string]json.RawMessage
					if json.Unmarshal(data, &event) == nil {
						for _, field := range []string{"tool_name", "prompt"} {
							if value, ok := event[field]; ok {
								report[field] = value
							}
						}
						if tasks := runningTasks(data); tasks != nil {
							report["background_tasks"] = append([]hublink.BackgroundTask{}, hublink.CleanBackgroundTasks(*tasks)...) // none is [], not null
						}
					}
				case <-time.After(2 * time.Second):
				}
			}
			payload, _ := json.Marshal(report)
			api, err := agentclient.FromEnv()
			if err != nil {
				return nil
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Second)
			defer cancel()
			_ = postState(ctx, api, payload) // a report is best effort: the harness must not fail for it
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "why, in a few words, for people (shown by `egzo ps`)")
	return cmd
}

// runningTasks reads what still runs from the input of Claude Code's Stop hook: its `background_tasks` that are running. Its
// scheduled wake-ups are in another field (session_crons) and are no task. nil when the input has no such field, as every other hook's.
func runningTasks(input []byte) *[]hublink.BackgroundTask {
	var event struct {
		BackgroundTasks *[]struct {
			Type, Status, Description, Command string
		} `json:"background_tasks"`
	}
	if json.Unmarshal(input, &event) != nil || event.BackgroundTasks == nil {
		return nil
	}
	running := []hublink.BackgroundTask{}
	for _, task := range *event.BackgroundTasks {
		if task.Status == "running" {
			running = append(running, hublink.BackgroundTask{Type: task.Type, Text: cmp.Or(task.Description, task.Command)})
		}
	}
	return &running
}

var validStates = map[string]bool{"starting": true, "idle": true, "working": true, "blocked": true}

// postState delivers a state to the control sidecar, trying again for as long as the context allows when
// the sidecar is busy or not reachable yet: a lost "idle" would keep the agent "working" for good. It
// gives up at once on a refusal, which no retry would change.
func postState(ctx context.Context, api *agentclient.Client, payload []byte) error {
	delay := 100 * time.Millisecond
	for {
		_, err := api.Do(ctx, "POST", "/v1/state", payload)
		if err == nil || !agentclient.Temporary(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delay):
		}
		delay = min(delay*2, time.Second)
	}
}

// setupTimeout bounds each setup command of a harness: one that hangs must not keep the harness from starting.
const setupTimeout = 2 * time.Minute

// runSetup runs a harness's setup commands in order, with its environment, before it starts. Best effort, like the
// browser: a failure is reported in the container's log, and the harness starts anyway (Claude Code then asks to sign in).
func runSetup(commands [][]string, environment []string) {
	for _, command := range commands {
		ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
		cmd := exec.CommandContext(ctx, command[0], command[1:]...)
		cmd.Env, cmd.Stdout, cmd.Stderr = environment, os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "egzo: %s: %v\n", strings.Join(command, " "), err)
		}
		cancel()
	}
}

// runBackground keeps a plan's Background command running until done: started again a little after it stops, and stopped when the
// harness exits. Its output goes to the container's log.
func runBackground(done <-chan struct{}, command []string, environment []string) {
	delay := time.Second
	for {
		started := time.Now()
		cmd := exec.Command(command[0], command[1:]...)
		cmd.Env, cmd.Stdout, cmd.Stderr = environment, os.Stderr, os.Stderr
		cmd.SysProcAttr = backgroundAttr()
		exited := make(chan error, 1)
		if err := cmd.Start(); err != nil {
			exited <- err
		} else {
			go func() { exited <- cmd.Wait() }()
		}
		select {
		case <-done:
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			return
		case err := <-exited:
			fmt.Fprintf(os.Stderr, "egzo: %s stopped: %v\n", strings.Join(command, " "), err)
		}
		if time.Since(started) > time.Minute {
			delay = time.Second
		}
		select {
		case <-done:
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, 30*time.Second)
	}
}

// submitter runs a plan's Prompt command with the line, as {"text": line}, appended: nil when the plan has none, and lines are typed.
func submitter(prompt []string, environment []string) func(string) error {
	if len(prompt) == 0 {
		return nil
	}
	return func(line string) error {
		body, err := json.Marshal(map[string]string{"text": line})
		if err != nil {
			return err
		}
		cmd := exec.Command(prompt[0], append(append([]string{}, prompt[1:]...), string(body))...)
		cmd.Env = environment
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
}
