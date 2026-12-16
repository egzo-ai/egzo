// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

// Package job is the helper egzo's own binary runs inside a job's container (#366): it fetches the secrets the approved request
// named, once, from the proxy, writes each to a file under EGZO_JOB_SECRETS, and then becomes the bundle's main command. The
// image needs no egzo changes; the helper is copied into the container before it starts. A secret is a file, not an environment
// variable: keys are multi-line, an environment reaches every child of the command, and the engine shows a container's
// environment to anyone who can inspect it, while a file in the container's tmpfs stays in the container.
package job

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/egzo-ai/egzo/internal/names"
	"github.com/egzo-ai/egzo/internal/proxy"
)

// What egzo sets for the helper in the job's container.
const (
	// SecretsEnv is the directory the secrets are written to, one file per reference: $EGZO_JOB_SECRETS/<vault>/<name>.
	SecretsEnv = "EGZO_JOB_SECRETS"
	// BundleEnv is the directory of the job's files, and the working directory of its command.
	BundleEnv = "EGZO_JOB_BUNDLE"
	// RequestEnv is the hash of the approved request, which the proxy checks against the one its credential was minted for.
	RequestEnv = "EGZO_JOB_REQUEST"
	// SSHServersEnv names the ssh servers of the job template's egress profile, comma separated. Empty when the profile names
	// none; then the helper writes no ssh files.
	SSHServersEnv = "EGZO_JOB_SSH_SERVERS"

	secretsPath    = "/v1/job/secrets"
	requestHeader  = "X-Egzo-Job-Request"
	maxSecretsBody = 1 << 20
)

// Run fetches the job's secrets, writes them, and replaces the process with the command. It returns an error only to say why the
// job did not run: the command's own exit code, output and errors are the container's.
func Run(command []string) error {
	if len(command) == 0 {
		return errors.New("no main command")
	}
	request := os.Getenv(RequestEnv)
	if request == "" {
		return fmt.Errorf("%s is not set: egzo did not say which request this job runs", RequestEnv)
	}
	if servers := sshServers(os.Getenv(SSHServersEnv)); len(servers) > 0 {
		// The identity is derived from the job's proxy token, the same identity the proxy binds for the job; the key of the
		// servers stays in the proxy, and the config only points ssh at the proxy's listener.
		_, token, _, err := proxyCredential()
		if err != nil {
			return err
		}
		home := os.Getenv("HOME")
		if home == "" {
			return errors.New("HOME is not set: the job has no directory for its ssh files")
		}
		if err := setupJobSSH(home, token, servers); err != nil {
			return err
		}
	}
	secrets, err := fetch(request)
	if err != nil {
		return err
	}
	dir := os.Getenv(SecretsEnv)
	if dir == "" {
		dir = "/run/egzo/secrets"
	}
	if err := WriteSecrets(dir, secrets); err != nil {
		return err
	}
	bundle := os.Getenv(BundleEnv)
	if bundle == "" {
		bundle = "/job"
	}
	return exec(bundle, command)
}

// sshServers splits the comma-separated names of the profile's ssh servers, skipping empty entries.
func sshServers(value string) []string {
	var out []string
	for _, name := range strings.Split(value, ",") {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// setupJobSSH writes the job's ssh identity and a config for the servers into home/.ssh (a tmpfs in the job's container; a
// job has no home of its own, so egzo gives it one). The job has no user config to preserve, and the files are written
// before the main command starts.
func setupJobSSH(home, token string, servers []string) error {
	if len(servers) == 0 {
		return nil
	}
	for _, name := range servers {
		if !names.SSHServer(name) {
			return fmt.Errorf("the job's ssh server name %q is not valid: %s", name, names.SSHServerRule)
		}
	}
	dir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make the job's ssh directory: %w", err)
	}
	key, err := proxy.IdentityPrivateKey(token)
	if err != nil {
		return fmt.Errorf("derive the job's ssh identity: %w", err)
	}
	if err := writeFile(filepath.Join(dir, proxy.IdentityFile), key, 0o600); err != nil {
		return fmt.Errorf("write the job's ssh identity: %w", err)
	}
	if err := writeFile(filepath.Join(dir, "config"), []byte(proxy.SSHClientConfig(servers)), 0o600); err != nil {
		return fmt.Errorf("write the job's ssh config: %w", err)
	}
	return nil
}

// writeFile writes data with mode, replacing any file there and keeping the mode exact.
func writeFile(path string, data []byte, mode os.FileMode) error {
	if err := os.WriteFile(path, data, mode); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

// proxyCredential reads the job id, token and proxy host from HTTPS_PROXY, the job's own credential.
func proxyCredential() (job, token, host string, err error) {
	raw := os.Getenv("HTTPS_PROXY")
	if raw == "" {
		return "", "", "", errors.New("HTTPS_PROXY is not set: egzo did not give the job its proxy credential")
	}
	proxy, err := url.Parse(raw)
	if err != nil || proxy.Host == "" || proxy.User == nil {
		return "", "", "", fmt.Errorf("HTTPS_PROXY is not this job's proxy credential")
	}
	job = proxy.User.Username()
	token, _ = proxy.User.Password()
	if job == "" || token == "" {
		return "", "", "", fmt.Errorf("HTTPS_PROXY is not this job's proxy credential")
	}
	return job, token, proxy.Host, nil
}

// fetch asks the proxy for the secrets of the approved request, through the job's own credential. The proxy serves them once.
func fetch(request string) (map[string]string, error) {
	job, token, host, err := proxyCredential()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, "http://"+host+secretsPath, nil)
	if err != nil {
		return nil, err
	}
	// The proxy checks the credential itself, not as an upstream proxy: the request goes to it directly, never through it.
	req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(job+":"+token)))
	req.Header.Set(requestHeader, request)
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 30 * time.Second}
	response, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch the job's secrets from the proxy: %w", err)
	}
	defer func() { _ = response.Body.Close() }() // read only
	body, err := io.ReadAll(io.LimitReader(response.Body, maxSecretsBody))
	if err != nil {
		return nil, fmt.Errorf("read the proxy's answer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the proxy refused the job's secrets: %s", strings.TrimSpace(string(body)))
	}
	var answer struct {
		Job      string            `json:"job"`
		Template string            `json:"template"`
		Secrets  map[string]string `json:"secrets"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, fmt.Errorf("the proxy's answer is not a job's secrets: %w", err)
	}
	if answer.Job != job {
		return nil, fmt.Errorf("the proxy answered for another job")
	}
	return answer.Secrets, nil
}

// WriteSecrets writes each secret as a file under dir, named by its reference: env/DEPLOY_KEY is dir/env/DEPLOY_KEY. The
// directory and its own are 0700, and each file 0400: the command runs as the same user, and nothing else can read them.
func WriteSecrets(dir string, secrets map[string]string) error {
	if len(secrets) == 0 {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make the secrets directory: %w", err)
	}
	refs := make([]string, 0, len(secrets))
	for ref := range secrets {
		refs = append(refs, ref)
	}
	sort.Strings(refs)
	for _, ref := range refs {
		parts := strings.Split(ref, "/")
		if !validRef(parts) {
			return fmt.Errorf("the proxy named a secret that is not a reference: %q", ref)
		}
		file := filepath.Join(append([]string{dir}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return fmt.Errorf("make the directory of secret %q: %w", ref, err)
		}
		if err := os.WriteFile(file, []byte(secrets[ref]), 0o400); err != nil {
			return fmt.Errorf("write secret %q: %w", ref, err)
		}
		if err := os.Chmod(file, 0o400); err != nil { // WriteFile keeps an existing file's mode
			return fmt.Errorf("seal secret %q: %w", ref, err)
		}
	}
	return nil
}

// validRef says whether a reference's parts stay inside the secrets directory.
func validRef(parts []string) bool {
	return len(parts) >= 2 && names.BundlePath(strings.Join(parts, "/")) == ""
}

// CommandPath is the file of the bundle a main command runs: the file it names, relative to the bundle, and never outside it.
func CommandPath(bundle, file string) (string, error) {
	if strings.HasPrefix(file, "/") {
		return "", fmt.Errorf("the main command runs %q by an absolute path: it must name a file of the bundle", file)
	}
	relative := filepath.ToSlash(filepath.Clean(file))
	if why := names.BundlePath(relative); why != "" {
		return "", fmt.Errorf("the main command runs %q, outside the bundle: %s", file, why)
	}
	return filepath.Join(bundle, filepath.FromSlash(relative)), nil
}

// exec runs the approved command from the bundle: its file is the path the command names, relative to the bundle, and the bundle
// is the working directory. The argv is the one the person approved, unchanged.
func exec(bundle string, command []string) error {
	clean, err := CommandPath(bundle, command[0])
	if err != nil {
		return err
	}
	if err := os.Chdir(bundle); err != nil {
		return fmt.Errorf("enter the bundle: %w", err)
	}
	return syscall.Exec(clean, command, os.Environ())
}
