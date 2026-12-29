// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/egzo-ai/egzo/internal/config"
	"github.com/egzo-ai/egzo/internal/stack"
)

type wizardHarness struct {
	name     string // harness in egzo.yaml: claude-code, codex, opencode, pi
	label    string // what the question shows
	agent    string // template name, also the agent to spawn
	provider string // its entry of providers:
	needsKey bool   // asks for an Anthropic API key
	signIn   string // what to tell the user to do inside the first agent
}

var wizardHarnesses = []wizardHarness{
	{
		name:     "claude-code",
		label:    "Claude Code",
		agent:    "claude",
		provider: `  claude: { type: anthropic, credential: { method: oauth } }   # a Claude subscription: sign in from Claude Code (/login)`,
		signIn:   "Sign in with your Claude subscription where Claude Code asks (/login): the proxy keeps the sign-in, and every agent after the first starts signed in",
	},
	{
		name:     "codex",
		label:    "Codex",
		agent:    "codex",
		provider: `  chatgpt: { type: openai, credential: { method: oauth } }   # a ChatGPT sign-in: choose "Sign in with Device Code"`,
		signIn:   `Sign in with your ChatGPT account in the agent: choose "Sign in with Device Code"`,
	},
	{
		name:     "opencode",
		label:    "OpenCode",
		agent:    "opencode",
		provider: "  anthropic: { type: anthropic, credential: env/ANTHROPIC_API_KEY }",
		needsKey: true,
	},
	{
		name:     "pi",
		label:    "pi",
		agent:    "pi",
		provider: "  anthropic: { type: anthropic, credential: env/ANTHROPIC_API_KEY }",
		needsKey: true,
	},
}

type wizardRegistry struct {
	label string
	hosts []string
}

// The hosts each package manager really downloads from, not only the page it fetches a project from.
var wizardRegistries = []wizardRegistry{
	{"npm", []string{"registry.npmjs.org"}},
	{"PyPI", []string{"pypi.org", "files.pythonhosted.org"}},
	{"Go", []string{"proxy.golang.org", "sum.golang.org"}},
	{"crates.io", []string{"index.crates.io", "static.crates.io"}},
	{"RubyGems", []string{"rubygems.org", "index.rubygems.org"}},
}

type wizardAnswers struct {
	harness     wizardHarness
	apiKey      string
	repoURL     string
	githubToken string
	github      bool
	hubURL      string
	fullAccess  bool
	registries  []int
}

func newWizardCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "wizard",
		Short: "Ask a few questions and write egzo.yaml and .env",
		Long: "Ask a few questions about the agent, the repository, the hub, internet access and package registries,\n" +
			"then write egzo.yaml and the project's secrets in .env. An existing egzo.yaml is never overwritten. Answers\n" +
			"are typed at the terminal; there are no flags.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := os.Getwd()
			if err != nil {
				return err
			}
			return runWizard(dir, cmd)
		},
	}
}

func runWizard(dir string, cmd *cobra.Command) error {
	path := filepath.Join(dir, config.FileName)
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s already exists; the wizard never overwrites it", config.FileName)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if value, ok := os.LookupEnv(scaffoldSecretKey); ok && value == "" {
		return emptyEnvError(scaffoldSecretKey)
	}
	ui, err := newTerminalUI(cmd)
	if err != nil {
		return err
	}
	answers, err := askWizardQuestions(ui, dir)
	if err != nil {
		return err
	}
	if err := createWizardFile(path, wizardYAML(answers)); err != nil {
		return err
	}
	secrets, err := writeWizardSecrets(dir, answers)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	created := "Created " + config.FileName + "."
	if secrets.inDotenv {
		created += " Secrets are in " + stack.DotenvFile + "."
	}
	fmt.Fprintln(out, created)
	for _, message := range secrets.messages {
		fmt.Fprintln(out, message)
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Next:")
	fmt.Fprintln(out, "  egzo project up")
	if answers.hubURL != "" {
		fmt.Fprintln(out, "  egzo project register       # code: Settings, Links in the hub")
		fmt.Fprintf(out, "Then spawn an agent in the hub, or with: egzo agent spawn %s --attach\n", answers.harness.agent)
	} else {
		fmt.Fprintf(out, "Then spawn an agent with: egzo agent spawn %s --attach\n", answers.harness.agent)
	}
	if answers.harness.signIn != "" {
		fmt.Fprintln(out, answers.harness.signIn)
	}
	return nil
}

func askWizardQuestions(ui *terminalUI, dir string) (wizardAnswers, error) {
	var answers wizardAnswers
	labels := make([]string, len(wizardHarnesses))
	for i, h := range wizardHarnesses {
		labels[i] = h.label
	}
	index, err := ui.selectOne("Agent?", labels)
	if err != nil {
		return answers, err
	}
	answers.harness = wizardHarnesses[index]

	if answers.harness.needsKey {
		if value, ok := os.LookupEnv("ANTHROPIC_API_KEY"); ok {
			if value == "" {
				return answers, emptyEnvError("ANTHROPIC_API_KEY")
			}
			fmt.Fprintln(ui.out, "using ANTHROPIC_API_KEY from your environment")
		} else {
			for {
				key, err := ui.secret("Anthropic API key?", "[hidden]")
				if err != nil {
					return answers, err
				}
				if key = strings.TrimSpace(key); key != "" {
					answers.apiKey = key
					break
				}
			}
		}
	}

	repo, err := askRepository(ui, dir)
	if err != nil {
		return answers, err
	}
	answers.repoURL = repo
	if answers.repoURL != "" && gitHost(answers.repoURL) == "github.com" {
		if value, ok := os.LookupEnv("GITHUB_TOKEN"); ok {
			if value == "" {
				return answers, emptyEnvError("GITHUB_TOKEN")
			}
			fmt.Fprintln(ui.out, "using GITHUB_TOKEN from your environment")
			answers.github = true
		} else {
			token, err := ui.secret("GitHub token?", "[hidden, enter to skip]")
			if err != nil {
				return answers, err
			}
			answers.githubToken = strings.TrimSpace(token)
			answers.github = answers.githubToken != ""
		}
	}

	hubURL, err := askHub(ui)
	if err != nil {
		return answers, err
	}
	answers.hubURL = hubURL

	access, err := ui.selectOne("Internet access?", []string{"Limited", "Full"})
	if err != nil {
		return answers, err
	}
	answers.fullAccess = access == 1
	if !answers.fullAccess {
		registryLabels := make([]string, len(wizardRegistries))
		for i, registry := range wizardRegistries {
			registryLabels[i] = registry.label
		}
		checked, err := ui.multiSelect("Package registries?", registryLabels, make([]bool, len(wizardRegistries)))
		if err != nil {
			return answers, err
		}
		for i, on := range checked {
			if on {
				answers.registries = append(answers.registries, i)
			}
		}
	}
	return answers, nil
}

func wizardYAML(answers wizardAnswers) string {
	var b strings.Builder
	fmt.Fprintf(&b, "secret_key: env/%s     # seals what egzo keeps at rest; env/ is the environment or .env\n", scaffoldSecretKey)
	if answers.hubURL != "" {
		fmt.Fprintf(&b, "hub: %q\n", answers.hubURL)
	}
	fmt.Fprintf(&b, "\nproviders:\n%s\n", answers.harness.provider)
	// an empty mapping says as much: nothing but the provider can be reached
	if len(wizardAllow(answers)) == 0 && !answers.github {
		b.WriteString("\negress:\n  default: {}                  # everything not allowed here is denied\n")
	} else {
		b.WriteString("\negress:\n  default:                      # everything not allowed here is denied\n")
	}
	if allow := wizardAllow(answers); len(allow) > 0 {
		if len(allow) == 1 && allow[0] == "*" {
			b.WriteString("    allow: [\"*\"]\n")
		} else {
			fmt.Fprintf(&b, "    allow: [%s]\n", strings.Join(allow, ", "))
		}
	}
	if answers.github {
		b.WriteString("    services:\n      github: env/GITHUB_TOKEN\n")
	}
	b.WriteString("\nworkspaces:\n")
	if answers.repoURL != "" {
		fmt.Fprintf(&b, "  repo:\n    git: { url: %q }\n", answers.repoURL)
	}
	b.WriteString("  scratchpad: {}\n")
	workspaces := "scratchpad"
	if answers.repoURL != "" {
		workspaces = "repo, scratchpad"
	}
	providerName, _, _ := strings.Cut(strings.TrimSpace(answers.harness.provider), ":")
	fmt.Fprintf(&b, "\nagents:\n  %s:\n    harness: %s\n    provider: %s\n    workspaces: [%s]\n", answers.harness.agent, answers.harness.name, providerName, workspaces)
	if answers.repoURL != "" {
		b.WriteString("    workdir: repo\n")
	}
	return b.String()
}

func wizardAllow(answers wizardAnswers) []string {
	if answers.fullAccess {
		return []string{"*"}
	}
	var allowed []string
	add := func(host string) {
		if host != "" && !slices.Contains(allowed, host) {
			allowed = append(allowed, host)
		}
	}
	if answers.harness.name == "opencode" {
		add("models.opencode.ai")
	}
	if host := gitHost(answers.repoURL); host != "" && !(answers.github && (host == "github.com" || host == "api.github.com")) {
		add(host)
	}
	for _, index := range answers.registries {
		for _, host := range wizardRegistries[index].hosts {
			add(host)
		}
	}
	return allowed
}

func gitHost(raw string) string {
	parsed, err := neturl.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

// askRepository asks until the answer is none or a URL egzo.yaml accepts, turning an SSH form into https.
func askRepository(ui *terminalUI, dir string) (string, error) {
	hint, fallback := "enter for none", "none"
	if origin := originURL(dir); origin != "" {
		hint, fallback = origin, origin
	}
	for {
		raw, err := ui.input("Git repository?", hint, fallback)
		if err != nil {
			return "", err
		}
		raw = strings.TrimSpace(raw)
		if strings.EqualFold(raw, "none") {
			return "", nil
		}
		if raw == "" {
			fmt.Fprintln(ui.out, "A repository URL is required.")
			continue
		}
		repo := normalizeRepoURL(raw)
		if problem := config.CheckGitURL(repo); problem != "" {
			fmt.Fprintln(ui.out, problem)
			continue
		}
		return repo, nil
	}
}

const defaultHubURL = "http://localhost:8080"

// askHub asks for the hub's address, until it is none or an address config accepts.
func askHub(ui *terminalUI) (string, error) {
	for {
		raw, err := ui.input("Hub address?", defaultHubURL+`, "none" for no hub`, defaultHubURL)
		if err != nil {
			return "", err
		}
		raw = strings.TrimSpace(raw)
		if strings.EqualFold(raw, "none") {
			return "", nil
		}
		address, problem := config.CheckHubURL(raw)
		if problem != "" {
			fmt.Fprintln(ui.out, problem)
			continue
		}
		return address, nil
	}
}

// normalizeRepoURL turns an SSH form into https and drops credentials.
func normalizeRepoURL(raw string) string {
	raw = strings.TrimSpace(raw)
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "https://") {
		if cleaned := withoutCredentials(raw); cleaned != "" {
			return cleaned
		}
		return raw
	}
	if strings.HasPrefix(lower, "ssh://") {
		parsed, err := neturl.Parse(raw)
		if err == nil && parsed.Hostname() != "" {
			parsed.Scheme = "https"
			parsed.User = nil
			parsed.Host = parsed.Hostname()
			return parsed.String()
		}
		return raw
	}
	if strings.Contains(raw, "://") {
		return raw
	}
	if m := scpURL.FindStringSubmatch(raw); m != nil && !strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, ".") {
		return fmt.Sprintf("https://%s/%s.git", m[1], m[2])
	}
	return raw
}

func emptyEnvError(name string) error {
	return fmt.Errorf("%s is set but empty in the environment: unset it and run the wizard again", name)
}

// createWizardFile writes egzo.yaml only if it does not exist yet.
func createWizardFile(path, content string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists; the wizard never overwrites it", config.FileName)
		}
		return err
	}
	if _, err := file.WriteString(content); err != nil {
		_ = file.Close() // best effort: the close changes nothing
		return err
	}
	return file.Close()
}

type wizardSecrets struct {
	inDotenv bool
	messages []string
}

func writeWizardSecrets(dir string, answers wizardAnswers) (wizardSecrets, error) {
	var result wizardSecrets
	repo := isGitRepository(dir)
	blocked := ""
	var vars map[string]string
	if repo && gitTracks(dir, stack.DotenvFile) {
		blocked = stack.DotenvFile + " is tracked by git, so the wizard writes no secret to it"
	} else {
		var err error
		vars, err = stack.ReadDotenv(dir)
		if err != nil {
			blocked = err.Error()
		}
	}

	keep := "keep it: another key cannot open what egzo sealed with it"
	if blocked != "" {
		var missing []string
		if _, ok := os.LookupEnv(scaffoldSecretKey); !ok {
			missing = append(missing, config.SecretKeyCommand(config.EnvBackend, scaffoldSecretKey))
			result.messages = append(result.messages, fmt.Sprintf("%s; make the project's secret key, and %s", blocked, keep))
		} else {
			result.messages = append(result.messages, fmt.Sprintf("the project's secret key is %s from your environment: %s", scaffoldSecretKey, keep))
		}
		if answers.apiKey != "" {
			if value, ok := os.LookupEnv("ANTHROPIC_API_KEY"); !ok || value == "" {
				missing = append(missing, "ANTHROPIC_API_KEY")
			}
		}
		if answers.githubToken != "" {
			if value, ok := os.LookupEnv("GITHUB_TOKEN"); !ok || value == "" {
				missing = append(missing, "GITHUB_TOKEN")
			}
		}
		if len(missing) > 0 {
			result.messages = append(result.messages, "Set these in your environment:")
			for _, entry := range missing {
				result.messages = append(result.messages, "  "+entry)
			}
		}
		return result, nil
	}

	dotenvPath := filepath.Join(dir, stack.DotenvFile)
	wrote := false
	appendVar := func(line string) error {
		if err := appendLine(dotenvPath, line, 0o600); err != nil {
			return err
		}
		if err := os.Chmod(dotenvPath, 0o600); err != nil {
			return err
		}
		wrote = true
		return nil
	}

	if _, ok := os.LookupEnv(scaffoldSecretKey); ok {
		result.messages = append(result.messages, fmt.Sprintf("the project's secret key is %s from your environment: %s", scaffoldSecretKey, keep))
	} else if vars[scaffoldSecretKey] != "" {
		result.inDotenv = true
	} else {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return result, err
		}
		line := fmt.Sprintf("# egzo's project secret key. Keep it: another key cannot open what egzo sealed with it.\n%s=%s\n", scaffoldSecretKey, hex.EncodeToString(key))
		if err := appendVar(line); err != nil {
			return result, err
		}
		result.inDotenv = true
	}
	if answers.apiKey != "" {
		if err := appendVar("ANTHROPIC_API_KEY=" + answers.apiKey + "\n"); err != nil {
			return result, err
		}
		result.inDotenv = true
	}
	if answers.githubToken != "" {
		if err := appendVar("GITHUB_TOKEN=" + answers.githubToken + "\n"); err != nil {
			return result, err
		}
		result.inDotenv = true
	}
	if wrote {
		if err := os.Chmod(dotenvPath, 0o600); err != nil {
			return result, err
		}
	}
	if repo && !gitIgnores(dir, stack.DotenvFile) {
		if err := appendLine(filepath.Join(dir, ".gitignore"), stack.DotenvFile+"\n", 0o644); err != nil {
			return result, err
		}
		result.messages = append(result.messages, "added "+stack.DotenvFile+" to .gitignore")
	}
	return result, nil
}

// terminalUI asks its questions on a terminal. It implements no editor: each question fits on one line.
type terminalUI struct {
	in  *os.File
	out io.Writer
}

var errWizardCancelled = errors.New("cancelled")

func newTerminalUI(cmd *cobra.Command) (*terminalUI, error) {
	in, ok := cmd.InOrStdin().(*os.File)
	if !ok || !term.IsTerminal(int(in.Fd())) {
		return nil, errors.New("the wizard needs a terminal")
	}
	out, ok := cmd.OutOrStdout().(*os.File)
	if !ok || !term.IsTerminal(int(out.Fd())) {
		return nil, errors.New("the wizard needs a terminal")
	}
	return &terminalUI{in: in, out: out}, nil
}

const wizardLabelWidth = 23

func (u *terminalUI) readByte() (byte, error) {
	var buf [1]byte
	for {
		n, err := u.in.Read(buf[:])
		if n > 0 {
			return buf[0], nil
		}
		if err != nil {
			return 0, err
		}
	}
}

// selectOne shows a horizontal list; left and right move, Enter chooses.
func (u *terminalUI) selectOne(label string, options []string) (int, error) {
	state, err := term.MakeRaw(int(u.in.Fd()))
	if err != nil {
		return 0, err
	}
	defer func() { _ = term.Restore(int(u.in.Fd()), state) }() // best effort: nothing else to do with the terminal

	selected := 0
	draw := func() {
		fmt.Fprintf(u.out, "\r%-*s", wizardLabelWidth, label)
		for i, option := range options {
			if i > 0 {
				fmt.Fprint(u.out, " / ")
			}
			if i == selected {
				fmt.Fprintf(u.out, "> %s", option)
			} else {
				fmt.Fprint(u.out, option)
			}
		}
		fmt.Fprint(u.out, "\x1b[K")
	}
	draw()
	fmt.Fprint(u.out, "\r\nleft/right to choose, enter to continue\x1b[1A\r")
	for {
		b, err := u.readByte()
		if err != nil {
			return 0, err
		}
		switch b {
		case 0x03, 0x04:
			fmt.Fprint(u.out, "\x1b[1B\r\n")
			return 0, errWizardCancelled
		case '\r', '\n':
			fmt.Fprint(u.out, "\x1b[1B\r\n")
			return selected, nil
		case 0x1b:
			if err := u.arrow(func(key byte) {
				if key == 'C' && selected < len(options)-1 {
					selected++
				}
				if key == 'D' && selected > 0 {
					selected--
				}
			}); err != nil {
				return 0, err
			}
		case 'l':
			if selected < len(options)-1 {
				selected++
			}
		case 'h':
			if selected > 0 {
				selected--
			}
		}
		draw()
	}
}

// multiSelect shows a horizontal list of checkboxes; left and right move, space toggles, Enter finishes.
func (u *terminalUI) multiSelect(label string, options []string, checked []bool) ([]bool, error) {
	state, err := term.MakeRaw(int(u.in.Fd()))
	if err != nil {
		return nil, err
	}
	defer func() { _ = term.Restore(int(u.in.Fd()), state) }() // best effort: nothing else to do with the terminal

	selected := 0
	draw := func() {
		fmt.Fprintf(u.out, "\r%-*s", wizardLabelWidth, label)
		for i, option := range options {
			if i > 0 {
				fmt.Fprint(u.out, "  ")
			}
			box := "[ ]"
			if checked[i] {
				box = "[x]"
			}
			if i == selected {
				fmt.Fprintf(u.out, ">%s %s", box, option)
			} else {
				fmt.Fprintf(u.out, "%s %s", box, option)
			}
		}
		fmt.Fprint(u.out, "\x1b[K")
	}
	draw()
	fmt.Fprint(u.out, "\r\nspace to tick, enter to continue\x1b[1A\r")
	for {
		b, err := u.readByte()
		if err != nil {
			return nil, err
		}
		switch b {
		case 0x03, 0x04:
			fmt.Fprint(u.out, "\x1b[1B\r\n")
			return nil, errWizardCancelled
		case '\r', '\n':
			fmt.Fprint(u.out, "\x1b[1B\r\n")
			return slices.Clone(checked), nil
		case ' ':
			checked[selected] = !checked[selected]
		case 0x1b:
			if err := u.arrow(func(key byte) {
				if key == 'C' && selected < len(options)-1 {
					selected++
				}
				if key == 'D' && selected > 0 {
					selected--
				}
			}); err != nil {
				return nil, err
			}
		case 'l':
			if selected < len(options)-1 {
				selected++
			}
		case 'h':
			if selected > 0 {
				selected--
			}
		}
		draw()
	}
}

func (u *terminalUI) arrow(apply func(byte)) error {
	if _, err := u.readByte(); err != nil {
		return err
	}
	key, err := u.readByte()
	if err != nil {
		return err
	}
	apply(key)
	return nil
}

// input asks for a line, with hint shown in brackets and defaultValue taken when the line is empty.
func (u *terminalUI) input(label, hint, defaultValue string) (string, error) {
	fmt.Fprintf(u.out, "%-*s[%s] ", wizardLabelWidth, label, hint)
	line, err := u.readLine()
	if err != nil {
		return "", err
	}
	if value := strings.TrimSpace(line); value != "" {
		return value, nil
	}
	return defaultValue, nil
}

// secret asks for a line without showing what is typed.
func (u *terminalUI) secret(label, note string) (string, error) {
	fmt.Fprintf(u.out, "%-*s%s ", wizardLabelWidth, label, note)
	state, err := term.MakeRaw(int(u.in.Fd()))
	if err != nil {
		return "", err
	}
	defer func() { _ = term.Restore(int(u.in.Fd()), state) }() // best effort: nothing else to do with the terminal

	var line []byte
	for {
		b, err := u.readByte()
		if err != nil {
			return "", err
		}
		switch b {
		case 0x03, 0x04:
			fmt.Fprint(u.out, "\r\n")
			return "", errWizardCancelled
		case '\r', '\n':
			fmt.Fprint(u.out, "\r\n")
			return string(line), nil
		case 0x7f, '\b':
			if len(line) > 0 {
				line = line[:len(line)-1]
			}
		default:
			if b >= 0x20 {
				line = append(line, b)
			}
		}
	}
}

// readLine reads a cooked-mode line one byte at a time, so a later raw prompt sees nothing this one left in a buffer.
func (u *terminalUI) readLine() (string, error) {
	var line []byte
	for {
		b, err := u.readByte()
		if err != nil {
			return "", err
		}
		if b == 0x03 || b == 0x04 {
			return "", errWizardCancelled
		}
		if b == '\r' || b == '\n' {
			return string(line), nil
		}
		line = append(line, b)
	}
}

// appendLine adds text at the end of a file, made with mode when it does not exist, on a line of its own.
func appendLine(path, text string, mode os.FileMode) error {
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		text = "\n" + text
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, mode)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(text); err != nil {
		_ = file.Close() // best effort: a failed close changes nothing
		return err
	}
	return file.Close()
}

func isGitRepository(dir string) bool { return gitSucceeds(dir, "rev-parse", "--git-dir") }

func gitTracks(dir, name string) bool {
	return gitSucceeds(dir, "ls-files", "--error-unmatch", "--", name)
}

// gitIgnores asks git itself, so a global excludes file or .git/info/exclude counts.
func gitIgnores(dir, name string) bool { return gitSucceeds(dir, "check-ignore", "-q", "--", name) }

func gitSucceeds(dir string, args ...string) bool {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	return cmd.Run() == nil
}

// scaffoldSecretKey is the variable the wizard reads the project's secret key from.
const scaffoldSecretKey = "EGZO_PROJECT_SECRET_KEY"

var scpURL = regexp.MustCompile(`^(?:[^@/]+@)?([^:/]+):(.+?)(?:\.git)?$`)

// originURL returns the https form of the directory's git origin, or "" when there is none egzo.yaml accepts.
func originURL(dir string) string {
	cmd := exec.Command("git", "config", "--get", "remote.origin.url")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	raw := strings.TrimSpace(string(out))
	if raw == "" {
		return ""
	}
	url := normalizeRepoURL(raw)
	if config.CheckGitURL(url) != "" {
		return ""
	}
	return url
}

// withoutCredentials drops the user name and password of a URL: a token in an origin URL must not be
// copied into a file that is committed.
func withoutCredentials(raw string) string {
	parsed, err := neturl.Parse(raw)
	if err != nil || parsed.Host == "" {
		return ""
	}
	parsed.User = nil
	return parsed.String()
}
