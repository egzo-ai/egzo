// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package control

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egzo-ai/egzo/internal/names"
)

// The base clones of the git workspaces in clone mode (docs/workspaces.md, "Clone mode"), served to agents over git's smart HTTP
// protocol, version 0, at http://control:7777/git/<workspace>, with the agent's own credentials as for the rest of the agent API:
//
//	GET  /git/<workspace>/info/refs?service=git-upload-pack|git-receive-pack
//	POST /git/<workspace>/git-upload-pack     a clone or a fetch: any branch
//	POST /git/<workspace>/git-receive-pack    a push: only refs/heads/egzo/<the agent>
//
// git does the work (upload-pack and receive-pack, --stateless-rpc); this file only checks who asks and, before a push reaches git,
// which refs it updates. An agent reaches only the workspaces its template lists in clone mode. No agent mounts a base: control does.

// GitRoot is where the control sidecar finds the base clone of each workspace in clone mode, one directory per workspace.
const GitRoot = "/git"

const (
	// maxPush bounds what one push may send.
	maxPush = 4 << 30
	// gitTimeout bounds one clone, fetch or push, which the agent API's usual timeouts would cut short.
	gitTimeout = 30 * time.Minute
	// maxPktLine is the longest pkt-line git sends.
	maxPktLine = 65520
)

// servesGit says whether the agent may use the base of workspace: its template, as `up` last published it, lists it in clone mode.
func (s *server) servesGit(agent, workspace string) bool {
	id, ok := s.readIdentity(agent)
	if !ok {
		return false
	}
	data, err := os.ReadFile(filepath.Join(s.dir, "templates.json"))
	if err != nil {
		return false
	}
	var published struct {
		Templates map[string]struct {
			Workspaces map[string]struct {
				Git *struct{ Layout string }
			}
		}
	}
	if json.Unmarshal(data, &published) != nil {
		return false
	}
	git := published.Templates[id.Template].Workspaces[workspace].Git
	return git != nil && git.Layout == "clone"
}

// gitRepository is the base an agent's request names, or false once it has answered that there is none for it.
func (a *agentAPI) gitRepository(w http.ResponseWriter, r *http.Request, agent string) (string, bool) {
	workspace := r.PathValue("workspace")
	if !names.Identifier(workspace) || !a.server.servesGit(agent, workspace) {
		http.Error(w, "no git workspace in clone mode of that name is yours", http.StatusNotFound)
		return "", false
	}
	dir := filepath.Join(a.gitRoot, workspace)
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		http.Error(w, "the workspace is not cloned yet: the next `egzo agent spawn` clones it", http.StatusServiceUnavailable)
		return "", false
	}
	// a clone or a push of a large repository takes longer than the agent API's other requests may
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(gitTimeout))  // a server without deadlines has nothing to extend
	_ = controller.SetWriteDeadline(time.Now().Add(gitTimeout)) // the same
	return dir, true
}

// gitRefs answers the first request of a clone, a fetch or a push: the refs of the base, as the service asked for advertises them.
func (a *agentAPI) gitRefs(w http.ResponseWriter, r *http.Request, agent string) {
	service := r.URL.Query().Get("service")
	if service != "git-upload-pack" && service != "git-receive-pack" {
		http.Error(w, "only git's smart HTTP protocol is served", http.StatusForbidden)
		return
	}
	dir, ok := a.gitRepository(w, r, agent)
	if !ok {
		return
	}
	var refs bytes.Buffer
	if err := runGit(dir, strings.TrimPrefix(service, "git-"), true, nil, &refs); err != nil {
		logger.Error("advertising the refs of a base clone", "dir", dir, "err", err)
		http.Error(w, "the base clone cannot be read", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/x-"+service+"-advertisement")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = io.WriteString(w, pktLine("# service="+service+"\n")+"0000") // the client went away: nothing to tell it
	_, _ = w.Write(refs.Bytes())
}

// gitUploadPack serves a clone or a fetch: any branch of the base may be read.
func (a *agentAPI) gitUploadPack(w http.ResponseWriter, r *http.Request, agent string) {
	dir, ok := a.gitRepository(w, r, agent)
	if !ok {
		return
	}
	body, err := requestBody(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
	w.Header().Set("Cache-Control", "no-cache")
	if err := runGit(dir, "upload-pack", false, body, w); err != nil {
		logger.Error("serving a fetch of a base clone", "agent", agent, "dir", dir, "err", err)
	}
}

// gitReceivePack takes a push. Before git sees it, every ref it updates must be the agent's own branch, refs/heads/egzo/<agent>, and
// must not be deleted (the branch is where the agent's commits outlive it); otherwise nothing of the push is taken, and the client is
// told why for each ref.
func (a *agentAPI) gitReceivePack(w http.ResponseWriter, r *http.Request, agent string) {
	dir, ok := a.gitRepository(w, r, agent)
	if !ok {
		return
	}
	body, err := requestBody(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	reader := bufio.NewReaderSize(body, maxPktLine)
	head, push, err := readPushCommands(reader)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
	w.Header().Set("Cache-Control", "no-cache")
	if reason := refusal(push, agent); reason != "" {
		_, _ = io.Copy(io.Discard, reader) // the pack: read so the client hears the answer, then dropped
		_, _ = w.Write(pushReport(push, reason))
		return
	}
	if err := runGit(dir, "receive-pack", false, io.MultiReader(bytes.NewReader(head), reader), w); err != nil {
		logger.Error("taking a push into a base clone", "agent", agent, "dir", dir, "err", err)
	}
}

// requestBody is the body of a git request, uncompressed: git compresses a large fetch request.
func requestBody(r *http.Request) (io.Reader, error) {
	body := r.Body // bounded by maxPush (agentAPI.handler)
	if r.Header.Get("Content-Encoding") == "gzip" {
		unzipped, err := gzip.NewReader(body)
		if err != nil {
			return nil, fmt.Errorf("the request is not gzip: %w", err)
		}
		return unzipped, nil
	}
	return body, nil
}

// pushCommands are the ref updates a push asks for, and the capabilities the client asked for with the first.
type pushCommands struct {
	updates      []refUpdate
	capabilities []string
}

type refUpdate struct{ old, new, ref string }

// readPushCommands reads the commands of a push, up to the flush that ends them, and returns them with the bytes read, which git
// reads again. Shallow lines may come first; nothing else is expected (a signed push is not taken).
func readPushCommands(r *bufio.Reader) ([]byte, pushCommands, error) {
	var head bytes.Buffer
	var push pushCommands
	for {
		size := make([]byte, 4)
		if _, err := io.ReadFull(r, size); err != nil {
			return nil, push, errors.New("the push ended before its commands did")
		}
		head.Write(size)
		n, err := strconv.ParseUint(string(size), 16, 16)
		if err != nil || n == 1 || n == 2 || n == 3 || n > maxPktLine {
			return nil, push, errors.New("the push is not git's protocol")
		}
		if n == 0 {
			if len(push.updates) == 0 {
				return nil, push, errors.New("the push updates no ref")
			}
			return head.Bytes(), push, nil
		}
		line := make([]byte, n-4)
		if _, err := io.ReadFull(r, line); err != nil {
			return nil, push, errors.New("the push ended before its commands did")
		}
		head.Write(line)
		text := strings.TrimSuffix(string(line), "\n")
		if strings.HasPrefix(text, "shallow ") && len(push.updates) == 0 {
			continue
		}
		if len(push.updates) == 0 {
			var capabilities string
			text, capabilities, _ = strings.Cut(text, "\x00")
			push.capabilities = strings.Fields(capabilities)
		}
		fields := strings.Fields(text)
		if len(fields) != 3 {
			return nil, push, errors.New("the push is not git's protocol")
		}
		push.updates = append(push.updates, refUpdate{old: fields[0], new: fields[1], ref: fields[2]})
	}
}

// refusal says why a push is not taken, "" when it is.
func refusal(push pushCommands, agent string) string {
	own := "refs/heads/egzo/" + agent
	for _, update := range push.updates {
		if update.ref != own {
			return "you push only your own branch here, egzo/" + agent + ": git push origin egzo/" + agent
		}
		if strings.Trim(update.new, "0") == "" {
			return "your branch egzo/" + agent + " is not deleted here: it is where your commits outlive you"
		}
	}
	return ""
}

// pushReport is what receive-pack would answer to a push it refuses: every ref rejected with the reason, which git shows the person.
func pushReport(push pushCommands, reason string) []byte {
	report := pktLine("unpack ok\n")
	for _, update := range push.updates {
		report += pktLine("ng " + update.ref + " " + reason + "\n")
	}
	report += "0000"
	sideband := 0
	for _, capability := range push.capabilities {
		switch capability {
		case "side-band-64k":
			sideband = 65515
		case "side-band":
			sideband = max(sideband, 995)
		}
	}
	if sideband == 0 {
		return []byte(report)
	}
	out := ""
	for len(report) > 0 {
		chunk := report[:min(len(report), sideband-1)]
		report = report[len(chunk):]
		out += pktLine("\x01" + chunk)
	}
	return []byte(out + "0000")
}

func pktLine(text string) string { return fmt.Sprintf("%04x%s", len(text)+4, text) }

// runGit runs one of git's services on the base in dir, with nothing of the base's own configuration that would run a program (a
// hook, a file-system monitor) and no user or system configuration.
func runGit(dir, service string, advertise bool, in io.Reader, out io.Writer) error {
	args := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", service, "--stateless-rpc"}
	if advertise {
		args = append(args, "--advertise-refs")
	}
	cmd := exec.Command("git", append(args, dir)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/tmp", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w: %s", service, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
